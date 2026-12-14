# CLAUDE.md

Руководство для Claude Code по работе с этим репозиторием. Go-сервис на Clean Architecture + DDD:
MCP-сервер (streamable HTTP, `github.com/modelcontextprotocol/go-sdk`), Postgres (pgx/mobone),
клиенты Kubernetes/GitHub/registry/Prometheus/Loki/Alertmanager.

Принятые решения (отклонения от первоначальной постановки и шаблона):
- gRPC/grpc-gateway/proto из шаблона убраны — транспорт только MCP поверх HTTP.
- Теги образов в кластере — `latest` (keel), поэтому `deployed_commit` берётся не из тега,
  а из digest запущенного пода → OCI-label `org.opencontainers.image.revision` (registry API),
  а если label'а нет (сервисы собираются без них, правки CI сервисов не делаем) — digest → версия
  пакета ghcr (время публикации) → push-запуск GitHub Actions в это время → `head_sha`.
  Если тег похож на SHA — используется тег.
- jsonb-колонка `service.metadata` хранится байтовым способом (`[]byte` + repo-локальная DTO).

Конвенции этого стека вынесены в глобальные Claude Code скиллы (`crud`, `mobone`,
`golang-service`, `golang-samber-lo`) — они подхватываются автоматически по описанию.

---

## Структура проекта

### Верхний уровень
- `cmd/main.go` — entrypoint, поднимает `internal/app.App`.
- `internal/` — бизнес-логика и инфраструктура (закрытые пакеты).
- `migrations/` — SQL миграции Postgres (единый `000001_init` до первого деплоя).
- `conf.example.yml` — пример yaml-правил (`RULES_PATH`, по умолчанию `./conf.yml`).
- `docs/service-manifest.md` — стандарт манифеста для команд (раздел «Для агента» — порядок
  внедрения); `docs/connect-service.md` — короткое задание агенту сервиса, стартовый промпт — одна
  фраза со ссылкой на него (README, «Подключить сервис»). Уроки внедрений — в «Для агента», общими
  словами, без специфики конкретного сервиса.
- `Dockerfile`, `Makefile` — сборка (`make build` подставляет версию через ldflags).
- `.env.example` — пример окружения.

### Внутренние пакеты (`internal/`)
- `internal/app/` — сборка приложения: серверы, миграции, метрики, трассировка, HTTP-gateway, DI.
  - `app.go` — граф зависимостей и запуск компонентов.
  - `mcp_server.go` — MCP-сервер, HTTP-сервер MCP-порта (`MCP_PORT`, дефолт 5060; порт свой —
    транспорт на любом пути, кроме адресов OAuth), bearer-auth middleware (статические токены и access-токены OAuth
    `pso_`; с OAuth 401 несёт `resource_metadata`), проверка конфигурации OAuth на старте;
    `mcp_access_log.go` — журнал запросов MCP-порта (`mcp: request`, вид учётных данных без значений).
  - `system_http_server.go` — системный HTTP-сервер (`SYSTEM_HTTP_PORT`, дефолт 3003):
    /healthcheck, /readiness, /metrics.
  - `migration.go` — запуск миграций из `migrations/`.
- `internal/config/` — `config.go` (env: адреса, токены, порты — **все адреса и токены источников
  только через env**) и `rules.go` (yaml-правила: `image_mapping`, `indexer.*`, `snapshot.*`,
  `metrics.*`, `edge.*`).
- `internal/handler/` — транспортный слой.
  - `mcp/` — MCP-инструменты (`handler.go` — регистрация и описания, по файлу на группу).
  - `mcp/dto/` — преобразование usecase-моделей ↔ JSON-ответы инструментов (теги только тут).
  - `oauth/` — OAuth 2.1 на MCP-порту (`MCP_OAUTH_ENABLED`, README «Вход через OAuth»): метаданные
    (RFC 9728/8414; если `MCP_PUBLIC_URL` с путём — под ним, в форме RFC и в корне), регистрация (RFC 7591),
    `/token`, `/revoke`, страница согласия `/authorize` (html/template; пользователей у pulse нет —
    разрешает ключ доступа из `MCP_EXTERNAL_TOKENS`, не `MCP_AUTH_TOKEN`; неверный ключ — задержка 1 с;
    общий на все адреса порог неверных ключей закрывает согласие для всех на окно — `usecase/oauth/keyguard.go`:
    атакующий с многими адресами счётчик на адрес обходит).
- `internal/infra/httpx/` — единая фабрика http-клиентов (таймауты, лимиты; все клиенты только через неё).
- `internal/infra/pulsekit/` — манифест сервиса по стандарту (`docs/service-manifest.md`) для самого pulse:
  `Depend(id, kind, target, critical, check).Affects("…")` — зависимость, что она ломает, и её фоновая
  проверка (ручка состояния, своё сообщение вместо текста ошибки — `Describe`; `Problem` — свой статус;
  `NewPassive` — проверка по исходам настоящих вызовов для платных API), `Host` — хост из URL/DSN/gRPC-адреса (небезопасный
  target → `unknown`, без паники), `Gauge`/`GaugeTime` — показатели состояния, `Metric`, `ErrorPattern`,
  `Service.Runbooks`, `Handle[T]` — диагностическая ручка, схема ответа из Go-типа (json-теги,
  `pulse:"personal=…,maxLength=…,maxItems=…,enum=a|b,description=…"` — description последним), лог
  каждого вызова с `X-Pulse-Request-Id` (`RequestId(ctx)`), `CheckEndpoint` — сверка ответа со схемой
  для тестов сервиса; нарушение стандарта при объявлении — не паника: элемент не публикуется, причина —
  в лог и `Problems()`; длинный текст (100/500, описание ручки 1000) — `Warnings()`.
  Эталон пакета — этот (`internal/infra/pulsekit`): в сервисы и pulse_agent он копируется файл в файл,
  правки — только здесь; `pulse_test.go` (сверка с `ParseManifest`) есть только у pulse и в сервисы не
  копируется. В gotemplate пакета нет: сервис подключают к pulse отдельно, по просьбе разработчика
  (`docs/service-manifest.md`, «Go: пакет pulsekit»).
  Тест сверяет манифест с `ParseManifest`. Манифест pulse — `app/manifest.go` (зависимости — источники,
  ручка `indexer_last_cycle`), коммит сборки — `constant.Commit` (Makefile, ldflags).
