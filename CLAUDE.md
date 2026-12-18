# clevercloud-mcp

## Purpose

- Remote, multi-tenant MCP server giving Claude, ChatGPT or any MCP client access to a user's Clever Cloud account: organisations, applications, add-ons, deployments, env names, logs, metrics, credits, invoices, consumption, Cellar (S3) buckets and files; 52 tools, read and batch write (redeploy, restart, stop, start, cancel, scale, domains, env variables, rollback to a commit, create and delete applications and add-ons, delete files, presigned links for Cellar files, one query at a time on PostgreSQL, MySQL and Redis add-ons).
- Unofficial, not affiliated with Clever Cloud. Never use Clever Cloud logos.
- OAuth 2.1 authorization server toward MCP clients (`internal/mcpauth`, ory/fosite); OAuth 1.0a consumer toward Clever Cloud (`internal/cleverauth`).
- Per connection, the user picks organisations, applications and add-ons, read-only or read-write, metrics on or off, billing on or off, deletions on or off, Cellar switches, and per database engine none, read or read and write (selection page). Server enforces it on every call.
- One Go binary, one SQLite file, exactly one instance. Clever Cloud data (env values, logs, metrics) never touches disk.
- Module `github.com/samber/clevercloud-mcp`, binary `clevercloud-mcp`, `go 1.26` in `go.mod`, `CGO_ENABLED=0`.

## Package map

- `cmd/clevercloud-mcp`: subcommands `serve`, `genkey`, `rekey`, `disconnect <clever-user-id>`, `version`, listed once in `allCommands`. Wiring in `serve.go` (`authConfig`, `newApp`, `cleverClients` in `clients.go`).
  - Routes: callback `/oauth/clever/callback` (`cleverCallbackPath`), selection form `POST /oauth/clever/select` (`selectPath`), scope `clever`, refresh tokens 180 days.
  - `TestConformanceWiring` runs the shared `mcpauth` suite against the real wiring with the suite's own fake upstream (no form for the selection page).
  - `TestEndToEnd_*` (`e2e_test.go`) cover sign-in, selection, tool call, per-client selections, binding cookie, no credential in logs or metrics.
  - `version.go` `main.version`, stamped by `make build` (`git describe`); empty falls back to build info (module version, 12-char VCS revision with `-dirty`, then `dev`). `userAgent()` sends `clevercloud-mcp/<version>` to Clever Cloud.
  - `--max-in-flight-requests` (default 1000): `inFlight.capped` refuses the request beyond it on the main listener with a 503 and `Retry-After`; streams count; the metrics listener is not capped.
  - Shutdown (`shutdown.go`) ends within `shutdownTimeout` (1 min). At the signal: jobs stop taking work, `subscriptions/listen` streams end (`Draining`), requests in flight keep running.
  - Drain deadline = 1 min minus `shutdownReserve` (7 s: longest revoke bound + `shutdownReserveMargin` 2 s): request base context canceled, connections closed, handlers awaited (`inFlight`). Jobs end, store closes last. Canceled requests make `serve` exit non-zero.
  - Every revoke a stop may run (`cleverauth.RevokeTimeout`, `jobs.RevokeTimeout`, `revokeHookTimeout`, 5 s) fits the reserve with the margin; `TestRevokeTimeoutsFitShutdownReserve` pins it.
  - `OnGrantEnded` (`serve.go`): when a connection's last live token is gone (revoke, refresh reuse, expiry sweep) mcpauth calls `revokeConnection` -> `tools.Server.ForgetUser` (scrub cache only), `accounts.RevokeClient` (detached, 5 s) and, when it reports the user deleted, `tools.Server.UserDeleted` (drops the retired values that user's changes kept).
  - Clever Cloud transport: `cleverTransport` sets `ResponseHeaderTimeout` (15 s).
  - `signalContext` restores default signal handling at the first signal: a second one exits at once.
  - `TestMain` (`sqlite_test.go`) turns off SQLite sync on test connections: a CI fsync can break the suite's 10 s request bound.
