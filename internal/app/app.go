package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rendau/mobone/v2"
	"github.com/samber/lo"

	"github.com/rendau/pulse/internal/config"
	"github.com/rendau/pulse/internal/constant"
	domainClusterServiceP "github.com/rendau/pulse/internal/domain/cluster/service"
	domainDependencyRepoDbP "github.com/rendau/pulse/internal/domain/dependency/repo/db"
	domainDependencyServiceP "github.com/rendau/pulse/internal/domain/dependency/service"
	domainDeployRepoDbP "github.com/rendau/pulse/internal/domain/deploy/repo/db"
	domainDeployServiceP "github.com/rendau/pulse/internal/domain/deploy/service"
	domainEdgeServiceP "github.com/rendau/pulse/internal/domain/edge/service"
	domainEventServiceP "github.com/rendau/pulse/internal/domain/event/service"
	domainLogsServiceP "github.com/rendau/pulse/internal/domain/logs/service"
	domainOAuthRepoDbP "github.com/rendau/pulse/internal/domain/oauth/repo/db"
	domainOAuthServiceP "github.com/rendau/pulse/internal/domain/oauth/service"
	domainSnapshotModel "github.com/rendau/pulse/internal/domain/snapshot/model"
	domainSnapshotServiceP "github.com/rendau/pulse/internal/domain/snapshot/service"
	domainSvcRepoDbP "github.com/rendau/pulse/internal/domain/svc/repo/db"
	domainSvcServiceP "github.com/rendau/pulse/internal/domain/svc/service"
	domainWorkloadRepoDbP "github.com/rendau/pulse/internal/domain/workload/repo/db"
	domainWorkloadServiceP "github.com/rendau/pulse/internal/domain/workload/service"
	handlerMcpP "github.com/rendau/pulse/internal/handler/mcp"
	handlerOAuthP "github.com/rendau/pulse/internal/handler/oauth"
	"github.com/rendau/pulse/internal/infra/pulsekit"
	serviceAlertmanagerServiceP "github.com/rendau/pulse/internal/service/alertmanager/service"
	serviceGithubServiceP "github.com/rendau/pulse/internal/service/github/service"
	serviceIndexerModel "github.com/rendau/pulse/internal/service/indexer/model"
	serviceIndexerServiceP "github.com/rendau/pulse/internal/service/indexer/service"
	serviceK8sServiceP "github.com/rendau/pulse/internal/service/k8s/service"
	serviceKusecServiceP "github.com/rendau/pulse/internal/service/kusec/service"
	serviceLokiServiceP "github.com/rendau/pulse/internal/service/loki/service"
	servicePiiServiceP "github.com/rendau/pulse/internal/service/pii/service"
	servicePrometheusServiceP "github.com/rendau/pulse/internal/service/prometheus/service"
	servicePulseagentServiceP "github.com/rendau/pulse/internal/service/pulseagent/service"
	serviceRegistryServiceP "github.com/rendau/pulse/internal/service/registry/service"
	serviceRutoServiceP "github.com/rendau/pulse/internal/service/ruto/service"
	serviceSelfreportServiceP "github.com/rendau/pulse/internal/service/selfreport/service"
	serviceSelfstatusServiceP "github.com/rendau/pulse/internal/service/selfstatus/service"
	serviceSvcproxyModel "github.com/rendau/pulse/internal/service/svcproxy/model"
	serviceSvcproxyServiceP "github.com/rendau/pulse/internal/service/svcproxy/service"
	usecaseCatalogP "github.com/rendau/pulse/internal/usecase/catalog"
	usecaseClusterP "github.com/rendau/pulse/internal/usecase/cluster"
	usecaseDependenciesP "github.com/rendau/pulse/internal/usecase/dependencies"
	usecaseEdgeP "github.com/rendau/pulse/internal/usecase/edge"
	usecaseEndpointsP "github.com/rendau/pulse/internal/usecase/endpoints"
	usecaseFindingP "github.com/rendau/pulse/internal/usecase/finding"
	usecaseLogsP "github.com/rendau/pulse/internal/usecase/logs"
	usecaseOAuthP "github.com/rendau/pulse/internal/usecase/oauth"
	usecasePublicapiP "github.com/rendau/pulse/internal/usecase/publicapi"
	usecaseSnapshotP "github.com/rendau/pulse/internal/usecase/snapshot"
	usecaseSystemP "github.com/rendau/pulse/internal/usecase/system"
	usecaseTimelineP "github.com/rendau/pulse/internal/usecase/timeline"
)

