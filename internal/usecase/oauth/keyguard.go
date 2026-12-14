package oauth

import (
	"sync"
	"time"

	"github.com/samber/lo"
)

// keyGuard — общий на все адреса порог неверных ключей на странице согласия. Людям ключ нужен
// редко (подключить коннектор), а перебор с многих адресов счётчик на адрес не остановит.
// Исчерпан — согласие закрыто на window для всех, даже с верным ключом: иначе перебор шёл бы
// дальше. Счётчик — в памяти пода. limit ≤ 0 — порога нет.
type keyGuard struct {
	limit  int
	window time.Duration
	now    func() time.Time

	mu          sync.Mutex
	fails       []time.Time
	lockedUntil time.Time
}

func newKeyGuard(limit int, window time.Duration) *keyGuard {
	return &keyGuard{limit: limit, window: window, now: time.Now}
}

// locked — до какого времени согласие закрыто; нулевое время — открыто.
func (g *keyGuard) locked() time.Time {
	if g.limit <= 0 {
		return time.Time{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.now().Before(g.lockedUntil) {
		return g.lockedUntil
	}
	return time.Time{}
}

// fail учитывает неверный ключ; true — этим ключом порог исчерпан и согласие закрыто.
func (g *keyGuard) fail() bool {
	if g.limit <= 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.fails = append(lo.Filter(g.fails, func(t time.Time, _ int) bool { return now.Sub(t) < g.window }), now)
	if len(g.fails) < g.limit {
		return false
	}
	g.fails = nil
	g.lockedUntil = now.Add(g.window)
	return true
}