- `internal/util/` — `clientip` (адрес клиента за Cloudflare/ingress), `imageref` (разбор ссылок на образы), `fuzzy` (нечёткое сравнение), `podname` (регэксп и владелец подов workload'а по его виду),
  `window` (разбор окна), `tz` (часовой пояс ответов — Asia/Almaty, база поясов вшита в бинарник; все времена в DTO и в текстах summary/details идут через `tz.In`), `redact` (маскирование конфигурации/секретов/PII — с тестами; `redact.Text` — телефоны,
  email, карты в свободном тексте; `redact.ReplacePII` — те же правила поиска с своей заменой: строки
  логов при чтении из Loki и Kubernetes идут через `pii.Text` — карты маской, до паттернов и ответа;
  значение явного поля `"card":"…"` — целиком, с пробелами), `neterr` (вид сетевой ошибки словами:
  таймаут, соединение отклонено, DNS, нет готовых подов — «нет ответа (таймаут)» в `tried` манифеста).
- `internal/usecase/` — usecase-слой (валидация, оркестрация сервисов и доменных сервисов):
  `system` (ping), `catalog` (resolve/list/info), `snapshot` (fan-out снапшота, query_metrics),
  `logs` (query_logs, top_errors), `timeline` (get_timeline, get_changes), `dependencies`
  (get_dependencies: обход графа в ширину с лимитом узлов, здоровье соседей по подам),
  `endpoints` (call_service_endpoint: ручки только из манифеста сервиса — allowlist по id, только
  GET через k8s Service workload'а (порт `system`, отвечает любой под), параметры по pattern/enum/x-personal (значение
  к одному виду через `pii.Normalize`), ответ — проекция на схему манифеста (`projection.go`: необъявленное и
  не того типа вырезается — `dropped_fields`; x-personal — как есть с отметкой `personal_fields` путь → вид;
  строки по maxLength, массивы по maxItems/max_rows), ошибка ручки — только `error`, `request_id` =
  `X-Pulse-Request-Id`; ручка `audience: human` — только клиенту с правом `constant.ScopeHuman`
  (внутренний токен `MCP_AUTH_TOKEN` — агент pulse, `app/mcp_server.go` → `req.Extra.TokenInfo`),
  остальным — отказ; ответ как есть без проекции (`human.go`: значения полей с именем секрета,
  карты и учётные данные в адресах — маской), схема необязательна; агент пересылает его человеку
  мимо модели), `cluster` (get_cluster_health: ноды, температура нод (`cluster/temperature.go`:
  стандартные метрики node-exporter hwmon, иначе thermal zone; имя ноды — из `node_uname_info` по
  job+instance; по устройству самый горячий датчик и предел из crit/max, мусор выше 150 °C отброшен;
  датчиков нет — у ВМ облака — поля нет; перегрев — проблема ноды `Overheating`, пороги
  `cluster.node_temp`), поды
  по кластеру (под без workload'а каталога — к сервису по репозиторию образа или
  `app.kubernetes.io/managed-by`), Warning-события по причинам с сервисами их объектов, инфра-алерты = не привязанные к каталогу,
  метрики кластера с базовой линией, ошибки в логах всего кластера по сервисам — `log_errors`,
  сервисы, которые сами сообщают о проблеме, — `self_reported`; публичные приложения gateway ruto с
  проблемой — `public_apps`, `cluster/public.go`: всплеск 5xx против доли за сутки до окна, backend
  не ответил gateway (строки `proxy error` в логах gateway, `logs.ServiceLines`) или у него нет готовых
  подов, скрипт трансформации не компилируется/падает (`transform: … failed`, маршрут — по id из
  снапшота ruto), p95 против того же окна вчера (p95 за сутки по 11k серий бакетов — слишком тяжело),
  трафик пропал (≤2% от меньшего из «окном раньше» и «вчера», оба ≥300); формат логов gateway знает
  только `service/ruto` (`GatewayErrorsFilter`/`ParseGatewayError`), пороги — `ruto.problems`,
  правила — `domain/cluster/service/public.go`), `publicapi` (get_public_api: приложения ruto сервиса по рёбрам
  индексера, маршруты из снапшота ruto, трафик из метрик gateway), `edge` (get_edge_traffic, get_client_activity —
  поиск атак по журналу входящих запросов edge-прокси (traefik, JSON access log) в Loki, правила `edge.*`, свои
  адреса — env `EDGE_KNOWN_ADDRESSES`: адрес клиента — `Cf-Connecting-Ip`, иначе `ClientHost`, IPv6 — подсеть /64
  (сводит pulse: `regexReplaceAll` в Loki втрое медленнее); только метрические запросы, строго по одному (замок
  usecase), подстрочный предфильтр до `| json`, `| __error__=""` (иначе не-JSON строки дают сотни серий);
  Loki не отдаёт больше `max_query_series` (дефолт 500) серий даже во внутренней группировке, а адресов за час —
  тысячи: `sum by (ip)` при отказе — частями по окончанию адреса (`shard`, только окна ≤2h; сутки — сотни
  запросов), запросы по списку адресов — половинами (`chunked`); шаги по важности с дедлайном (топ — не больше
  половины времени, затем признаки взлома, чувствительные ручки, коды, подробности, новые адреса, число путей);
  окно длиннее 2h — каждый запрос читает журнал окна целиком (сутки — ~6 ГБ), поэтому адреса считаются сразу с
  классами кода, признаки взлома — одним запросом с чувствительными ручками (`pathSignals`; не влезло — по
  отдельности), число путей — только у подозрительных (≤6, один запрос): сутки — 4 чтения журнала вместо 10;
  «новый» — только по `check_new` (журнал за неделю до окна: сутки — ~6 ГБ и ~10 с на всех ядрах Loki; наблюдатель
  pulse_agent его не просит), сутки назад за запрос с бюджетом; pulse помнит и «встречался», и «не было в промежутке»
  (`absent`, `newcheck.go`): повтор по тому же адресу досматривает только журнал после прошлой проверки и глубже неё; хронология адреса — строки журнала постранично, группы в
  pulse; размер ответа (`DownstreamContentSize`) — у групп и `catch_all`: 2xx одного размера на ≥3 разных путях — одна
  страница на любой путь, 200 на служебный путь без этого не считается доступом; её размер сверяется с ответом на
  главную `/` домена у всех клиентов ±30 мин (`main_page_bytes`), тип ответа — `downstream_Content-Type` (в helm-zeon traefik
  пишет заголовок Content-Type); путь/UA/Referer — недоверенный текст: `edge/service.Clean`, обрезка, отметка в описаниях). Исключение из правила
  «usecase не ходит в соседний usecase»:
  `snapshot` берёт `top_errors` у `logs` через узкий порт `LogsI`, чтобы не дублировать
  селектор + выборку + агрегацию; так же `cluster` берёт `ClusterErrors` у `logs` (порт `LogsI`).