type App struct {
	pgpool *pgxpool.Pool

	indexer *serviceIndexerServiceP.Service
	// pulsekit — манифест и ручка состояния самого pulse (фоновые проверки источников)
	pulsekit *pulsekit.Kit

	// oauthUsecase — OAuth MCP-порта (фоновая чистка токенов); nil — OAuth выключен
	oauthUsecase *usecaseOAuthP.Usecase

	mcpServer        *mcp.Server
	mcpHttpServer    *http.Server
	systemHttpServer *http.Server

	ctx       context.Context
	ctxCancel context.CancelFunc

	exitCode int
}

func (a *App) Init() {
	var err error

	a.ctx, a.ctxCancel = context.WithCancel(context.Background())

	// logger
	initLogger(config.Conf.Debug, config.Conf.LogLevel)
	slog.Info("starting " + constant.ServiceName + " " + constant.Version)

	// rules (yaml)
	rules, err := config.LoadRules(config.Conf.RulesPath)
	errCheck(err, "config.LoadRules")

	// pgpool
	a.pgpool, err = initPgPool(config.Conf.PgDsn)
	errCheck(err, "pgpool init")

	// migrations
	{
		runMigrations()
		slog.Info("PG-migrations have been successfully applied")
	}

	// sources
	k8sService := serviceK8sServiceP.New(config.Conf.KubeConfig, config.Conf.KubeContext, rules.Indexer.ExcludeNamespaces)
	githubService := serviceGithubServiceP.New(config.Conf.GithubToken)
	registryService := serviceRegistryServiceP.New(map[string]string{"ghcr.io": config.Conf.RegistryToken})

	// опциональные источники: nil-указатель = не сконфигурирован (виден в ping как disabled)
	var prometheusService *servicePrometheusServiceP.Service
	if config.Conf.PrometheusUrl != "" {
		prometheusService = servicePrometheusServiceP.New(config.Conf.PrometheusUrl,
			servicePrometheusServiceP.Auth{Token: config.Conf.PrometheusToken, OrgId: config.Conf.PrometheusOrgId})
	}

	var lokiService *serviceLokiServiceP.Service
	if config.Conf.LokiUrl != "" {
		lokiService = serviceLokiServiceP.New(config.Conf.LokiUrl,
			serviceLokiServiceP.Auth{Token: config.Conf.LokiToken, OrgId: config.Conf.LokiOrgId})
	}

	var alertmanagerService *serviceAlertmanagerServiceP.Service
	if config.Conf.AlertmanagerUrl != "" {
		alertmanagerService = serviceAlertmanagerServiceP.New(config.Conf.AlertmanagerUrl,
			serviceAlertmanagerServiceP.Auth{Token: config.Conf.AlertmanagerToken})
	}

	var rutoService *serviceRutoServiceP.Service
	if config.Conf.RutoUrl != "" {
		rutoService = serviceRutoServiceP.New(config.Conf.RutoUrl)
	}

	var kusecService *serviceKusecServiceP.Service
	if config.Conf.KusecUrl != "" {
		kusecService = serviceKusecServiceP.New(config.Conf.KusecUrl, serviceKusecServiceP.Auth{Token: config.Conf.KusecToken})
	}

	// system
	var systemUsecase *usecaseSystemP.Usecase
	{
		sources := []usecaseSystemP.Source{
			{Name: constant.SourcePostgres, Ping: a.pgpool.Ping},
			{Name: constant.SourceK8s, Ping: k8sService.Ping},
			{Name: constant.SourceGithub, Ping: githubService.Ping},
		}
		for _, m := range lo.UniqBy(rules.ImageMapping, func(m config.ImageMapping) string { return m.Registry }) {
			sources = append(sources, usecaseSystemP.Source{
				Name: constant.SourceRegistry + ":" + m.Registry,
				Ping: func(ctx context.Context) error { return registryService.Ping(ctx, m.Registry) },
			})
		}
		sources = append(sources,
			usecaseSystemP.Source{Name: constant.SourcePrometheus, Ping: optionalPing(prometheusService)},
			usecaseSystemP.Source{Name: constant.SourceLoki, Ping: optionalPing(lokiService)},
			usecaseSystemP.Source{Name: constant.SourceAlertmanager, Ping: optionalPing(alertmanagerService)},
			usecaseSystemP.Source{Name: constant.SourceRuto, Ping: optionalPing(rutoService)},
			usecaseSystemP.Source{Name: constant.SourceKusec, Ping: optionalPing(kusecService)},
		)

		systemUsecase = usecaseSystemP.New(sources)
	}

	// pulsekit (манифест pulse: сведения о себе и фоновые проверки источников — ручка состояния)
	a.pulsekit = newPulsekit()
	{
		a.pulsekit.Depend("postgres", "postgres", pulsekit.Host(config.Conf.PgDsn), true, a.pgpool.Ping).Affects("каталог сервисов и история деплоев")
		a.pulsekit.Depend("kubernetes", "http", "kubernetes API", true, k8sService.Ping).Affects("состояние сервисов и индексер")
		a.pulsekit.Depend("github", "http", "api.github.com", false, githubService.Ping).Affects("коммиты и что не выкачено")
		for _, m := range lo.UniqBy(rules.ImageMapping, func(m config.ImageMapping) string { return m.Registry }) {
			a.pulsekit.Depend("registry_"+strings.NewReplacer(".", "_", "-", "_").Replace(m.Registry), "http", m.Registry, false,
				func(ctx context.Context) error { return registryService.Ping(ctx, m.Registry) })
		}
		optional := []struct {
			id, url string
			ping    func(ctx context.Context) error
		}{
			{"prometheus", config.Conf.PrometheusUrl, optionalPing(prometheusService)},
			{"loki", config.Conf.LokiUrl, optionalPing(lokiService)},
			{"alertmanager", config.Conf.AlertmanagerUrl, optionalPing(alertmanagerService)},
			{"ruto", config.Conf.RutoUrl, optionalPing(rutoService)},
			{"kusec", config.Conf.KusecUrl, optionalPing(kusecService)},
		}
		for _, src := range optional {
			if src.url != "" {
				a.pulsekit.Depend(src.id, "http", pulsekit.Host(src.url), false, src.ping)
			}
		}
	}

	// svc (каталог сервисов)
	svcRepo := domainSvcRepoDbP.New(a.pgpool)
	svcService := domainSvcServiceP.New(svcRepo)

	// workload
	workloadRepo := domainWorkloadRepoDbP.New(a.pgpool)
	workloadService := domainWorkloadServiceP.New(workloadRepo)

	// deploy (история деплоев)
	deployRepo := domainDeployRepoDbP.New(a.pgpool)
	deployService := domainDeployServiceP.New(deployRepo)

	// dependency (граф связей)
	dependencyRepo := domainDependencyRepoDbP.New(a.pgpool)
	dependencyService := domainDependencyServiceP.New(dependencyRepo)

	// event (нормализация событий)
	eventService := domainEventServiceP.New()

	// caller: вызовы ручек сервисов через их k8s Service — прямо (свой Service — через localhost)
	// или через API-сервер (локально)
	var caller interface {
		usecaseEndpointsP.CallerI
		serviceIndexerServiceP.ServiceGetterI
	} = serviceSvcproxyServiceP.New(k8sService)
	if config.Conf.EndpointCallMode == "k8s-proxy" {
		caller = k8sProxyCaller{k8sService}
		slog.Info("service calls go through kubernetes API proxy (services/proxy)")
	}

	// pii (карты и учётные данные вырезаются; телефоны и email от модели прячет агент)
	piiService := servicePiiServiceP.New(servicePiiServiceP.Config{CountryCode: rules.Manifest.PhoneCountryCode})

	// self status (ручка состояния сервиса из манифеста)
	selfStatusService := serviceSelfstatusServiceP.New(
		serviceSelfstatusServiceP.Config{Path: rules.Manifest.Path + "/status", CacheTtl: rules.Manifest.StatusCache},
		caller, piiService,
	)
	// self report (самоотчёт сервиса через k8s Service: объявленные зависимости и объекты) — снапшоту и кластеру
	selfReportService := serviceSelfreportServiceP.New(selfStatusService)

	// indexer
	if config.Conf.IndexerEnabled {
		// nil-указатель нельзя класть в интерфейс напрямую: получится ненулевой интерфейс
		var rutoClient serviceIndexerServiceP.RutoI
		if rutoService != nil {
			rutoClient = rutoService
		}

		a.indexer = serviceIndexerServiceP.New(
			serviceIndexerModel.Config{
				Cluster:    config.Conf.ClusterName,
				Interval:   config.Conf.IndexerInterval,
				StaleAfter: rules.Indexer.StaleAfter,
				ImageMapping: lo.Map(rules.ImageMapping, func(m config.ImageMapping, _ int) serviceIndexerModel.ImageMapping {
					return serviceIndexerModel.ImageMapping{Registry: m.Registry, RepoTemplate: m.RepoTemplate, Org: m.Org, Path: m.Path}
				}),
				RutoGatewayService: rules.Ruto.GatewayService,
				Manifest: serviceIndexerModel.ManifestConfig{
					Path:         rules.Manifest.Path,
					ServicePort:  rules.Manifest.ServicePort,
					RefreshAfter: rules.Manifest.RefreshAfter,
					RetryAfter:   rules.Manifest.RetryAfter,
				},
			},
			k8sService, githubService, registryService, svcService, workloadService, deployService, dependencyService, rutoClient,
			caller,
		)
	}

	// диагностическая ручка pulse: последний цикл индексера
	handleIndexerCycle(a.pulsekit, a.indexer)

	// catalog
	catalogUsecase := usecaseCatalogP.New(svcService, workloadService, k8sService)

	// logs
	var logsUsecase *usecaseLogsP.Usecase
	{
		// nil-указатель нельзя класть в интерфейс напрямую: получится ненулевой интерфейс
		var lokiClient usecaseLogsP.LokiI
		if lokiService != nil {
			lokiClient = lokiService
		}

		logsUsecase = usecaseLogsP.New(
			usecaseLogsP.Config{
				MaxLines:        rules.Logs.MaxLines,
				MaxPatterns:     rules.Logs.MaxPatterns,
				RawLimit:        rules.Logs.RawLimit,
				MaxWindow:       rules.Logs.MaxWindow,
				DefaultSelector: rules.Logs.DefaultSelector,
				ClusterSelector: rules.Logs.ClusterSelector,
				Retention:       rules.Logs.Retention,
				SearchBudget:    rules.Logs.SearchBudget,
			},
			svcService, workloadService, k8sService, lokiClient, domainLogsServiceP.New(), piiService,
		)
	}

	// snapshot
	var snapshotUsecase *usecaseSnapshotP.Usecase
	{
		rulesService := domainSnapshotServiceP.New(domainSnapshotServiceP.Config{
			AnomalyThresholdPct: rules.Snapshot.AnomalyThresholdPct,
		})

		// nil-указатель нельзя класть в интерфейс напрямую: получится ненулевой интерфейс
		var prometheusClient usecaseSnapshotP.PrometheusI
		if prometheusService != nil {
			prometheusClient = prometheusService
		}
		var alertmanagerClient usecaseSnapshotP.AlertmanagerI
		if alertmanagerService != nil {
			alertmanagerClient = alertmanagerService
		}
		// логи есть и без Loki: запасной источник — Kubernetes API (живые поды)
		var logsClient usecaseSnapshotP.LogsI = logsUsecase

		snapshotUsecase = usecaseSnapshotP.New(
			usecaseSnapshotP.Config{
				Deadline:  rules.Snapshot.Deadline,
				MaxEvents: rules.Snapshot.MaxEvents,
				MaxAlerts: rules.Snapshot.MaxAlerts,
				DefaultMetrics: lo.Map(rules.Snapshot.DefaultMetrics, func(m config.MetricDef, _ int) domainSnapshotModel.MetricDef {
					return domainSnapshotModel.MetricDef{Id: m.Id, Title: m.Title, PromQL: m.PromQL, Unit: m.Unit, Direction: m.Direction}
				}),
				PublicMetrics: lo.Map(rules.Snapshot.PublicMetrics, func(m config.MetricDef, _ int) domainSnapshotModel.MetricDef {
					return domainSnapshotModel.MetricDef{Id: m.Id, Title: m.Title, PromQL: m.PromQL, Unit: m.Unit, Direction: m.Direction}
				}),
				MaxWindow: rules.Metrics.MaxWindow,
				MaxSeries: rules.Metrics.MaxSeries,
				MaxPoints: rules.Metrics.MaxPoints,
				TopErrors: rules.Logs.TopErrors,
			},
			svcService, workloadService, dependencyService, k8sService, prometheusClient, alertmanagerClient, logsClient, eventService, rulesService,
			selfReportService,
		)
	}

	// timeline
	var timelineUsecase *usecaseTimelineP.Usecase
	{
		var kusecClient usecaseTimelineP.KusecI
		if kusecService != nil {
			kusecClient = kusecService
		}
		var prometheusClient usecaseTimelineP.PrometheusI
		if prometheusService != nil {
			prometheusClient = prometheusService
		}

		timelineUsecase = usecaseTimelineP.New(
			usecaseTimelineP.Config{
				Deadline:              rules.Timeline.Deadline,
				MaxEvents:             rules.Timeline.MaxEvents,
				CommitsLimit:          rules.Timeline.CommitsLimit,
				MaxServicesForCommits: rules.Timeline.MaxServicesForCommits,
			},
			svcService, workloadService, deployService, k8sService, githubService, kusecClient, prometheusClient,
			eventService, domainSnapshotServiceP.New(domainSnapshotServiceP.Config{AnomalyThresholdPct: rules.Snapshot.AnomalyThresholdPct}),
		)
	}

	// dependencies
	dependenciesUsecase := usecaseDependenciesP.New(
		usecaseDependenciesP.Config{MaxNodes: rules.Dependencies.MaxNodes, MaxDepth: rules.Dependencies.MaxDepth, HealthDeadline: rules.Snapshot.Deadline},
		svcService, workloadService, dependencyService, k8sService,
		domainSnapshotServiceP.New(domainSnapshotServiceP.Config{AnomalyThresholdPct: rules.Snapshot.AnomalyThresholdPct}),
	)

	// public api (внешний контур через gateway ruto)
	var publicApiUsecase *usecasePublicapiP.Usecase
	{
		var rutoClient usecasePublicapiP.RutoI
		if rutoService != nil {
			rutoClient = rutoService
		}
		var prometheusClient usecasePublicapiP.PrometheusI
		if prometheusService != nil {
			prometheusClient = prometheusService
		}

		publicApiUsecase = usecasePublicapiP.New(
			usecasePublicapiP.Config{
				Deadline:       rules.Ruto.Deadline,
				MaxEndpoints:   rules.Ruto.MaxEndpoints,
				RequestsMetric: rules.Ruto.RequestsMetric,
				DurationMetric: rules.Ruto.DurationMetric,
			},
			svcService, dependencyService, rutoClient, prometheusClient,
		)
	}

	// endpoints (прокси к диагностическим ручкам)
	var endpointsUsecase *usecaseEndpointsP.Usecase
	{
		endpointsUsecase = usecaseEndpointsP.New(
			usecaseEndpointsP.Config{
				MaxRows:      rules.Endpoints.MaxRows,
				MaxBodyBytes: rules.Endpoints.MaxBodyBytes,
				MaxTimeout:   rules.Endpoints.MaxTimeout,
			},
			svcService, workloadService, caller, piiService,
		)
	}

	// cluster (здоровье кластера)
	var clusterUsecase *usecaseClusterP.Usecase
	{
		var prometheusClient usecaseClusterP.PrometheusI
		if prometheusService != nil {
			prometheusClient = prometheusService
		}
		var alertmanagerClient usecaseClusterP.AlertmanagerI
		if alertmanagerService != nil {
			alertmanagerClient = alertmanagerService
		}
		var rutoClient usecaseClusterP.RutoI
		if rutoService != nil {
			rutoClient = rutoService
		}
		problems := rules.Ruto.Problems

		clusterUsecase = usecaseClusterP.New(
			usecaseClusterP.Config{
				Deadline:        rules.Cluster.Deadline,
				MaxProblemPods:  rules.Cluster.MaxProblemPods,
				MaxEventReasons: rules.Cluster.MaxEventReasons,
				MaxInfraAlerts:  rules.Cluster.MaxInfraAlerts,
				MaxLogServices:  rules.Cluster.MaxLogServices,
				Metrics: lo.Map(rules.Cluster.Metrics, func(m config.MetricDef, _ int) domainSnapshotModel.MetricDef {
					return domainSnapshotModel.MetricDef{Id: m.Id, Title: m.Title, PromQL: m.PromQL, Unit: m.Unit, Direction: m.Direction}
				}),
				Public: usecaseClusterP.PublicConfig{
					GatewayService: rules.Ruto.GatewayService,
					RequestsMetric: rules.Ruto.RequestsMetric,
					DurationMetric: rules.Ruto.DurationMetric,
					MaxApps:        problems.MaxApps,
				},
			},
			svcService, selfReportService, workloadService, k8sService, prometheusClient, alertmanagerClient, logsUsecase,
			rutoClient, dependencyService,
			domainClusterServiceP.New(domainClusterServiceP.Config{
				PendingPodsThreshold: rules.Cluster.PendingPodsThreshold,
				ProblemPodsThreshold: rules.Cluster.ProblemPodsThreshold,
				Temp:                 domainClusterServiceP.TempConfig{Margin: rules.Cluster.NodeTemp.Margin, Hot: rules.Cluster.NodeTemp.Hot},
				Public: domainClusterServiceP.PublicConfig{
					MinRequests: problems.MinRequests, MinErrors: problems.MinErrors, ErrorRate: problems.ErrorRate,
					ErrorFactor: problems.ErrorFactor, SlowP95: problems.SlowP95, SlowFactor: problems.SlowFactor,
					TrafficMin: problems.TrafficMin, TrafficDrop: problems.TrafficDrop, BackendErrorsMin: problems.BackendErrorsMin,
				},
			}),
			domainSnapshotServiceP.New(domainSnapshotServiceP.Config{AnomalyThresholdPct: rules.Snapshot.AnomalyThresholdPct}),
		)
	}

	// edge (журнал входящих запросов: поиск атак)
	var edgeUsecase *usecaseEdgeP.Usecase
	{
		var lokiClient usecaseEdgeP.LokiI
		if lokiService != nil {
			lokiClient = lokiService
		}
		known, bad := domainEdgeServiceP.ParseKnown(config.Conf.EdgeKnownAddresses)
		if len(bad) > 0 {
			slog.Warn("EDGE_KNOWN_ADDRESSES: entries skipped", "entries", bad)
		}
		edgeUsecase = usecaseEdgeP.New(
			usecaseEdgeP.Config{
				Selector:             rules.Edge.Selector,
				InternalRouterPrefix: rules.Edge.InternalRouterPrefix,
				Sensitive:            rules.Edge.SensitivePaths,
				Known:                known,
				Top:                  rules.Edge.Top,
				CacheTTL:             rules.Edge.CacheTTL,
				QueryTimeout:         rules.Edge.QueryTimeout,
				Deadline:             rules.Edge.Deadline,
				MaxQueries:           rules.Edge.MaxQueries,
				NewLookback:          rules.Edge.NewLookback,
				NewBudget:            rules.Edge.NewBudget,
				ActivityMaxLines:     rules.Edge.ActivityMaxLines,
				ActivityMaxGroups:    rules.Edge.ActivityMaxGroups,
			},
			lokiClient,
		)
	}

	// finding (находки об атаках → лента pulse-agent); без ключа инструмента нет
	// nil-указатель нельзя класть в интерфейс напрямую: получится ненулевой интерфейс
	var findingUsecase usecaseFindingP.FindingI
	if config.Conf.PulseAgentKey != "" {
		findingUsecase = usecaseFindingP.New(servicePulseagentServiceP.New(config.Conf.PulseAgentUrl, config.Conf.PulseAgentKey))
	} else {
		slog.Info("PULSE_AGENT_KEY is empty: report_security_finding is disabled")
	}

	// oauth (вход MCP-клиентов по адресу, коннекторы Claude)
	// nil-указатель нельзя класть в интерфейс напрямую: получится ненулевой интерфейс
	var mcpOAuth mcpOAuthI
	if config.Conf.MCPOAuthEnabled {
		errCheck(mcpOAuthConfigCheck(), "mcp oauth config")

		txm := mobone.NewTransactionManager(a.pgpool)
		oauthRepo := domainOAuthRepoDbP.New(a.pgpool, txm)
		oauthService := domainOAuthServiceP.New(oauthRepo)
		a.oauthUsecase = usecaseOAuthP.New(
			usecaseOAuthP.Config{
				Enabled:      true,
				Issuer:       config.Conf.MCPPublicUrl,
				Keys:         config.Conf.MCPExternalTokens,
				RedirectUris: config.Conf.MCPOAuthRedirectUris,
				AccessTTL:    config.Conf.MCPOAuthAccessTTL,
				RefreshTTL:   config.Conf.MCPOAuthRefreshTTL,

				KeyFailLimit:  config.Conf.MCPOAuthKeyFailLimit,
				KeyFailWindow: config.Conf.MCPOAuthKeyFailWindow,
			},
			oauthService,
			domainOAuthServiceP.NewClientCodec(config.Conf.MCPOAuthSecret),
			txm,
		)
		mcpOAuth = handlerOAuthP.New(a.oauthUsecase)
	}

	// mcp server
	{
		handler := handlerMcpP.New(systemUsecase, catalogUsecase, snapshotUsecase, logsUsecase, timelineUsecase, dependenciesUsecase, publicApiUsecase, endpointsUsecase, clusterUsecase, edgeUsecase, findingUsecase)
		a.mcpServer = MCPServerCreate(handler.Register)
		// внешним клиентам — свой сервер с инструментами, которых нет у агента pulse-agent
		var externalServer *mcp.Server
		if findingUsecase != nil {
			externalServer = MCPExternalServerCreate(handler.RegisterExternal)
		}
		a.mcpHttpServer = MCPHttpServerCreate(config.Conf.MCPPort,
			config.Conf.MCPAuthToken, config.Conf.MCPExternalTokens, mcpOAuth, a.mcpServer, externalServer)
	}

	// system http server (healthcheck, readiness, docs, metrics)
	{
		a.systemHttpServer = SystemHttpServerCreate(config.Conf.SystemHttpPort, a.pgpool.Ping, a.pulsekit.Register)
	}
}

