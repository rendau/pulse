package config

import (
	"time"

	"github.com/caarlos0/env/v9"
	_ "github.com/joho/godotenv/autoload"
)

// Conf — параметры окружения: подключения, порты, токены.
// Структурные правила (маппинг образов, исключения namespace) — в yaml, см. rules.go.
var Conf = struct {
	Debug    bool   `env:"DEBUG" envDefault:"false"`
	LogLevel string `env:"LOG_LEVEL" envDefault:"info"`

	SystemHttpPort string `env:"SYSTEM_HTTP_PORT" envDefault:"3003"` // healthcheck, readiness, metrics, docs

	// MCP — свой порт (наружу публикуется только он)
	// bearer-токены: MCP_AUTH_TOKEN — агента pulse_agent (ходит изнутри кластера; только ему —
	// ответы ручек для человека, audience: human), MCP_EXTERNAL_TOKENS — внешних клиентов
	// (агенты, люди) через запятую, у каждого свой; оба пусты — без проверки (локальная разработка)
	MCPPort           string   `env:"MCP_PORT" envDefault:"5060"`
	MCPAuthToken      string   `env:"MCP_AUTH_TOKEN"`
	MCPExternalTokens []string `env:"MCP_EXTERNAL_TOKENS" envSeparator:","`

	// OAuth для MCP-клиентов, подключающихся по адресу (коннекторы Claude); токены выше работают
	// рядом. Подключение разрешает человек, знающий один из MCP_EXTERNAL_TOKENS, на странице
	// согласия pulse. MCPPublicUrl — адрес MCP-порта как его видят клиенты (с путём, если порт
	// опубликован под путём);
	// MCPOAuthSecret — ключ подписи client_id (≥32 символов; смена — клиенты подключаются заново).
	MCPOAuthEnabled      bool          `env:"MCP_OAUTH_ENABLED" envDefault:"false"`
	MCPPublicUrl         string        `env:"MCP_PUBLIC_URL"`
	MCPOAuthSecret       string        `env:"MCP_OAUTH_SECRET"`
	MCPOAuthRedirectUris []string      `env:"MCP_OAUTH_REDIRECT_URIS" envSeparator:"," envDefault:"https://claude.ai/api/mcp/auth_callback,https://claude.com/api/mcp/auth_callback,https://antigravity.google/oauth-callback,http://localhost,http://127.0.0.1"`
	MCPOAuthAccessTTL    time.Duration `env:"MCP_OAUTH_ACCESS_TTL" envDefault:"1h"`
	MCPOAuthRefreshTTL   time.Duration `env:"MCP_OAUTH_REFRESH_TTL" envDefault:"720h"`
	// столько неверных ключей за окно со всех адресов вместе закрывают страницу согласия на окно
	// (на под); 0 — без порога
	MCPOAuthKeyFailLimit  int           `env:"MCP_OAUTH_KEY_FAIL_LIMIT" envDefault:"30"`
	MCPOAuthKeyFailWindow time.Duration `env:"MCP_OAUTH_KEY_FAIL_WINDOW" envDefault:"1h"`

	// путь к yaml с правилами; отсутствие файла — не ошибка, берутся дефолты
	RulesPath string `env:"RULES_PATH" envDefault:"./conf.yml"`

	PgDsn string `env:"PG_DSN"`

	// kubernetes: пусто — in-cluster конфиг; иначе путь к kubeconfig (локальная разработка)
	KubeConfig  string `env:"KUBECONFIG"`
	KubeContext string `env:"KUBE_CONTEXT"`
	ClusterName string `env:"CLUSTER_NAME" envDefault:"default"`

	// github; RegistryToken — доступ к ghcr.io (по умолчанию тот же GITHUB_TOKEN)
	GithubToken   string `env:"GITHUB_TOKEN"`
	RegistryToken string `env:"REGISTRY_TOKEN" envDefault:"${GITHUB_TOKEN}" envExpand:"true"`

	// источники телеметрии: пустой URL — источник выключен.
	// Авторизация: *_TOKEN — bearer; basic-auth — через userinfo в URL (https://user:pass@host);
	// *_ORG_ID — заголовок X-Scope-OrgID для мультитенантных Loki/Mimir/Cortex.
	PrometheusUrl   string `env:"PROMETHEUS_URL"`
	PrometheusToken string `env:"PROMETHEUS_TOKEN"`
	PrometheusOrgId string `env:"PROMETHEUS_ORG_ID"`

	LokiUrl   string `env:"LOKI_URL"`
	LokiToken string `env:"LOKI_TOKEN"`
	LokiOrgId string `env:"LOKI_ORG_ID"`

	AlertmanagerUrl   string `env:"ALERTMANAGER_URL"`
	AlertmanagerToken string `env:"ALERTMANAGER_TOKEN"`

	// ruto-core (API-gateway): опубликованные маршруты — служебный порт core, http://ruto-core.<ns>.svc:3003
	RutoUrl string `env:"RUTO_URL"`

	// свои адреса для журнала входящих запросов (get_edge_traffic): «адрес_или_подсеть=метка»
	// через запятую — офис, выходы кластеров, коннекторы; у таких адресов метка own
	EdgeKnownAddresses []string `env:"EDGE_KNOWN_ADDRESSES" envSeparator:","`

	// pulse-agent: находки об атаках (report_security_finding) — POST /v1/findings с ключом клиента
	// pulse из API_KEYS pulse-agent; пустой ключ — инструмента нет
	PulseAgentUrl string `env:"PULSE_AGENT_URL" envDefault:"http://pulse-agent.default"`
	PulseAgentKey string `env:"PULSE_AGENT_KEY"`

	// kusec: configmaps, secrets, env (интеграция после получения проекта kusec)
	KusecUrl   string `env:"KUSEC_URL"`
	KusecToken string `env:"KUSEC_TOKEN"`

	// вызовы ручек сервисов через их k8s Service (манифест, ручка состояния, диагностические
	// ручки): direct — по DNS-имени Service (в кластере); k8s-proxy — через API-сервер (локальная
	// разработка, нужен RBAC services/proxy)
	EndpointCallMode string `env:"ENDPOINT_CALL_MODE" envDefault:"direct"`

	// индексер топологии
	IndexerInterval time.Duration `env:"INDEXER_INTERVAL" envDefault:"5m"`
	IndexerEnabled  bool          `env:"INDEXER_ENABLED" envDefault:"true"`
}{}

func init() {
	if err := env.Parse(&Conf); err != nil {
		panic(err)
	}
}