- `internal/accounts`: ends a user's connection. `Disconnect` (CLI): delete rows, then revoke the Clever Cloud token. `RevokeClient` (one client; last one deletes the user), called by the revoke hook. `Disconnect` deletes under the token it read (`DeleteUserIfToken`), retries once.
- `internal/brand`: site `tokens.css`, `favicon.svg`, Schibsted Grotesk font (OFL), embedded for authorization pages; `ProductName` "Clever Cloud MCP". Tests keep copies byte-identical to `site/`.
- `internal/cellar`: Cellar (S3) client. Hand-written AWS Signature V4 (`sigv4.go`, checked against AWS' published vectors; region `default`, path-style), no AWS SDK. `Credentials` (`CELLAR_ADDON_HOST`, `CELLAR_ADDON_KEY_ID`, `CELLAR_ADDON_KEY_SECRET` read from the add-on env at every tool call, never cached) prints `[redacted]` in every format; the host must end in `.clever-cloud.com` or `.clever.cloud` (no scheme, port, path, IP). The server sends only `ListBuckets`, `ListObjectsV2`, `HeadObject`, `DeleteObject` (no redirect, 20 s, 4 MiB, retries 429 any method and 5xx on GET/HEAD only); `Presign` signs `GET`/`PUT` links locally, so no object is ever transferred or even looked up. `Observer` feeds `cellar_requests_total` and `cellar_presigned_links_total`. `validate.go` holds bucket, key, prefix and content-type rules.
- `internal/clever`: Clever Cloud API client and the wall.
  - `Operations` (`operations.go`) = allowlist. Each `Op`: name, method, path, `Class`, `OrgParam`, `ResourceParam`/`ResourceKind`, flags `PreGrant`, `NotInSpec`, `Stream`, `ResourceArg`, `OrgLevelArg` (stats token only: kind `org`, no resource, checked as an organisation-level reference), `Catalog`, `ExtraParams` (deployment id, domain, env name).
  - `endpoints.txt` derived from `Operations` (`TestEndpointsFileMatchesOperations`). `NotInSpec` ops (`stats_token`) stay out of it.
  - `Observer` (`observer.go`, `Config.Observer`, nil drops): counts wall refusals by class, add-on lookups, stats token requests, PromQL query calls (mode, result), metric name listings (scope, result). An interface because `internal/obs` imports this package.
  - `Client.do` builds, signs (`oauth1.go`, HMAC-SHA1), walls, retries, sends every API request. Method+path outside the table: `KindNotAllowed`, no network call.
  - Only other egress: `sendMetrics` (PromQL proxy, basic auth with the stats token, no OAuth signature). Caller checks the grant first.
  - `wall.go`: checks every non-`PreGrant` call against its `grants.Grant` before building it. Org from route, resource from path or `ResourceArg`. No grant: `ErrNoGrant`.
  - Add-on ids: wall resolves a provider real id to the public `addon_...` id via `get_addon`, cache 2 min per grant-bound client, which lives one tool call (`Client.For` per call): in practice one lookup per add-on call. Under a resource selection an unselected public `addon_...` id is refused before any lookup. Lookup failure refuses (`ErrAddonLookup`, fail closed).
  - `UserClient` (`userclient.go`, `userclient_manage.go`): grant-bound client from `Client.For(cred, grant)`. List results filtered by the grant.
  - Writes (all on one application, class `write`): redeploy (`RedeployCommit` takes an optional commit hash), stop, cancel deployment, update scaling, domains, env variables. `write` drains the answer unread (Clever Cloud answers with the whole application, env included). `PutEnvVar` values never reach an error or a log (`envValueBody` redacts). Catalog reads (`Catalog` ops: add-on providers, flavors, zones) need a usable grant, no organisation.
  - `LinkedAddonEnvForScrub`: reads every linked add-on's env, granted or not, for log scrubbing only. Never returned to a tool.
  - Retries: 429 with `Retry-After` <= 10 s for GET and DELETE; 5xx for GET only, backoff + jitter. No write (POST, PUT, DELETE) retried on 5xx; POST and PUT never retried on 429. Redirects never followed. 30 s per attempt, 8 MiB body cap.
  - 401 on a grant-bound call: `ErrUpstreamAuth` (tools answer "reconnect"). User kept.
  - `api/` generated (never edit). `make generate`: `gen/filterspec` filters the spec, rewrites OpenAPI 3.1 and 3.2 to 3.0.3, runs `oapi-codegen`. Generated client sends through `apiDoer`, which refuses `PreGrant`, `NotInSpec`, `Stream` ops and, unless the grant selects every organisation, the account list (`Catalog` ops need no such selection).
  - `ReadSSE` (`sse.go`) reads log streams with hard caps (`maxLogEvents` 1000, `maxLogBytes` 1 MiB, `maxLogEventBytes` 64 KiB: a longer event is skipped whole and counted, never cut, so no part of a secret survives a cut); `StreamSSE` ends a stream at `streamTimeout` (20 s) with the events read and `more`. Log lines come back uncut (the tools scrub, then cut). One read holds about 3 MiB at the peak (raw text plus the copies parsing makes). `LogQuery.DeploymentID` sends the `deploymentId` query on application routes only (add-on route has none).
  - Stats tokens: grant checked before the cache, keyed by user id, kept `statsTokenCacheTTL` (4 min) at most.
  - `metrics.go`: stats token mint (one resource, or the whole organisation through `orgStatsToken`), series parsing. Every upstream shape there is a GUESS (see GUESS list). No metric name is written down in the code.
  - `metrics_discovery.go` (`ListMetrics`): metric names from `/api/v1/label/__name__/values` (`match[]` pins `owner_id` and `app_id` of one resource, or `owner_id` alone), then type and help from `/api/v1/metadata` (best effort: a failure lists bare names, `HelpMissing`). Names must match a PromQL identifier, sorted, at most `MaxMetricNames` (200, `Truncated`); types come from a fixed list, help is cut to 200 runes. The organisation form needs every resource selected: a selection of listed ones refuses it (`ErrResourceNotGranted`) before any request. The selector narrows the answer; the grant and the token are the guard.
  - `promql.go` (`ScopeQuery`): parses a free-form query with `VictoriaMetrics/metricsql`, adds `owner_id` and `app_id` equality matchers to every group of every selector, refuses another value, a regexp or a negation on those two labels, then parses the result again and checks it (`verifyScoped`, tested alone in `promql_internal_test.go`: the two layers must not hide each other). `promql_query.go` (`QueryPromQL`): instant (`/api/v1/query`) or range (`/api/v1/query_range`, `Range` + `Step`, at most 7 days, fewer than `MaxRangePoints` samples); cheap checks and `ScopeQuery` run before the add-on lookup. `filterScopedSeries` keeps a series with no id label (aggregations drop them), drops one whose id differs. `hasWithKeyword` refuses `WITH` before parsing (template expansion is exponential and the parser has no limit: a 667-character query ran forever); non-UTF-8 text is refused too. `promql_parser_test.go` holds the edge cases, the time-bounded pathological inputs and `FuzzScopeQuery`. No WarpScript accepted from a caller.
  - `clevertest/`: fake Clever Cloud (OAuth1 with signature check, summary, lists, env, logs SSE, redeploy and the application management routes, product catalogs, stats token, PromQL). Seed `App.Stopped`; options `WithBody(path, body)` (raw 200 answer), `WithMethodStatus(method, path, code)` (fail one write route, reads of the path still work), `WithEchoedBody(method, path, code)` (error whose message is the request body). Tests using it live in `package clever_test`.
- `internal/cleverauth`: Clever Cloud sign-in behind `mcpauth` (`mcpauth.Upstream`) plus the selection page.
  - `Start`: request token, secret sealed with the keyring before parking, `state=<pending id>` appended to `oauth_callback` (OAuth 1.0a has no `state`).
  - `Finish`: verifier exchange, `/v2/self`, account read, user + sealed token swapped in one transaction (`SwapCleverToken`), the replaced token revoked. Page and step are built before the swap. Failure after the exchange revokes the new token (detached context, `RevokeTimeout`).
  - Cellar block of the selection page: three checkboxes `s3_list`, `s3_get`, `s3_write` (write only with read-write access; `select.js` disables both it and delete when Read-only is chosen), saved as `S3ListEnabled`, `S3GetEnabled`, `S3WriteEnabled` (migration 005, default off).
  - Selection page (`templates/select.html`; its one inline script is `select.js`, rendered with `RenderPageWithScript` and allowed by hash in the page CSP: ticking a box selects "Only these" and disables "All"; resources of an unticked organisation are disabled and unticked): organisations all/only, apps and add-ons all/only, read-only/read-write, metrics checkbox (checked by default). Defaults: all, all, read-only.
  - Personal space = org whose id equals the user id, listed first. Caps: 30 orgs, 60 resources per org, else only "All".
  - `HandleSelection` re-reads ids from Clever Cloud (never trusts the form); "Only these" with nothing ticked, or a ticked resource of an unselected organisation, re-renders with an error (`errEmptySelection`, `errForeignResource`). Saves the grant, then `Server.Resume` issues the code.
  - Sealed `session` field: bound to the `mcpauth_csrf` cookie digest, 10 min deadline, 5 re-renders max. Route must sit under `/oauth/` (cookie path; `web.New` panics otherwise).
  - A 403 from `/v2/self` or the first account read (token lacks a right) shows `pageMissingRights` with a button to `Pending.AuthorizeURL()` (replays the client's authorize request, so the user reaches Clever Cloud's page again). Other failures keep `pageCleverFailed`, no button.
  - `RequiredRights`: the 7 OAuth1 rights the consumer must hold (4 plus the read-only `access_organisations_credit_count`, `access_organisations_bills`, `access_organisations_consumption_statistics`). Documentation only; nothing checks them at start.
  - Wiring: `ValidateCallbackURL` before `New` (`New` panics), then `UsePages(srv)`, `UseResumer(srv)`.
- `internal/config`: flags plus unprefixed env (flag name uppercased, dashes to underscores), per-command required values, `Usage` text.
- `internal/crypto`: rotatable AES-256-GCM keyring (`keyid:base64`), `HMACSecrets` for derived keys.
- `internal/grants`: `Grant` (access, org mode, resource mode, metrics switch, Cellar S3 switches, six database switches `PostgresRead/Write`, `MySQLRead/Write`, `RedisRead/Write` (write implies read, `SetDatabase`), listed ids), `Class`, `Kind`, `Ref`. `Allows(class, ref)` returns typed errors (`ErrReadOnly`, `ErrMetricsDisabled`, `ErrOrgNotGranted`, `ErrResourceNotGranted`, `ErrInvalidRequest`).
  - Zero grant allows nothing. Listed ids matched without their org: wall takes org from the route, Clever Cloud 404s a mismatch.
  - Org-level ref under a resource selection allows `ClassRead` only.
- `internal/dbquery`: runs one statement or command on a customer's add-on: `Run(ctx, Request)` opens a connection, runs ONE statement (pgx v5, go-sql-driver/mysql, go-redis), shapes one generic `Result` (`columns`, `rows` as arrays, `row_count`, `rows_affected`, `truncated`, `next_cursor`), closes. Nothing pooled or cached. `Validate(Request)` runs the guards alone (mode, `sqlguard.go` keyword guard for MySQL, `redisguard.go`: `redisReadCommands` allowlist in read mode, `redisNeverCommands` in both). `Limits`: 15 s, 5 s connect, 1000 rows, 512 KiB, cells cut at 4 KiB, `RequireTLS` (verify-full). `classify` (`errors.go`) maps driver errors to a `Kind` and never carries credentials, hosts or row values. Integration tests are env-gated (`DBQUERY_TEST_PG_ADDR`, `DBQUERY_TEST_MYSQL_ADDR`; Redis uses miniredis).
- `internal/jobs`: per-minute flush of batched `last_seen_at` and census (`store.Census`: users, MCP clients by source, connections, active 1 h and 24 h; aggregate counts only); hourly `mcpauth` expired-row cleanup; daily purge. `WithObserver` reports runs and purged rows.
  - Purge: users inactive 180 days (rows deleted first, then token revoked, guarded against reconnects); `mcpauth` clients unused 180 days or never used after 24 h; then `DeleteOrphanGrants`.
- `internal/limits`: per-user read/write token buckets (burst = per-minute count), global bucket, per-user write lock. In memory.
- `internal/mask`: `EnvValue`, `AddonValue`, `Scrubber`. Guarantees and limits in `doc.go`.
- `internal/mcpauth`: OAuth authorization server: metadata, CIMD, DCR, consent, upstream callback, token, revoke, bearer verifier. `Pending.ClientID()` and `mcpauth.ClientID(ctx)` give the client for grants. `internal/mcpauth` is one package kept identical in the 5 MCP repos (clevercloud-mcp, google-contacts-mcp, trakt-mcp, whatsapp-mcp, car-mcp `tesla/`), except `assets/pages.css` (the styles of each app's own pages): change all five copies or none, and keep go-sdk on one version. Shared surface: `Config.OnGrantEnded` (`GrantEndedFunc`: told once a user holds no live token of a client, after revoke, refresh reuse or expiry sweep; nil does nothing), `HoldsLiveTokenTx`, `Pending.ClientID()`, `mcpauth.ClientID(ctx)`, `Pending.AuthorizeURL()`, `RenderPageWithScript` (one fixed inline script allowed by its SHA-256 hash plus `connect-src 'self'`; never build the script from request data). Reference: `internal/mcpauth/README.md`.
- `internal/obs`: Prometheus metrics (namespace `clevercloud_mcp`), `Transport` records every upstream call. `features.go`: feature metrics (wall, caches, batches, logs, sign-in, selection, grants, census, jobs). `stats.go`: `RegisterConfig`, one `config_<setting>` gauge per numeric or on/off setting, wired by `configSettings` in `cmd/clevercloud-mcp/configmetrics.go` (`TestConfigSettingsDocumented` pins the table rows; `TestMetricsDocTableMatchesRegistered` skips them). `*Metrics` implements `clever.Observer`, `cleverauth.Observer`, `jobs.Observer`. `TestMetricsDocTableMatchesRegistered` pins the table in `docs/self-hosting.md`.
- `internal/store`: SQLite store, embedded migrations (`migrations/*.sql`). Tables `users` (id, `clever_id`), `clever_tokens` (sealed token + secret, AAD = user id), `grants`, `grant_items`.
  - `AuthStore` opens the `mcpauth` store on the same database. `mcpauth` migrations (recorded as `mcpauth/NNN_*.sql`) run before the app's.
  - `Open` refuses a database recording a migration this binary does not embed (`ErrUnknownMigration`). Never delete such a file.
  - `GrantFor`, `SaveGrant` (replaces the (user, client) grant), `DeleteOrphanGrants`. No `ON DELETE CASCADE`: items deleted explicitly first.
- `internal/tools`: MCP server and the 49 tools. `preflight.go` (`checkGrant`): before any charge or request, `runBatch`, `redeploy_applications`, `compare_environments` and `health_report` with explicit ids check every named application against the call's grant and refuse the whole call, naming the items; a call body run without call state skips it. The wall stays the source of truth. Spec table in `registry.go`, groups in `catalog.go`, one file per area.
  - Files, reads: `applications.go`, `addons.go`, `deployments.go` (`get_deployment` too), `env.go`, `logs.go`, `metrics.go` (`query_metrics`: a PromQL `query` with optional `step` and `range`; `msgBadQuery`, `msgBadMetricsInput`), `organisations.go`; `status.go` (`get_application_status`), `domains.go` (`list_domains`), `instances.go` (`list_instances`), `catalogs.go` (add-on providers, zones), `settings.go` (`list_scalers`, `list_ssh_access`), `exposure.go` (`get_app_exposure`, class secret), `metrics_list.go` (`list_metrics`, class metrics: names of one resource or of the organisation, type and help, ranges, steps and examples built on the first listed name; `msgListNeedsResource` under a resource selection).
  - Files, composite reads: `deployments_diff.go`, `deployments_logs.go`, `logs_search.go` (one application, reads through `getLogs`), `logs_bounds.go` (line budget of an answer, `logGate`: at most 8 log calls in flight in the process, a call that finds no slot in 3 s is refused with a retry and sends nothing), `env_compare.go` (names only, class secret), `health.go` (up to 10 applications).
  - Files, writes: `batch.go` (`runBatch`: validate all items first, dedupe, `chargeAll` before the first request, write lock, `remaining`, `errorHints`), `lifecycle.go` (restart, stop, start, cancel), `scale.go`, `domains_write.go`, `env_write.go` (`set_env_vars`, `delete_env_vars`), `env_retire.go` (`retiredStore`, `envPreRead`: old values of replaced or removed secrets), `rollback.go`.
  - `fanout.go`: `runFanOut` runs items one after the other under `fanOutBudget` (50 s) with a per-kind reserve; unstarted items go to `remaining`. Clock injected through `Deps.now`.
  - Registry gate: `classVisible` hides write tools from read-only grants and `query_metrics` when metrics are off. Hidden and unknown tools get the same `msgNotAvailable`.
  - No grant: `tools/list` and `tools/call` answer `msgReconnect`.
  - `get_logs` builds a `Scrubber` from the resource's masked env (and linked add-ons) before reading; failure or overflow returns no line (404/403 keep their own message). Text filter applied locally on the shown (scrubbed, cleaned) text, never sent upstream. The scrub cache holds the built `Scrubber` 29 s; `Server.Run` sweeps it every second, so values stay at most the documented 30 s, except the retired values of env writes (24 h, swept the same way, cleared by `UserDeleted` and when `Run` stops; `ForgetUser` leaves them: they cannot be rebuilt).
  - Gate: user's rate token before the grant read (`tools/call`, `tools/list`); recovers panics; `boundWrites` sets a write deadline (`mcpWriteTimeout`) except on `subscriptions/listen`. Ids must match `idPattern` (`applications.go`).
  - `instructions.go`: server instructions (routing, ids, secrets, changes, access). `TestInstructionsMentionKeyRules` caps size at 4200 characters (`maxInstructionsLen`) and pins every tool name.
  - Write budget: `maxBatchTokens` 10 per call (a third of the default 30 writes per minute); each write tool divides it by its requests per item (restart, stop, cancel, domains, rollback 10; start 5; env writes 5, since each call also reads the environment of every distinct application; scale 4, two requests per item, with `maxScaleInstances` 40).
  - `Spec.SensitiveInput` (only `set_env_vars`, marked destructive: overwriting loses the old value): arguments never logged (`args_redacted=true` at debug), never in metric labels or error text. `settleCall` replaces go-sdk's schema refusal, which can quote arguments, with `msgInvalidSensitiveInput`.
  - `endListenWhenDraining` ends `subscriptions/listen` at shutdown; `callContext` cancels a tool call when its HTTP request ends (go-sdk does not).
- `internal/tools` databases (`database.go`): `query_postgresql`, `query_mysql`, `query_redis` (`Access: Destroy`, `SensitiveInput` and `SensitiveOutput`, destructive and open-world hints). Input has `mode` (`read` default, `write`). Order in `queryDatabase`: validate arguments and `dbquery.Validate`, then `c.DatabaseAddon` (the wall checks the engine class, the selection and the provider), `chargeExtra(3)`, `dbConn` (`DatabaseSecrets`, `Target`; PostgreSQL and MySQL read mode takes the Clever read-only user, fetched or created, FAIL CLOSED: never owner credentials in read mode), `runDatabase` (`dbGate` slot gate, `--db-max-connections`, 3 s wait). Read classes are valid only with `Access == Destroy` (`valid()` in `registry.go`). Wall classes `ClassPostgresRead/Write`, `ClassMySQLRead/Write`, `ClassRedisRead/Write`; refusals `database_disabled`, `database_write_disabled`. Metrics `db_queries_total`, `db_query_duration_seconds`, `db_refused_total`, `db_connections_in_flight` (`internal/obs/databases.go`). The read-only user routes are 4 `NotInSpec` operations (`postgresql_readonly_users`, `postgresql_create_readonly_user`, and the two MySQL ones; `Op.OrgArg`, `ResourceKind` enforced); fake in `clevertest/readonly.go`. Flags `--db-query-timeout-seconds`, `--db-max-rows`, `--db-max-result-bytes`, `--db-max-connections`, `--db-require-tls` (`cmd/clevercloud-mcp/databases.go`). Migration `006_grant_databases.sql` (after Cellar's 005; a database recording an unknown migration is refused). Selection page block "Databases" (`fieldDBPrefix`, `db_<engine>` radios; write lowered to read on a read-only selection; `switchesOn` feeds `Observer.GrantSaved`).
- `internal/tools` billing, create and delete (files `billing.go`, `consumption.go`, `cost.go`, `create.go`, `delete.go`): `get_credits`, `list_invoices`, `get_consumption` (class billing; consumption also needs metrics), `list_runtimes`, `create_applications`, `create_addons` (class create), `delete_applications`, `delete_addons` (class delete, `Destroy`).
  - Cost guard (`cost.go`, `guardCost`): estimate = max flavor price x 730 h x max instances, or the add-on plan's monthly price. Above `confirmCostThresholdEUR` (100) the item is refused unless `accept_monthly_cost_eur` is at least the estimate; an unknown price refuses. Descriptions tell the assistant to ask the user first.
  - `joinSelection` (`create.go`): under "Only these" a created resource is added to that connection's grant through `Deps.GrantItems` (`store.AddGrantItem`), warning on failure.
  - Cellar tools (`cellar.go`, `cellar_objects.go`): `cellar_list_buckets`, `cellar_list_objects` (class `s3_list`), `cellar_head_objects`, `cellar_get_object_urls` (class `s3_get`), `cellar_put_object_urls`, `cellar_delete_objects` (class `s3_write`, needs read-write). The wall class goes through `UserClient.CellarCredentials` (`userclient_cellar.go`): wall check with the S3 class, then the add-on env read with the resolved public id, then `cellar.NewCredentials`. `cellar_get_object_urls` and `cellar_put_object_urls` are `SensitiveOutput` (links never logged, even at debug); `cellar_put_object_urls` and `cellar_delete_objects` are destructive. Link lifetime `expires_in_seconds` 60 to 86400, default 900. No bucket-level selection: the add-on selection decides which Cellar add-ons are reachable. Org-level refs under a resource selection refuse S3 classes.
  - Switches `BillingEnabled` and `DeleteEnabled` (migration 004) are hidden tools via `classVisible` and refused by the wall. Delete needs read-write; Create and Billing are allowed at organisation level under a resource selection.
- `internal/web`: HTTP mux: MCP on every method (bearer challenge answers any), OAuth via the auth server, extra `Route`s only under `/oauth/`, `GET /` redirect to `--site-url`, `GET /.well-known/openai-apps-challenge` (only with `--openai-apps-challenge`), metrics basic auth. Renders no page.
- `plugin/assets/icon.png`: shared icon, byte copy of `site/public/web-app-manifest-512x512.png`.
- `plugin/openai/`: ChatGPT/Codex package (`.agent-plugin/plugin.json` with 5 positive and 3 negative review test cases, `.mcp.json`). `make plugin-openai` stages it with the icon, zips `dist/clevercloud-openai-plugin.zip`.
  - Tests (`internal/tools/plugin_test.go`): `TestOpenAIPluginPackage`, `TestOpenAIPluginIconMatchesSiteIcon`, `TestOpenAIPluginHasNoReviewerSecrets`, `TestOpenAIPluginReviewTestCases`.
- `plugin/claude/`: Claude directory bundle (`.claude-plugin/plugin.json`, `.mcp.json`, `README.md` of 40+ words), MCP server only. `make plugin-claude` zips it; `TestClaudePluginPackage` pins its rules. Submission: `docs/directory-submission.md`.
- `site/`: Astro website (landing page, privacy policy, terms) for the hosted instance; own gates and rules in `site/CLAUDE.md`.

## Gates

Run all before every commit. `Makefile` has no `gofmt` or `vet` target; run those directly.

```sh
gofmt -l .                                              # must print nothing
go vet ./...
make lint                                               # golangci-lint run
make test                                               # go test -race -v ./...
go generate ./internal/clever/api && git diff --exit-code internal/clever   # generated client not stale
```

- Edit `internal/clever/operations.go` first, then `endpoints.txt` to match, then `make generate`. Commit `openapi.filtered.json` and `api/api.gen.go` together.
- `make generate` reuses the spec cached in `$TMPDIR` (`clever-openapi.json`); `make spec-fetch` refreshes it from `https://api.clever-cloud.com/openapi.json`.
- Run `make plugin-openai` and `make plugin-claude` whenever anything in `plugin/` changes, or a tool name, title or description changes.
  - Bump `version` in `plugin/openai/.agent-plugin/plugin.json` and `plugin/claude/.claude-plugin/plugin.json` first: directories reject a changed package with an old version.
- Change the tool count in one test only (`TestRegistryHas52Tools`, renamed with the count); keep README, plugin and site lists in sync.
- Docs changes: `npx prettier --write <file>`; keep `go test ./internal/obs/...` green (metrics table parser).

Other `make` targets: `build` (compiles every package, writes `dist/clevercloud-mcp` stamped with `git describe`; `VERSION=` overrides), `coverage` (`cover.out`, `cover.html`), `watch-test`, `tools` (golangci-lint v2 among them), `lint-fix`, `audit`, `outdated`, `weight`.

## CI and automation

- `.github/workflows/test.yml`: push to `main` and PRs; matrix Go `go.mod` + `stable`; checks the generated Clever Cloud client offline (`go generate` + `git diff`), then `make build`, `make test`, `make coverage`, Codecov upload.
- `.github/workflows/site.yml`: push to `main` and PRs touching `site/**`, the workflow or `internal/tools/*.go`; runs the site gates in `site/` (`npm ci`, `check`, `build`, `test`, `verify`), telemetry off.
- `.github/workflows/spec-drift.yml`: weekly cron + manual; reruns `make generate` against Clever Cloud's live OpenAPI file, fails on diff. Never on PRs.
- `.github/workflows/lint.yml`: push to `main`, PRs, weekly cron, manual; `golangci-lint-action` with `.golangci.yml` on Go `stable`, 120 s timeout (`make lint`: 60 s). Linter version not pinned.
- `.github/workflows/security.yml`: push to `main`, PRs, weekly cron, manual; Bearer, CodeQL, two Trivy jobs. `govulncheck` job commented out.
- `.github/workflows/release.yml`: manual dispatch with a `semver` input (owner only); runs `make test`, tags, creates a GitHub release. No binary, no Docker image.
- `.github/workflows/dependabot-automerge.yaml`: auto-merge (squash) of Dependabot `github_actions` PRs only.
- `.github/dependabot.yml`: monthly updates of GitHub Actions, Go modules and npm (`site/`). npm patch and TypeScript major updates ignored (`astro check` refuses TypeScript 7); `astro` and `@astrojs/*` move together.

## Domain jargon

- **Organisation**: owns applications and add-ons; id `orga_...`. British spelling everywhere (API, tools, docs).
- **Personal space**: the user's own organisation, id equal to the user id (`user_...`). Listed first, flagged `personal`.
- **Application**: code Clever Cloud builds and runs (`app_...`). **Add-on**: managed service such as PostgreSQL; public id `addon_...`, provider real id also accepted by the API.
- **Deployment**: one build and start of an application, state `OK`, `WIP` or `FAIL`, with a commit.
- **OAuth1 consumer**: the app registered in the Clever Cloud console; key `--clever-consumer-key`, secret `CLEVER_CONSUMER_SECRET`. Signs every API request (HMAC-SHA1).
- **Required rights**: `access_personal_information`, `access_organisations`, `manage_organisations_applications`, `manage_organisations_services`, `access_organisations_credit_count`, `access_organisations_bills`, `access_organisations_consumption_statistics` (`cleverauth.RequiredRights`). Never members, SSH keys, password, `manage_organisations`.
- **Stored token**: one OAuth1 access token + secret per user, shared by all that user's connections. New sign-in replaces it and revokes the old one.
- **Grant**: one connection's selection, keyed (user, MCP client): access `read`/`write`, org mode `all`/`only`, resource mode `all`/`only`, `metrics_enabled`, listed ids. "All" covers resources created later.
- **Selection page**: `cleverauth` page between Clever Cloud sign-in and the redirect to the client. Changing a selection = reconnecting.
- **Wall**: the grant check inside `internal/clever` before any request. Source of truth. Registry gate in `internal/tools` only hides tools and words errors.
- **Class**: what an operation needs: `read`, `write` (refused read-only), `secret` (env reads incl. exposed env, allowed read-only, values masked), `metrics` (refused when metrics off).
- **Masking**: env values replaced by `[masked]` (name fragments, credential value shapes, every add-on value). Best effort. Fragments and shapes: `internal/mask/mask.go`, `docs/security.md` "Secrets".
- **Scrubber**: removes noted secret values (raw, query-, path-, JSON-escaped, trimmed, per line) from log lines. Overflow fails closed.
- **Warp 10 / PromQL proxy**: Clever Cloud's metrics store, queried here only through a Prometheus-compatible proxy: templated queries, or a PromQL query the server pins to one granted resource (`ScopeQuery`). No WarpScript from a caller; `get_consumption` runs fixed macros.
- **Stats token**: Warp 10 read token minted by `POST /v4/stats/organisations/{orgId}/tokens/read`. May see the whole org: server pins selectors and drops foreign series. A token minted with no application (`list_metrics` for an organisation) is a guess. Memory only.
- **Codegen pipeline**: `operations.go` -> `endpoints.txt` -> `filterspec` -> `openapi.filtered.json` -> `oapi-codegen` -> `api/api.gen.go`. No overlay. Never edit generated code.
- **OAuth jargon** (CIMD, DCR, `private_key_jwt`, PKCE, RFC 9207 `iss`, RFC 8707 `resource`, RFC 9728, refresh grace window): the standard, described in `internal/mcpauth/README.md`. DCR behind `--enable-dcr`.
- **Upstream**: the app's sign-in behind `mcpauth` (`Start`, `Finish`); here `internal/cleverauth`.
- **Network volume**: SQLite file may sit on a mounted network filesystem, so journal mode DELETE, not WAL. No replication or backup ships.

## Conventions

- Env vars unprefixed (`--db-path` -> `DB_PATH`). Secrets env only: `ENCRYPTION_KEYS`, `CLEVER_CONSUMER_SECRET`.
- Never log tokens, token secrets, the consumer secret, stats tokens, codes, request URLs or Clever Cloud response bodies.
  - Secret-holding types print `[redacted]` in `String`, `GoString`, `LogValue` (`config.Config`), tested with `%v`, `%+v`, `%#v`, slog. `config.Config` prints only the count of positional args.
- Never log tool arguments or results above `debug`. Results of `ClassSecret` tools and `SensitiveOutput` tools (`get_logs`) are never logged, even at debug.
- Log a failed Clever Cloud call with `clever.ErrorAttr(err)`: kind, status, cause only.
- Branch on `*clever.Error` `Kind` and on `grants` errors with `errors.Is`, never on messages.
- Every new allowlisted operation: add to `Operations` with class, org and resource params; wall test row; mutation check.
- Treat every Clever Cloud string (names, domains, commits, env values, log lines, metric labels) as untrusted: pass it through `clean` (`internal/tools/output.go`).
- Masking is best effort. Guaranteed: name-fragment and value-shape rules (URL, DSN, `password=`, PEM, JWT), every add-on value, scrub of noted values. Not guaranteed: secrets under other names or shapes, re-encoded, short (< 4 bytes).
- Never extend `mask.secretNameFragments` without the owner's decision.
- No `dry_run` parameter anywhere. Destructive tools: `destructiveHint: true`, lower cap (`maxRedeployItems` 10), description asks the assistant to confirm first.
- Env writes are write-only: `set_env_vars` never returns, logs or quotes a value; `remaining` of a call out of time holds names only. A plain-name variable written this way is not scrubbed from later logs (only values of masked names are). Env writes read the application's environment first (one read per distinct application, charged) and keep the old value of a replaced or removed secret in `retiredStore` for 24 h (`maxLogWindow`), memory only, joined to the Scrubber by `scrubValuesPaid`. The store is keyed by (org, app), not by user: any reader of an application's logs can read its env, so scrubbing a teammate's retired value shows nothing new. Caps: 32 per application, 128 per user (writer), 512 in all as a memory backstop that evicts the oldest value of the heaviest user (its application then fails closed); a user's own cap or application cap marks only the application they write to overflowed. The old value is recorded before the write is sent and kept even if the write fails (it is still live, scrubbed anyway; an applied write whose answer was lost is covered). The app's scrub cache entries (every user's) are dropped before and after the write.
- Only `rollback_applications` takes a `commit` (hex, 7 to 64 characters, checked before any request); every other tool redeploys the application's current commit and never exposes `commit`. No tool takes `use_cache`: `redeploy_applications` always builds without the cache (`redeployUseCache`), `restart_applications` and `rollback_applications` keep it.
- No magic numbers or strings inline: named constants, each with a one-line "why" comment.
- Never ignore errors. Structured `slog` logging.
- User deletion runs `deleteChildRows` (`internal/store/users.go`): the `deleteUserChildren` list, then `mcpauth` `DeleteUserRows`, in one transaction. Add every new per-user table to the list.
- Never hold a store transaction across a call into `mcpauth`: both share the single SQLite connection, so it deadlocks. `DeleteUserRows` takes the caller's transaction by design.
- Every tool needs a `title` and explicit `readOnlyHint`, `destructiveHint`, `openWorldHint` (`TestToolAnnotations`).
- Flags stay in sync with the configuration table in `docs/self-hosting.md`.
- Metrics and label values stay in sync with the metrics table in `docs/self-hosting.md` (`TestMetricsDocTableMatchesRegistered`).
- Every new numeric or on/off flag gets a `config_*` gauge in `configSettings` (never a secret, URL or name). Database gauges are aggregate counts: never a per-user or per-client label.
- Every new feature adds metrics. Label values come from a fixed list owned by code, never an id, name or error text; warn the owner above 5k series.
- Conventional Commits.

## MCP tool design: batching

- Design tools around agent tasks, not API endpoints. Never mirror endpoints 1:1.
- Mutating tools take an array: `items` with `minItems: 1`. Single-item use is N=1. Never ship a unit tool next to its plural twin.
- Batch on the server. Never rely on the agent's parallel tool calls for throughput.
- Return one result per item: `index`, `status`, then `id` or an actionable error, plus a one-line summary ("3 redeployed, 1 failed: item 2"). Never claim atomicity unless tested.
- Reads: keep search single-query. Support `response_format` (`concise` | `detailed`), default `concise`.
- Errors must be specific and actionable, with a correctly formatted example input.
- Never expose a generic `batch_operations` tool that mixes heterogeneous operation types.

### Latency and rate limits

- Keep a batch's worst case under the MCP client's request timeout. If it cannot fit, return partial results plus the remaining items.
- Keep mutations serialized per user (write lock). Charge every upstream call a batch fans out to before it starts.
- Size `maxItems` from the rate limits, not only from upstream batch limits: one call must not exhaust the per-minute quota.
- On 429, honor `Retry-After` only when it fits the client timeout (`maxRetryAfterWait`); else fail fast with `retry after N s`.

## GUESS / verify at smoke test

- Cellar (S3), built against a fake S3 and AWS' published SigV4 vectors only: SigV4 region string `default` accepted by Cellar, path-style addressing on `CELLAR_ADDON_HOST`, the host allowlist (`.clever-cloud.com`, `.clever.cloud`) covers every real Cellar host (Cellar docs show it with and without scheme), the add-on env names above on every Cellar add-on, presigned `PUT` with a signed `Content-Type`, ListObjectsV2 and HeadObject answer shapes, the 24 h link cap suits the clients, Cellar honours `max-keys` and continuation tokens, and `DELETE` of a missing key answers 204.

Built against the fake only. Check each on a real account (Task 16) and fix code + fake together:

- Stats token mint body and answer shape (`mintRequest`, `mintAnswer`, TTL), and whether naming one resource scopes it.
- PromQL proxy URL (`<api>/promql`), basic-auth user, answer shape, add-on public id as `app_id` label.
- Metric discovery (`list_metrics`): the proxy serves `/api/v1/label/__name__/values` and `/api/v1/metadata`; it honours `match[]` and `limit` (else the names of the whole token scope come back, capped at 200, names only); `limit_per_metric`; the metadata answer shape; a mint with an empty `applications` list gives a token for the whole organisation. A name never seen on a real account may not be what an app emits: the list is the only source.
- Free-form PromQL (`query_metrics` `query`): `/api/v1/query_range` route and matrix answer; Clever Cloud's proxy parses the rewritten text like `metricsql` does (a selector the two read differently could escape the pin; the answer filter cannot catch an aggregate with no id label); the proxy accepts `owner_id` and `app_id` as labels on every series; MetricsQL extensions (`or` groups, `union`, `default`) work or fail cleanly upstream; the 2000-character cap and the 60-point cap suit it.
- Log event fields (`date`, `message`, `instanceId`...), `END_OF_STREAM` vs `LIMIT_REACHED`, `since`/`until` bounds, `more` when exactly `limit` lines.
- `resource_logs` `resourceId`: public add-on id or provider real id.
- Personal space routes: does `/v2/organisations/{user_id}/applications` answer?
- Consumer rights: the 7 rights suffice for every tool; console offers them as named (the three billing names are guesses).
- Callback: Clever Cloud keeps the `state` query of `oauth_callback`, and the request-token answer carries `oauth_callback_confirmed=true`.
- Mismatched organisation and application: each route answers 404 (v2 application, env, v4 logs, stats mint). If any route answers for a foreign pair, bind applications to their organisation by lookup in the wall.
- Log stream: the real event name, and whether heartbeats arrive between events (the stream deadline must not count them as lines).
- Add-on env route: answer shape, and whether it takes the public or the real add-on id.
- `exposed_env` answer shape (object or name/value pairs, both accepted); TCP/UDP redirection `namespace` and `port`.
- `PUT application` (scale: read, then PUT with every setting the read returned, only the limits replaced): the fields the read cannot return (`instanceType`, `instanceVariant`, `instanceVersion`, `deploy`, `oauth*`, `publicGitRepositoryUrl`, `applianceId`, `tags`, `env`) are left out, assumed to keep their stored value; carried values (`zone` short name, `forceHttps`, `instanceLifetime`, `branch`, `buildFlavor`) accepted back as read; read-then-PUT is not atomic; `name` required; `minFlavor`/`maxFlavor`/`buildFlavor` read back as `{name}` objects and take the catalog `name`; flavor catalog `available` flag and name case; `cpus` decoded as a bare number; `maxScaleInstances` 40 ceiling.
- Domain with a path sent as one escaped segment (`%2F`); vhost `PUT`/`DELETE .../vhosts/{domain}` need a trailing `/` or not; answers for an attached domain (assumed 200) or one owned by another application (assumed 400/409); can the free `*.cleverapps.io` domain be removed; default domain suffix `.cleverapps.io`.
- `deployment.url` is the git push address (and for a linked third-party repo); instance `state` (`UP`, `STARTING`, `STOPPING`), `flavor.name`, `deployId`, `commit` fields; deployment `cause`, `action`, `instances`; deployment `date` is the start, no end date; deployment id format (`deployment_<uuid>` or uuid) for `deploymentId`.
- Zones: country and city may arrive in `tags`. Add-on provider `plans[].price` unit (euros per month assumed).
- `deploymentId` query of the v4 application log route filters lines by deployment, and event data carries `deploymentId`; what a build prints under it.
- State spellings: instance `UP`, deployment `FAIL`, application `SHOULD_BE_DOWN` exactly for a stopped one (the only value `start_applications` accepts).
- `useCache` defaults to true when the query omits it (restart, start and rollback rely on it; redeploy sends `useCache=no`); `POST .../instances` on a stopped application starts it; `DELETE .../instances` answers 200 and leaves `SHOULD_BE_DOWN`; cancel answers 404/409/400/422 for a finished deployment.
- `PUT .../env/{name}` with `{"value": ...}` accepts an empty value and answers 200 for create and update; `DELETE` answers 404 for a missing variable; a 4xx body may repeat the value (never read into any text).
- Redeploy with `commit=<hex>` accepts abbreviated hashes (7+ characters); status for an unknown commit (assumed 400/404/409/422).
- Org/app mismatch must be smoke-tested for the new write routes too (release blocker for writes): PUT/DELETE env, vhosts, `DELETE .../instances`, `DELETE .../deployments/{id}/instances`, PUT application, plus `get_deployment`, exposed env and tcp/udp redirs. The wall matches listed ids without their org: a route that ignores the org segment lets a grant on org B reach an unselected app of org A.
- `restart_applications` on a stopped application starts it (POST instances), without `start_applications`' state check or cost warning; the description says so. `start_applications` reads the state then POSTs: an application started in between is redeployed (check-then-act gap).
- The 30 s per-item reserve (`writeItemReserve`) ignores items of several requests (scale 2, start 2, env write 1 to 2): a slow Clever Cloud can push a call past a 60 s client timeout.
- Old values of replaced or removed secrets (`retiredStore`, 24 h, memory only) do not cover: values changed outside this server (console or CLI, including a change between the pre-read and the write of one call), plain-name variables, a server restart, the deletion of the user who made the change, lines older than 24 h.
- Billing and create/delete (client layer built against the fake only): credit and invoice routes and wire shapes (`userclient_billing.go`), the Warp 10 exec route and macros (`@clevercloud/app_consumption`, `@clevercloud/addon_consumption`) and answer shape (`consumption.go`), flavor price unit (EUR per hour) and add-on plan price unit (EUR per month) behind the cost guard, the plan identifier accepted by add-on creation, create-application body fields, `GET /v2/products/instances` runtimes answer, org/app mismatch on `DELETE` routes, and the three billing right names in the console.
- Database tools (built against the fake, local PostgreSQL 16, MariaDB 10.11 and miniredis only): the read-only user routes `/v4/addon-providers/{postgresql-addon|mysql-addon}/addons/{realAddonId}/read-only-users` (GET list, POST create) and their wire fields (public API routes not found); the add-on env variable names (`POSTGRESQL_ADDON_HOST/PORT/USER/PASSWORD/DB`, `MYSQL_ADDON_*`, `REDIS_HOST/PORT/PASSWORD`, `REDIS_URL`) and provider ids (`postgresql-addon`, `mysql-addon`, `redis-addon`); whether the server can reach the add-on hosts (egress) and their certificates pass `verify-full` (else `--db-require-tls=false`); connection limits of small plans against `--db-max-connections`; MySQL tested on MariaDB only; a Redis reply of a huge array is held in memory before truncation. Until the read-only user routes are confirmed, read calls fail closed.
- The 50 s fan-out budget fits the real MCP clients' request timeout (Claude, ChatGPT).

## References

- Design spec: `docs/superpowers/specs/2026-12-04-clevercloud-mcp-design.md`
- Auth package reference: `internal/mcpauth/README.md`
- Operator docs: `docs/self-hosting.md`, `docs/security.md`, `docs/directory-submission.md`
- Roadmap: GitHub issues labelled `enhancement`