- `internal/domain/` — доменная модель, сервисы и репозитории.
  - `svc`, `workload` — каталог (Postgres); `snapshot` — детерминированные правила снапшота
    (health, summary_hints, базовая линия) без обращения к источникам; `event` — нормализованное
    событие и его нормализация из фактов кластера/деплоев (`event/service`);
    `logs` — нормализация строк и агрегация в паттерны (чистые функции); `deploy` — история
    деплоев (Postgres), пишется индексером при смене образа/digest (digest — с самого свежего
    запущенного пода образа шаблона; пока поды нового образа не запустились, в каталоге остаются
    прошлые образ/digest/коммит, деплой пишет следующий цикл, манифест не ищется — `indexer/service/run.go`); `dependency` — сконфигурированные
    связи «сервис → хост» (Postgres) и разбор адресов из значений конфигурации (`ParseEndpoints`,
    `ClusterHost`); `cluster` — правила здоровья кластера и подсказки (фаза 7.1); `oauth` —
    подключения OAuth (`oauth_grant`: sha256 ключа доступа, которым разрешено) и их токены
    (`oauth_token`, только sha256), stateless `client_id` (`ClientCodec`), PKCE, адреса возврата;
    `repo/mem` — репозиторий в памяти для тестов; `edge` — журнал входящих запросов (чистые функции): разбор
    строки traefik, ключ клиента (`ClientKey`), свои адреса (`ParseKnown`/`KnownLabel`), признаки взлома
    (`Signatures` — список дополняется в коде: подстроки для Loki + регэксп), `NormalizePath` (id → `{id}`), `Clean`.
  - `*/model/` — доменные структуры (entity).
  - `*/service/` — доменные сервисы (инварианты/логика).
  - `*/repo/` — репозитории.
  - `common/` — общие модели/утилиты/PG базовый репозиторий.
- `internal/service/` — сервисы (фоновые/инфраструктурные), для переиспользования или выделения логики:
  `k8s`, `github`, `registry`, `prometheus`, `loki`, `alertmanager`, `kusec` (клиенты источников,
  read-only; kusec — по контракту `docs/monitoring-api.md` проекта kusec, ключ scope=read_only),
  `pii` (персональные данные: **токенов pulse не выдаёт** — телефоны и email отдаются как есть, от
  модели их прячет pulse_agent (токены, ключ `PII_TOKEN_KEY` — у него); `Text` — учётные данные в
  адресах вырезаны, карты — `***` + 4 цифры; `Normalize` — персональный параметр ручки к одному виду;
  `SearchPattern` — телефон с «+» в query_logs → предфильтр и регэксп номера в любом написании,
  email — без регистра; правила поиска PII — общие с `redact.ReplacePII`),
  `ruto` (маршруты gateway со служебного порта ruto-core: `/routes`, кэш по версии `/routes/version`; секретов ruto туда не отдаёт, а клиент и так разбирает только поля маршрутов),
  `svcproxy` (GET через k8s Service по DNS-имени `<service>.<namespace>.svc`, без редиректов;
  свой Service — чей селектор совпал с лейблами своего пода (`k8s.SelfPod`: имя — hostname,
  namespace — из ServiceAccount) — через `127.0.0.1:<targetPort>`: hairpin (под → VIP своего
  Service → этот же под) проходит не во всех сетях, в yc-zeon (kube-proxy iptables без
  Calico/Cilium) соединение висит до таймаута; карта своих Service — кэш 10 мин, на вызов — только
  поиск по ней; вне кластера своих Service нет;
  локально — `ENDPOINT_CALL_MODE=k8s-proxy` через `k8s.ProxyGetService`),
  `indexer` (фоновый обход кластера → каталог + история деплоев), `selfreport` (самоотчёт сервиса:
  ручка состояния через k8s Service каждого workload'а с манифестом (запрос на Service, отвечает
  любой под), худший ответ, зависимости — только
  объявленные, объекты — только из domain; общий для снапшота и `get_cluster_health.self_reported` —
  сервисы, чей самоотчёт не ok или устарел, с подсказками), `selfstatus` (ручка состояния
  сервиса `<manifest.path>/status` через его k8s Service: проверка по стандарту, тексты через
  `pii.Text` — учётные данные вырезаны, карты маской, кэш `manifest.status_cache`).