func (a *App) PreStartHook() {
	slog.Info("PreStartHook")
}

func (a *App) Start() {
	slog.Info("Starting")

	// indexer
	// pulsekit
	a.pulsekit.Start(a.ctx)

	if a.indexer != nil {
		a.indexer.Start(a.ctx)
		slog.Info("indexer started", "interval", config.Conf.IndexerInterval.String())
	}

	// oauth cleanup
	if a.oauthUsecase != nil {
		a.oauthUsecase.Start(a.ctx, time.Hour)
	}

	// mcp http server
	{
		go func() {
			err := a.mcpHttpServer.ListenAndServe()
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCheck(err, "mcp-http-server stopped")
			}
		}()
		slog.Info("mcp-http-server started "+a.mcpHttpServer.Addr, "oauth", a.oauthUsecase != nil)
	}

	// system http server
	{
		go func() {
			err := a.systemHttpServer.ListenAndServe()
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCheck(err, "system-http-server stopped")
			}
		}()
		slog.Info("system-http-server started " + a.systemHttpServer.Addr)
	}
}

func (a *App) Listen() {
	signalCtx, signalCtxCancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer signalCtxCancel()

	// wait signal
	<-signalCtx.Done()
}

func (a *App) Stop() {
	slog.Info("Shutting down...")

	// stop context
	a.ctxCancel()

	// mcp http server
	{
		ctx, ctxCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ctxCancel()

		if err := a.mcpHttpServer.Shutdown(ctx); err != nil {
			slog.Error("mcp-http-server shutdown error", "error", err)
			a.exitCode = 1
		}
	}

	// system http server
	{
		ctx, ctxCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer ctxCancel()

		if err := a.systemHttpServer.Shutdown(ctx); err != nil {
			slog.Error("system-http-server shutdown error", "error", err)
			a.exitCode = 1
		}
	}
}

