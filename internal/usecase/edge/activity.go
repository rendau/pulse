package edge

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samber/lo"

	edgeModel "github.com/rendau/pulse/internal/domain/edge/model"
	edgeService "github.com/rendau/pulse/internal/domain/edge/service"
	"github.com/rendau/pulse/internal/errs"
	"github.com/rendau/pulse/internal/usecase/edge/model"
)

const (
	activityTopValues = 5
	// mainPageAround — сколько до и после запросов адреса искать заходы на главную; mainPageLines —
	// сколько последних строк взять
	mainPageAround = 30 * time.Minute
	mainPageLines  = 100
	// catchAllMinPaths — столько разных путей с одним размером ответа 2xx — одна страница на любой путь
	catchAllMinPaths = 3
)

func (u *Usecase) ClientActivity(ctx context.Context, req *model.ActivityReq) (*model.Activity, error) {
	if err := u.check(); err != nil {
		return nil, err
	}
	key, ok := edgeService.ClientKey(req.Client)
	if !ok {
		return nil, fmt.Errorf("%w: client %q: expected IPv4/IPv6 address or IPv6 subnet like 2a03:32c0:e000:2545::/64", errs.InvalidRequest, req.Client)
	}
	if strings.Contains(key, "/") && (!strings.Contains(key, ":") || !strings.HasSuffix(key, "/64")) {
		return nil, fmt.Errorf("%w: client %q: pass one address or an IPv6 /64 subnet (as in get_edge_traffic)", errs.InvalidRequest, req.Client)
	}
	start, end, err := u.period(req.Window, req.End)
	if err != nil {
		return nil, err
	}

	u.mu.Lock()
	defer u.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, u.conf.Deadline)
	defer cancel()

	query := u.conf.Selector + anyOf([]string{activitySubstring(key)})
	var requests []edgeModel.Request
	// cursor — конец следующей страницы (строки читаются от конца окна назад); covered — докуда дочитано
	cursor, covered, linesTruncated := end, end, false
	for {
		qctx, qcancel := context.WithTimeout(ctx, u.conf.QueryTimeout)
		streams, err := u.loki.QueryRange(qctx, query, start, cursor, u.conf.ActivityPageLines)
		qcancel()
		if err != nil {
			if len(requests) == 0 {
				return nil, fmt.Errorf("loki.QueryRange: %w", err)
			}
			// не успели дочитать: хронология — с того места, докуда дошли
			linesTruncated = true
			break
		}
		lines, oldest := 0, cursor
		for _, s := range streams {
			for _, e := range s.Entries {
				lines++
				oldest = lo.Earliest(oldest, e.TS)
				r, ok := edgeService.ParseRequest(e.Line, e.TS, u.conf.InternalRouterPrefix)
				if !ok {
					continue
				}
				if k, ok := edgeService.ClientKey(r.Client); ok && k == key {
					requests = append(requests, r)
				}
			}
		}
		covered = oldest
		if lines < u.conf.ActivityPageLines || !oldest.After(start) || !oldest.Before(cursor) {
			covered = start
			break
		}
		if len(requests) >= u.conf.ActivityMaxLines {
			linesTruncated = true
			break
		}
		// следующая страница — строго раньше самой старой строки (конец окна Loki не включается)
		cursor = oldest
	}

	result := buildActivity(requests, u.conf.Sensitive, u.conf.ActivityMaxGroups)
	result.Client, result.Start, result.End = key, start, end
	result.Own, _ = edgeService.KnownLabel(u.conf.Known, key)
	result.LinesTruncated = linesTruncated
	if linesTruncated {
		result.CoveredFrom = covered
	}
	if c := result.CatchAll; c != nil && c.Host != "" {
		c.MainPageBytes, c.MainPageContentType = u.mainPage(ctx, c.Host, result.FirstSeen.Add(-mainPageAround), result.LastSeen.Add(mainPageAround))
	}
	return result, nil
}