- `internal/errs/` и `internal/constant/` — общие коды ошибок и константы.

---

## Архитектура: слои и зависимости

- **Transport** (`internal/handler/mcp/*`):
  - Работает только с DTO инструментов и usecase-интерфейсами.
  - Не обращается напрямую к репозиториям и сервисам.
  - Описание инструмента — часть продукта: когда выбирать / когда нет, что возвращает, 4–5 строк.
  - Общее число инструментов — не более 15 у агента pulse-agent и 16 у внешних клиентов (проверяет
    `internal/app/mcp_server_test.go`); новые — объединять с существующими.
  `list_service_endpoints` из первоначальной постановки влит в `get_service_info` (`diagnostic_endpoints`). Сейчас 15
  инструментов: 13 диагностических и 2 поиска атак (`get_edge_traffic`, `get_client_activity`, добавлены 2026-11-24
  по отдельному решению) — лимит исчерпан, новые только объединением с существующими.
- RBAC индексера и инструментов: get на pods/log (логи без Loki); get/list на nodes, deployments, statefulsets, daemonsets, cronjobs, jobs,
  replicasets, pods, events, configmaps, services; для `ENDPOINT_CALL_MODE=k8s-proxy` — get на services/proxy
  (локально; в кластере pulse ходит в Service по DNS-имени).
- **Usecase** (`internal/usecase/*`):
  - Входной слой от транспортного слоя (запросы от внешних систем).
  - Валидация входных параметров.
  - Оркестрация доменных сервисов и сервисов `internal/service/*`.
  - Вход/выход — доменные модели (не protobuf).
  - Желательно не обращается в соседние usecases.
- **Domain** (`internal/domain/*`):
  - `model/` — структуры данных, сущности (entity).
    - **Запрещены теги сериализации** (`json:"..."`, `yaml:"..."` и т.п.) на полях доменной
      модели — она не знает про транспорт и про формат хранения.
  - `service/` — доменные операции и инварианты. Может использовать только репозиторий.
  - `repo/` — доступ к хранилищам. Может содержать подпапки для разных типов хранилищ или моков.
- **Service** (Infrastructure/background/external integrations, `internal/service/*`):
  - Фоновые процессы, интеграции с внешними системами.
  - Выделенные или переиспользуемые логики.
  - Может использовать другие сервисы `internal/service/*` и доменные сервисы `internal/domain/*/service`.
  - Не обращается в usecase слой.
- **Composition** (`internal/app/`):
  - Сборка зависимостей, запуск серверов, миграций, фоновых сервисов.

### Правило зависимостей
```
handler        → usecase
usecase        → domain service
usecase        → service
service        → service
service        → domain service
domain service → repo
```
- Обратные зависимости **запрещены**.
- К `repo` слою доступ только из `domain service`.

### Источники и авторизация
- Опциональные источники (`PROMETHEUS_URL`, `LOKI_URL`, `ALERTMANAGER_URL`, `RUTO_URL`) — nil-указатель при пустом URL;
  в usecase передаётся nil-интерфейс (не nil-указатель в интерфейсе), ответ содержит `errors` с
  `not configured`.
- Авторизация клиента: `*_TOKEN` (bearer), userinfo в URL (basic), `*_ORG_ID` (X-Scope-OrgID) —
  всё в `Auth` конструктора `New(baseUrl, Auth)`; заголовки ставит только `sendRequest`.
- Параметр `window` разбирается `internal/util/window` (дефолт 1h, максимум 7d, понимает `7d`);
  у логов свой потолок `logs.max_window` (24h).