func (a *App) WaitJobs() {
	slog.Info("waiting jobs")

	// indexer
	// pulsekit
	a.pulsekit.Wait()

	if a.indexer != nil {
		a.indexer.Wait()
	}

	// oauth cleanup
	if a.oauthUsecase != nil {
		a.oauthUsecase.Wait()
	}
}

func (a *App) Exit() {
	slog.Info("Exit")

	a.pgpool.Close()

	os.Exit(a.exitCode)
}

// k8sProxyCaller адаптирует ProxyGetService клиента k8s под вызов через Service (локальная разработка).
type k8sProxyCaller struct {
	k8s *serviceK8sServiceP.Service
}

func (c k8sProxyCaller) GetService(ctx context.Context, target serviceSvcproxyModel.ServiceTarget, path string, query, headers map[string]string, maxBytes int64) (*serviceSvcproxyModel.Response, error) {
	status, body, err := c.k8s.ProxyGetService(ctx, target.Namespace, target.Service, target.Port, path, query, headers, maxBytes+1)
	if err != nil {
		return nil, err
	}
	resp := &serviceSvcproxyModel.Response{StatusCode: status, Body: body}
	if int64(len(body)) > maxBytes {
		resp.Body, resp.Truncated = body[:maxBytes], true
	}
	return resp, nil
}

// pinger — общий срез клиентов источников для ping.
type pinger interface {
	Ping(ctx context.Context) error
}

// optionalPing возвращает nil для выключенного конфигом источника (nil-указатель),
// чтобы ping показал его как disabled, а не как ошибку.
func optionalPing[T any, PT interface {
	*T
	pinger
}](client PT) func(ctx context.Context) error {
	if client == nil {
		return nil
	}
	return client.Ping
}

func errCheck(err error, msg string) {
	if err != nil {
		if msg != "" {
			err = fmt.Errorf("%s: %w", msg, err)
		}
		slog.Error(err.Error())
		os.Exit(1)
	}
}