// mainPage — самый частый ответ 2xx на GET главной «/» домена у всех клиентов за [from, to]:
// одна страница на любой путь того же размера и типа — это главная страница сайта. Ошибка
// Loki или заходов нет — nil.
func (u *Usecase) mainPage(ctx context.Context, host string, from, to time.Time) (*int, string) {
	to = lo.Earliest(to, time.Now())
	qctx, cancel := context.WithTimeout(ctx, u.conf.QueryTimeout)
	defer cancel()
	query := u.conf.Selector +
		" |= " + strconv.Quote(`"`+edgeService.FieldHost+`":"`+host+`"`) +
		" |= " + strconv.Quote(`"`+edgeService.FieldPath+`":"/"`)
	streams, err := u.loki.QueryRange(qctx, query, from, to, mainPageLines)
	if err != nil {
		return nil, ""
	}
	sizes, types := map[int]int{}, counter{}
	for _, s := range streams {
		for _, e := range s.Entries {
			r, ok := edgeService.ParseRequest(e.Line, e.TS, u.conf.InternalRouterPrefix)
			if !ok || r.Bytes == nil || r.Method != "GET" || r.Path != "/" || r.Status < 200 || r.Status > 299 ||
				!strings.EqualFold(r.Host, host) {
				continue
			}
			sizes[*r.Bytes]++
			if r.ContentType != "" {
				types[r.ContentType]++
			}
		}
	}
	if len(sizes) == 0 {
		return nil, ""
	}
	best := lo.MaxBy(lo.Keys(sizes), func(a, b int) bool {
		if sizes[a] != sizes[b] {
			return sizes[a] > sizes[b]
		}
		return a < b
	})
	return &best, types.first()
}

// activitySubstring — подстрока строки журнала с адресом: IPv4 и целый адрес — в кавычках, подсеть
// IPv6 — начало адреса до первого «::» (сжатая запись внутри подсети — тоже подходит).
func activitySubstring(key string) string {
	if base, ok := strings.CutSuffix(key, "/64"); ok {
		base, _, _ = strings.Cut(base, "::")
		return `"` + base + `:`
	}
	return `"` + key + `"`
}

type groupKey struct {
	method, host, path string
	status             int
	internal           bool
}

// buildActivity — запросы адреса в сжатую хронологию: одинаковые (метод, домен, путь с id, код)
// — одной группой со счётчиком, первым и последним временем. Групп больше maxGroups — остаются
// группы с признаками взлома и чувствительными ручками, затем самые частые.
func buildActivity(requests []edgeModel.Request, sensitive []string, maxGroups int) *model.Activity {
	a := &model.Activity{Requests: len(requests)}
	groups := map[groupKey]*model.ActivityGroup{}
	types := map[groupKey]counter{}
	statuses, hosts, agents, referers, countries, sigs, sens := counter{}, counter{}, counter{}, counter{}, counter{}, counter{}, counter{}

	for _, r := range requests {
		if a.FirstSeen.IsZero() || r.TS.Before(a.FirstSeen) {
			a.FirstSeen = r.TS
		}
		if r.TS.After(a.LastSeen) {
			a.LastSeen = r.TS
		}
		if r.Internal {
			a.Internal++
		}
		host := edgeService.Clean(strings.ToLower(r.Host), 100)
		k := groupKey{
			method:   edgeService.Clean(r.Method, 10),
			host:     host,
			path:     edgeService.Clean(edgeService.NormalizePath(r.Path), edgeService.MaxPathLen),
			status:   r.Status,
			internal: r.Internal,
		}
		g, ok := groups[k]
		if !ok {
			g = &model.ActivityGroup{Method: k.method, Host: k.host, Path: k.path, Status: k.status, Internal: k.internal, First: r.TS, Last: r.TS,
				Signatures: edgeService.MatchSignatures(r.Path)}
			g.Sensitive, _ = lo.Find(sensitive, func(p string) bool { return strings.Contains(r.Path, p) })
			groups[k] = g
			types[k] = counter{}
		}
		g.Count++
		g.First = lo.Earliest(g.First, r.TS)
		g.Last = lo.Latest(g.Last, r.TS)
		if r.ContentType != "" {
			types[k][r.ContentType]++
		}
		if r.Bytes != nil {
			if g.BytesMin == nil || *r.Bytes < *g.BytesMin {
				g.BytesMin = new(*r.Bytes)
			}
			if g.BytesMax == nil || *r.Bytes > *g.BytesMax {
				g.BytesMax = new(*r.Bytes)
			}
		}

		statuses[edgeService.StatusClass(r.Status)]++
		hosts[host]++
		agents[edgeService.Clean(r.UserAgent, edgeService.MaxUserAgentLen)]++
		referers[cleanReferer(r.Referer)]++
		countries[edgeService.Clean(r.Country, 10)]++
		for _, s := range g.Signatures {
			sigs[s]++
		}
		if g.Sensitive != "" {
			sens[g.Sensitive]++
		}
	}

	a.CatchAll = catchAll(requests)

	all := lo.MapToSlice(groups, func(k groupKey, g *model.ActivityGroup) model.ActivityGroup {
		g.ContentType = types[k].first()
		return *g
	})
	a.TotalGroups = len(all)
	if len(all) > maxGroups {
		sort.Slice(all, func(i, j int) bool {
			fi, fj := flagged(all[i]), flagged(all[j])
			if fi != fj {
				return fi
			}
			if all[i].Count != all[j].Count {
				return all[i].Count > all[j].Count
			}
			return all[i].First.Before(all[j].First)
		})
		all, a.Truncated = all[:maxGroups], true
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].First.Equal(all[j].First) {
			return all[i].First.Before(all[j].First)
		}
		return all[i].Path < all[j].Path
	})
	a.Groups = all

	a.Statuses = statuses.top(len(statuses))
	sort.Slice(a.Statuses, func(i, j int) bool { return a.Statuses[i].Value < a.Statuses[j].Value })
	a.Hosts, a.UserAgents, a.Referers = hosts.top(activityTopValues), agents.top(activityTopValues), referers.top(activityTopValues)
	a.Countries, a.Signatures, a.Sensitive = countries.top(activityTopValues), sigs.top(len(sigs)), sens.top(len(sens))
	return a
}