- Манифест сервиса (`docs/service-manifest.md` — стандарт для команд): сервис на служебном порту
  отдаёт `/.well-known/pulse`. Индексер ищет его **только через k8s Service** workload'а
  (`indexer/service/manifest.go`): Service, чей селектор совпал с лейблами готового пода, с портом
  по имени `manifest.service_port` (`system`); несколько — первый по имени. Запрос —
  `svcproxy.GetService` на `<service>.<namespace>.svc:<порт>`: отвечает любой под за Service (решение
  2026-09-29; раньше pulse стучался в поды и перебирал их порты, включая основной — 404 на путь
  манифеста сервис считал ошибкой, ночью это давало ему error_rate до 17%). Порт
  `system` в Service у ~18 чартов helm-zeon уже есть (ServiceMonitor); нет порта — статус `absent`
  с причиной, pulse никуда не ходит. Искать заново — при смене digest (только когда выкатка
  закончилась: все готовые поды на новом digest, иначе ответит старый под — с прошлым коммитом),
  при смене Service/порта, принятый — раз в `refresh_after`, неудача — раз в `retry_after`; нет
  списка Service или готовых подов — прошлый результат. Встроенные golden signals не считают
  запросы pulse к `manifest.path*` у метрик с лейблом `path_name`. Результат — в колонках
  `workload.manifest_*` (статус ok/partial/invalid/absent/unreachable, причины, `manifest_service`
  и `manifest_port` — куда ходить за ручками, `Manifest.Callable()`, опробованное — «нет ответа» с
  видом ошибки (`util/neterr`), сам манифест как получен — разбирается каждый цикл). Манифест,
  ручку состояния и ручки самого pulse индексер, снапшот и call_service_endpoint берут через тот же
  Service, но `svcproxy` отправляет их на localhost (hairpin, см. `svcproxy`). Разбор и проверка по стандарту —
  `indexer/service/model/manifest.go` (`ParseManifest`: invalid — ошибка, partial — `Problems`);
  `200` без `pulse_manifest` — не манифест (`IsManifest`). Манифест важнее `service.yaml`
  (`metadata.source`), коммит сборки из манифеста — первым. `ENDPOINT_CALL_MODE=k8s-proxy` — через
  services/proxy («error trying to reach service» и «no endpoints available» прокси — «нет ответа»,
  а не HTTP-ответ). `200` на любой путь (SPA, большая страница, обрезанная по лимиту) — тоже не
  манифест (`LooksLikeManifest`).
  Снапшот (`snapshot/self.go`) спрашивает ручку состояния через Service каждого workload'а с
  манифестом (один запрос на Service) и показывает худший ответ (`self_reported`; поле `pod` в
  ответе больше не заполняется): зависимости — только объявленные в манифесте; не-ok → health
  degraded и подсказки «сервис сообщает: …»; отчёт старше 5 мин — `stale`. У зависимости манифеста —
  `service`: сервис каталога за target (индексер резолвит, как хосты графа, `dependencyServices`;
  в карточке и самоотчёте), подсказка — «подробности — у сервиса X»; по инструкциям MCP агент при
  причине у соседа заходит к нему (снапшот, ручка; один шаг по графу, не больше двух соседей).
  Метрики манифеста — добавка к golden signals (service.yaml — замена).
  Раздел `domain` манифеста (бизнес-смысл: ответственность и границы, объекты с форматом номера,
  статусами и `stuck_after`, типичные вопросы) — `Metadata.Domain`, отдаётся в `get_service_info`;
  `query_logs` без service по формату номера (`id_pattern`) подсказывает, чей это объект (`id_matches`).
  Ручка состояния может отдавать `entities` — счётчики объектов из domain по статусам и застрявшие
  (порог — `stuck_after` из domain); снапшот показывает только объявленные в domain и подсказывает
  «застряло N из M … в статусе …».
- Логи: селектор из `service.yaml` (`logs.selector`), иначе `logs.default_selector` из правил
  с плейсхолдерами `{namespace}`, `{pod_regex}`; запрос без привязки к сервису невозможен.
  `{pod_regex}` (логи и метрики снапшота) — `util/podname`: только поды workload'ов сервиса по
  правилам именования вида (Deployment `имя-<hash>-<5>`, StatefulSet `имя-N`, DaemonSet `имя-<5>`,
  CronJob `имя-<время>-<5>`; хэш и суффикс — в алфавите k8s без гласных, длинная основа обрезается
  до 58), семейство Job'ов — префиксом. Префикс «имя-» не годится: у `pulse` захватывал
  `pulse-agent-…`, `pulse-pg-0`. Под → workload в Go — тоже `podname` (`Owner`/`ObjectOwner`:
  по правилам, иначе самый длинный префикс; в снапшоте сервиса — только по правилам).
  Строка привязывается к workload'у сервиса по лейблу пода (`pod`, `kubernetes_pod_name`, …),
  у паттерна — `workloads`; `query_logs(workload=…)` сужает до одного workload'а.
  Поды Job'ов, которые создаёт оркестратор (managed-by сервиса или его образ), входят в логи
  сервиса группой по общему префиксу имён Job'ов (`lt-zeon-*`, `logs/sources.go`): префикс
  покрывает и удалённые поды, но не должен захватывать чужие поды namespace'а (`util/jobprefix`).
  Источник логов — Loki, а если его нет или он не ответил — Kubernetes API (`pods/log`,
  `logs/kubernetes.go`): живые поды сервиса, хвост контейнеров и прошлый запуск; `source` в ответе.
- Логи всего кластера (`logs/cluster.go`, селектор `logs.cluster_selector`, только Loki):
  `query_logs` без `service` — поиск `pattern` (номер заказа, id клиента; ≥3 символов) по всем
  логам (raw по умолчанию — «что по заказу 234115»; идентификатор — отдельно стоящим: `|=` и
  регэксп «рядом не буква и не цифра», у числа — и не точка; `_`/`-` — разделители). Без `window`/`end` — назад по суткам (`scan`): у Loki нет индекса по словам,
  любой поиск читает все логи окна, поэтому сутки за запросом (≈2 с), по одному, стоп — два пустых
  дня перед найденными следами, срок хранения (`logs.retention`) или бюджет (`logs.search_budget`,
  1m; не успел — отдаёт проверенное, `search_stop: budget`). `end` (дата — эти сутки, время —
  Asia/Almaty) работает и для логов сервиса. Строка → сервис по workload'у с самым длинным
  префиксом имени пода, в ответе `services` (где и сколько, по всей выборке max_lines), строки —
  последние, по порядку событий; `get_cluster_health.log_errors` — точный счётчик error-строк по подам
  (`count_over_time`, строгий `errorLineRe`: уровень полем или ERROR капсом) + самый частый
  паттерн из выборки, top `cluster.max_log_services`; дедлайн `get_cluster_health` 1m (за сутки
  счётчик ~15 с), окно ошибок — не больше потолка логов 24h. Паттерн без метасимволов уходит в Loki
  подстрокой (`|=`), с метасимволами — регэкспом (`|~`).
- Образ, который запускается только Job'ами оркестратора (код задач в своей репе, своего
  Deployment/CronJob нет), индексер заводит отдельным сервисом (`indexer/service/jobs.go`):
  workload `Job` — семейство Job'ов, имя — общий префикс их имён. Ошибки задач привязываются
  к этому сервису, а не к оркестратору; коммиты и деплои — из его репозитория.
- Поиск сервиса (`svc/service/resolve.go`): вся фраза сильнее отдельных слов, кириллица —
  латинскими вариантами (`fuzzy.Translit`, `matched_by: translit`), почти равные лидеры —
  `ambiguous`. Перевод и синонимы — дело модели (инструкции MCP), не pulse. Описание сервиса
  без service.yaml — описание и topics репозитория GitHub (`RepoInfo`, кэш 6 ч).
  В проде логи шлёт fluent-bit: лейблы `kubernetes_namespace_name`, `kubernetes_pod_name`.
- Метрики приложений (go-шаблон) в проде с префиксом `<ns>_<svc>_request_total` (у старых —
  `_request_count`) и `status=ok|error`: дефолтные golden signals ищут имя регэкспом `__name__`.
  Новый шаблон добавляет лейбл `code` (код ошибки ответа): `error_rate` — сбои (`code` пуст или
  `service_not_available`/`not_implemented`/`invalid_config`), `rejected_rate` — отказы по делу
  (у сервиса без `code` пуст). Подсказка снапшота: ошибки в метриках есть, error-логов нет —
  ошибки ответов пишутся не уровнем error, причины — query_logs без level.
  Сервисам, опубликованным в ruto, снапшот добавляет `public_*` по метрикам gateway (`{ruto_apps}`).

### Хранилища
- Postgres: только топология и метаданные (`service`, `workload`) и подключения OAuth MCP
  (`oauth_grant`, `oauth_token`). Значений метрик, логов и счётчиков в БД быть не должно — всё
  состояние запрашивается живьём.
- Домен сущности «сервис каталога» лежит в `internal/domain/svc` (таблица `service`).
- **Имена таблиц всегда в единственном числе**, без plural: `usr`, `app`, `secret`, `item`
  (не `usrs`, `apps`, `secrets`, `items`). То же значение указывается в `TableName` репозитория.

### Миграции
- Файлы в `migrations/` в формате `NNNNNN_<name>.up.sql` / `.down.sql` (golang-migrate).
- В `down`-миграциях во всех командах `DROP` обязательно указывать `CASCADE`
  (напр. `drop table if exists <table> cascade;`).
- В `down` объекты удаляются в порядке, обратном `up` (с учётом внешних ключей).

### API (MCP)
- Инструменты регистрируются в `internal/handler/mcp/handler.go` через `addTool` с типизированными
  In/Out DTO (`internal/handler/mcp/dto`); схема выводится из json/jsonschema-тегов.
- Все инструменты только читают (`ToolAnnotations{ReadOnlyHint: true}`), кроме одного —
  `report_security_finding`: передаёт подтверждённую атаку в ленту pulse-agent
  (`POST <PULSE_AGENT_URL>/v1/findings`, ключ `PULSE_AGENT_KEY`), дальше — Telegram чатам с подпиской
  на вид `security`. Виден только внешним клиентам (коннекторы Claude), агенту pulse-agent — нет;
  без `PULSE_AGENT_KEY` не регистрируется.
- Регистрация — через `addTool` (`handler/mcp/schema.go`), не `mcp.AddTool`: схема ответа допускает
  новые поля (без `additionalProperties: false`), иначе клиенты с запомненной схемой ломаются после
  деплоя. Поля ответа можно добавлять; удалять и переименовывать нельзя. Схема входа — строгая.
- Ошибка источника не роняет ответ: частичный результат + поле `errors: [{source, message}]`.
- Семантические ошибки (неизвестный сервис, неверный параметр) отдаются моделью как текст
  ошибки инструмента с подсказкой (см. `handler/mcp/errors.go`); неизвестное имя сервиса —
  всегда со списком похожих имён.
- **Пагинация: `page` начинается с `0`.**
- Ответ инструмента ≤ 100 KB; при усечении — `truncated: true` и `total_count`.

### Ошибки и валидация
- Семантические ошибки — через `internal/errs` (см. gRPC interceptor в `internal/app/grpc.go`).
- Валидация параметров — в usecase.
- Нельзя пробрасывать ошибки наружу без wrapping (оборачивать в `fmt.Errorf("...: %w")`).
- Для работы с ошибками всегда используй `errors.Is` и `errors.AsType`. Избегай прямого
  сравнения ошибок (`==`) и type assertion (`err.(*MyError)`), чтобы корректно обрабатывать
  обёрнутые ошибки.

### Правила изменения кода
- DTO инструментов не должны протекать в usecase и доменные сервисы.
- Секреты не покидают сервис: значения секретов никогда не попадают в ответ. Любое значение
  конфигурации перед выдачей проходит `redact.Value(key, value)` (deny-список имени → allowlist
  значения → маска), значения secret — только `redact.Secret()`.
- История алертов: Alertmanager её не хранит, берётся из Prometheus (`ALERTS{alertstate="firing"}`).
  Привязка алерта к сервису и показ лейблов — только через `snapshot/service/alerts.go`
  (`AlertOwner`/`AlertLabels`): лейблы экспортеров (`job=kube-state-metrics` и т.п.) — не объект
  алерта; Watchdog не показывается; повторы одного алерта сливаются в один со счётчиком.
- Смена конфигурации: reloader перекатывает поды после смены configmap/secret и пишет
  в шаблон пода аннотацию `reloader.stakater.com/last-reloaded-from` (объект + хэш). Таймлайн и
  get_changes сравнивают соседние ревизии ReplicaSet (`source: reloader`); отпечаток secret скрыт.