// catchAll — самый частый по числу путей размер ответа 2xx; одна страница на любой путь — если
// этот размер у catchAllMinPaths и больше разных путей.
func catchAll(requests []edgeModel.Request) *model.CatchAll {
	type sizeStat struct {
		paths    map[string]struct{}
		requests int
		hosts    counter
		types    counter
	}
	sizes := map[int]*sizeStat{}
	for _, r := range requests {
		if r.Bytes == nil || r.Status < 200 || r.Status > 299 {
			continue
		}
		st, ok := sizes[*r.Bytes]
		if !ok {
			st = &sizeStat{paths: map[string]struct{}{}, hosts: counter{}, types: counter{}}
			sizes[*r.Bytes] = st
		}
		host := strings.ToLower(r.Host)
		st.paths[host+" "+r.Path] = struct{}{}
		st.requests++
		st.hosts[host]++
		if r.ContentType != "" {
			st.types[r.ContentType]++
		}
	}
	if len(sizes) == 0 {
		return nil
	}
	best := lo.MaxBy(lo.Keys(sizes), func(a, b int) bool {
		if len(sizes[a].paths) != len(sizes[b].paths) {
			return len(sizes[a].paths) > len(sizes[b].paths)
		}
		return a < b
	})
	if len(sizes[best].paths) < catchAllMinPaths {
		return nil
	}
	other := map[string]struct{}{}
	for size, st := range sizes {
		if size == best {
			continue
		}
		for p := range st.paths {
			if _, same := sizes[best].paths[p]; !same {
				other[p] = struct{}{}
			}
		}
	}
	st := sizes[best]
	return &model.CatchAll{Host: st.hosts.first(), Bytes: best, ContentType: st.types.first(),
		Paths: len(st.paths), Requests: st.requests, OtherPaths: len(other)}
}

func flagged(g model.ActivityGroup) bool { return len(g.Signatures) > 0 || g.Sensitive != "" }

// cleanReferer — Referer без параметров и якоря (в них бывают токены и персональные данные).
func cleanReferer(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		u.RawQuery, u.Fragment, u.User = "", "", nil
		s = u.String()
	} else {
		s, _, _ = strings.Cut(s, "?")
	}
	return edgeService.Clean(s, edgeService.MaxRefererLen)
}