- kusec: приложение сервиса находится по `workload.config_refs` (имена configmap/secret шаблона пода)
  → `/app/resolve`. Правки — из `/audit` (`source: kusec`; значение секрета — `***`, обычный конфиг —
  через `redact.Value`), применение — из `/sync-run` (объекты только через Get). Sync, изменивший
  объект выкатки reloader'а за ≤15 мин до неё, склеивается с выкаткой (автор + ключи), остальные —
  `kusec_sync`. `/app/{id}/drift` → `unsynced_config` в get_changes. Аннотацию `kusec.io/sync-run-id`
  с Secret не читаем: это потребовало бы RBAC на secrets.
- Маршруты ruto индексер пишет в граф рёбрами `ruto-gateway → backend` (`source=ruto`, `key` —
  имя приложения ruto): по ним находятся приложения сервиса для get_public_api и `public_*` метрик.
- Имя сервиса выводится из пути образа: имя репозитория из первых двух сегментов (`{repo}`).
  ghcr.io кладёт образы внутрь репозитория, поэтому `ghcr.io/rendau/loom/server` и
  `…/loom/artifact` — один сервис `loom` с двумя workload'ами. Репозиторий (`repo_url`) для
  ghcr берётся из привязки пакета в GitHub (`PackageRepoUrl`: `dpm` → `dp-mechta`,
  `ruto-core` → `ruto`), иначе — по шаблону `image_mapping`; имя сервиса от этого не меняется.
  Образ без правила маппинга (postgres, redis) — сторонний, сервис называется по workload'у.
- Граф зависимостей (фаза 5) строится индексером из env подов: inline-значения и ссылки на configmap
  (в helm-zeon env рендерится inline). Переменные из secret дают только факт ссылки, значение не
  читается. Хост → сервис: k8s Service (селектор) → workload, иначе имя workload'а в namespace.
  kusec графу ничего не добавляет: значения секретов (DSN) он не отдаёт, а configmap индексер
  читает сам. RBAC индексера:
  get/list на deployments, statefulsets, daemonsets, cronjobs, pods, events, configmaps, services.
- В тестах всегда предпочитай `testify`: `require` для проверок, прерывающих тест,
  и `assert` для остальных утверждений.
- При реализации worker pool / параллельной обработки используй `errgroup`
  (golang.org/x/sync/errgroup), а не ручное управление горутинами через `sync.WaitGroup` + каналы.

---

## Композиционный корень (`internal/app/app.go`)

`app.go` — единственная точка композиции приложения: здесь собирается граф зависимостей
(`repo → service → usecase → handler`) и описывается жизненный цикл. Бизнес-логики тут нет —
только связывание компонентов и управление их запуском/остановкой.

### Тип `App`
- В поля выносится **только то, чем нужно управлять после `Init`**: то, что надо явно
  останавливать (серверы), ждать (фоновые сервисы/обработчики), закрывать (трассировщик,
  pgx pool), а также корневой `ctx` с его `ctxCancel` и `exitCode`.
- Локальные звенья графа (repo, service, usecase, handler), которые нужны только для сборки и
  сразу передаются дальше, **не** выносятся в поля — это локальные переменные внутри `Init`.

### Импорты Композиционного корня
- Группируются блоками с пустой строкой между группами: стандартная библиотека → внешние
  зависимости → внутренние пакеты проекта.
- Внутренние пакеты-конструкторы импортируются с суффиксом-алиасом `P`, и в алиасе прописывается весь путь в camel-case
  (например, `internal/service/mdm` -> `serviceMdmP`, `internal/handler/grpc` -> `handlerGrpcP`, `internal/service/2gis/service` -> `service2gisServiceP`).

### Методы-фазы жизненного цикла
Фиксированный набор методов, каждый делает ровно одно:
- `Init` — создание и связывание всех зависимостей.
- `PreStartHook` — действия перед стартом.
- `Start` — запуск серверов и фоновых сервисов.
- `Listen` — блокировка до сигнала ОС (`SIGINT`/`SIGTERM`).
- `Stop` — отмена контекста и graceful-остановка серверов.
- `WaitJobs` — ожидание завершения фоновых задач.
- `Exit` — закрытие ресурсов и выход с `exitCode`.

### Стиль `Init`
- Сборка идёт **сверху вниз в порядке зависимостей**: инфраструктура (логгер, трассировка,
  pgx pool, кэш, миграции) → доменные блоки → сервисы → серверы.
- Каждый логический блок предваряется коротким комментарием-меткой в нижнем регистре
  (`// ord`, `// checkout`, `// grpc server`).
- Внутри блока цепочка строится единообразно:
  `repo := ...New(...)` → `service := ...New(repo)` → `usecase := ...New(service)` →
  `handler := ...New(usecase)`.
- Блоки, которым не нужны внешние переменные, оборачиваются в анонимный блок `{ ... }` —
  для ограничения области видимости и визуального разделения.

### Обработка ошибок при инициализации
- Используется хелпер `errCheck(err, msg)`: на этапе сборки любая ошибка фатальна
  (лог + `os.Exit(1)`). Ошибки из `Init` наверх не пробрасываются.
- Один заранее объявленный `var err error` переиспользуется по ходу `Init`.

### Парность Start / WaitJobs / Stop
- Для каждого фонового компонента, запускаемого в `Start()`, есть симметричный вызов в
  `WaitJobs()` (`.Wait()`) и/или в `Stop()`. **Порядок перечисления компонентов одинаков во
  всех трёх методах** — это упрощает чтение и сверку.

### Конфигурация и опциональные компоненты
- Все параметры берутся из единого глобального конфига (`config.Conf.*`) прямо в месте
  использования.
- Опциональные компоненты включаются по условию на конфиг (`if config.Conf.X != "" { ... }`),
  с фолбэком на in-memory/no-op реализацию через общий интерфейс.

---

## Runtime и конфигурация

### Запуск
- Entry: `cmd/main.go` → `internal/app.App`.
- На старте выполняются:
  - загрузка env (autoload `.env`) и yaml-правил (`RULES_PATH`),
  - настройка логгера/метрик,
  - pgx pool, миграции (`internal/app/migration.go`),
  - клиенты источников (недоступный источник не мешает старту — виден в `ping`),
  - индексер (`INDEXER_ENABLED`, `INDEXER_INTERVAL`),
  - чистка OAuth (раз в час, при `MCP_OAUTH_ENABLED`),
  - MCP HTTP-сервер (`MCP_PORT`) и системный HTTP-сервер.

### Переменные окружения
- Описаны в `internal/config/config.go`; пример — `.env.example`.
- Kubernetes: пустой `KUBECONFIG` — in-cluster; для локальной разработки `KUBECONFIG` + `KUBE_CONTEXT`.

### Системный HTTP-сервер
- Отдельный сервер на `SYSTEM_HTTP_PORT` (дефолт `3003`).
- Обслуживает служебные ручки: `/healthcheck`, `/readiness` (Postgres доступен), `/metrics`.

### Метрики
- Prometheus метрики на `/metrics` (системный сервер) при `WITH_METRICS=true`.
  Используется `metrics.Registry`, а не дефолтный `promhttp.Handler()`.

### Сборка
- `make build` создаёт бинарник `cmd/build/svc` (версия — `-X internal/constant.Version`).
- Dockerfile копирует бинарник, `migrations/` и `conf.example.yml` (как `conf.yml`) в `/app`.

### Flow проверки изменений
```
gofmt  →  go vet ./...  →  go test ./...  →  golangci-lint run  →  запуск на тестовом стенде
```

---

## Тестовый стенд

- Postgres только в docker:
  ```
  docker run --rm -d --name pulse-pg -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres \
    -e POSTGRES_DB=pulse -p 5440:5432 postgres:17
  ```
  DSN: `postgres://postgres:postgres@localhost:5440/pulse?sslmode=disable`.
- Порт 3003 на машине может быть занят другим проектом — для pulse: `SYSTEM_HTTP_PORT=3013`,
  `MCP_PORT=9091`, `MCP_AUTH_TOKEN=devtoken`, `RULES_PATH=./conf.example.yml`.
- Миграции берутся из `./migrations` текущего каталога: бинарник запускать из корня репозитория
  (или рядом с симлинком на `migrations/` pulse) — иначе подхватятся чужие миграции.
- OAuth для MCP: ещё `MCP_EXTERNAL_TOKENS=extkey MCP_OAUTH_ENABLED=true
  MCP_PUBLIC_URL=http://localhost:9091 MCP_OAUTH_SECRET=<32+ символов>`. Клиента регистрировать с
  адресом возврата `http://localhost:18099/callback` (`POST localhost:9091/register`, loopback
  разрешён по умолчанию; там никто не слушает — код берётся из адреса после «Разрешить»), страница
  согласия — `http://localhost:9091/authorize?…`, ключ — `extkey`; дальше `/token`
  (`code_verifier`), `tools/call` с `Bearer pso_…`, refresh, `/revoke`.
- Кластер для прогонов индексера — локальный docker-desktop (`KUBECONFIG=$HOME/.kube/config
  KUBE_CONTEXT=docker-desktop CLUSTER_NAME=local`). Прод (`yc-zeon`) — только read-only и только
  по явной просьбе.
- Вызов инструмента через curl (ответ — SSE, строка `data: {...}`):
  ```
  curl -s -X POST localhost:9091/ -H "Authorization: Bearer devtoken" \
    -H "Content-Type: application/json" -H "Accept: application/json, text/event-stream" \
    -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}'
  ```
- Живой прогон запросов логов кластера против Loki в docker (`docker run --rm -d --name pulse-loki
  -p 3110:3100 grafana/loki:3.4.2`, строки — через `/loki/api/v1/push`):
  `LOKI_LIVE_URL=http://localhost:3110 go test ./internal/usecase/logs/ -run TestLive -v`.
- Манифест на локальном кластере: демо-сервисы в namespace `pulse-test` (nginx отдаёт
  `internal/service/indexer/service/model/testdata/manifest.json` на порту `system` 3003 и 404 на
  `http` 8080) и их k8s Service: `ocenter-demo` — порты `http` 80→8080 и `system` 3003,
  `nomanifest-demo` — только `http` (итог — `absent`, запросов к нему нет); pulse с
  `ENDPOINT_CALL_MODE=k8s-proxy`; итог — `get_service_info orders-center`
  (`metadata_source: manifest`, `workloads[].manifest.service: ocenter-demo`). Убрать: `kubectl --context docker-desktop delete ns pulse-test`.
- pulse внутри docker-desktop (вызов своего Service через localhost): namespace `pulse-self`,
  ServiceAccount + ClusterRole как в чарте, Service `pulse` (http 80, system 3003), `PG_DSN` —
  `host.docker.internal:5440`. Образ — через временный registry (`docker run --rm -d --name
  pulse-registry -p 5001:5000 registry:2`, `localhost:5001/pulse-local:<tag>`, `imagePullPolicy:
  Always`): у локально собранного образа imageID без digest — индексер считает выкатку
  незавершённой и манифест не ищет. Итог — лог `svcproxy: own Services are called via localhost`,
  в поде (`netstat -tn`) соединения `127.0.0.1 → 127.0.0.1:3003`, а не на VIP. Hairpin в
  docker-desktop работает — сбой прода там не воспроизводится. Убрать: ns `pulse-self`, свои
  ClusterRole/ClusterRoleBinding, `docker stop pulse-registry`.
- Живой тест registry-клиента: `REGISTRY_LIVE_IMAGE=ghcr.io/actions/actions-runner:latest go test ./internal/service/registry/... -run TestLive -v`.
