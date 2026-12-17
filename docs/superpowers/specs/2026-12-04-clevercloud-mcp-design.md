# clevercloud-mcp design

Date: 2026-12-04. Status: approved.

## Intent

Let a Clever Cloud user connect Claude, ChatGPT or any MCP client to their Clever Cloud account and say things like:

- "Read the logs of app X and find bugs."
- "Redeploy app X."
- "Show me the database status and metrics."

Why: Clever Cloud users debug and operate from a console or CLI. An assistant that reads logs and status and can redeploy removes the copy-paste loop. The account holds production systems, so the user must control exactly what the assistant sees and does, per connection.

## Goals

1. Hosted, multi-tenant MCP server. One Go binary, one SQLite file, one instance (as today).
2. Sign-in to Clever Cloud with OAuth1.
3. A selection page after Clever Cloud sign-in and before the redirect back to the MCP client. The user chooses, for this connection only:
   - organisations: all, or a chosen list;
   - applications and add-ons: all, or a chosen list;
   - access: read-only or read-write.
4. The server enforces the selection on every call (see Enforcement).
5. Secrets are masked (see Secrets).
6. First tool set: logs, status, deployments, env names, metrics, redeploy.

## Non-goals

- Creating, deleting, scaling or reconfiguring apps and add-ons.
- Setting or deleting env vars. Billing, members, ssh keys, password, OAuth consumers, service tokens.
- Git operations.
- Editing a selection after the fact. v1 changes a selection by revoking the connection and connecting again.
- Bearer API tokens. OAuth1 only.
- Kubernetes, network groups, and the add-on providers other than reading generic add-on state.
- Free-form WarpScript or free-form PromQL.

## Anti-goals

The project fails, even if it works technically, when:

- a read-only connection can change anything;
- a connection can reach an organisation, app or add-on outside its selection;
- a database password, env secret or OAuth secret reaches the assistant, a log line or the SQLite file in clear text.

## Constraints

- Keep the platform conventions in `CLAUDE.md`: no magic values, structured `slog`, never ignore errors, Conventional Commits, tools designed around tasks and not endpoints, mutating tools take `items`, destructive tools set `destructiveHint: true` and use a lower cap.
- OAuth1 access tokens do not carry per-resource rights. The Clever Cloud rights are coarse (`manage_*`), so narrowing is the server's job.
- `mcpauth` parks sign-in data unencrypted in `auth_pending` for at most 10 minutes. No long-lived secret goes there.
- The Clever Cloud OpenAPI file (`https://api.clever-cloud.com/openapi.json`, OpenAPI 3.1.0, 272 paths) is the source for the generated client.
- Metrics are not in that file (see Metrics).
- The hosted instance is unofficial. It does not use Clever Cloud logos and states that it is not affiliated.

## Approaches considered

Enforcement of the per-connection selection:

- **A. Gate in the tool registry.** Each tool declares its class and ids; a middleware checks. Simple, but a tool that calls an extra endpoint escapes.
- **B. Gate at the Clever Cloud client.** The client exposes only allowlisted operations and checks each against the grant. No bypass, but list calls need result filtering and tools cannot hide themselves.
- **C. Both.** B is the wall, A hides tools and gives clear errors.

Chosen: C. B is cheap because the allowlist (`endpoints.txt`) and the operation classes already exist in the pipeline.

## Design

### Upstream sign-in (`internal/cleverauth`)

Implements `mcpauth.Upstream`.

1. `Start`: `POST /v2/oauth/request_token` with the hosted consumer, callback `/oauth/clever/callback`. Park the request token and its secret, redirect to `/v2/oauth/authorize?oauth_token=...`. The request-token secret is encrypted with the keyring before it is parked (my call: it is short-lived but still a secret).
2. `Finish`: `POST /v2/oauth/access_token` with the verifier. Fetch the user (`GET /v2/self`). Save the user and the encrypted access token and secret in the store. Park only the user id. Return an app step.
3. App step: render the selection page. On submit, write the grant row, then `Server.Resume` issues the code.
4. A failure after the exchange revokes the new token (`DELETE /v2/self/tokens/{token}`) on a detached context.
5. Requested OAuth rights, the minimum for the tool set: `access_personal_information`, `access_organisations`, `manage_organisations_applications`, `manage_organisations_services`. Never request bills, members, ssh keys, password, `manage_organisations`.
6. The consumer key and secret come from the environment (`CLEVER_CONSUMER_KEY`, `CLEVER_CONSUMER_SECRET`), never from flags or files.

### Selection page

```
Connect Claude to Clever Cloud
Signed in as <user>

Organisations   (o) All   ( ) Only these:  [x] Acme  [ ] Side project
Apps & add-ons  (o) All   ( ) Only these:  [x] api-prod  [ ] pg-main ...
Access          (o) Read-only   ( ) Read-write
Metrics         [x] Allow metrics (observability stack)

                                   [ Allow ]
```

- The metrics switch covers `query_metrics` only (user decision). Logs stay under the normal read access.
- Default: checked (user decision). It is a plain checkbox, so the page needs no script.
- Unchecked: `query_metrics` is hidden from the connection, the wall refuses any metrics operation, and no Warp 10 token is ever minted for it.

- Data comes from `GET /v2/summary` and the per-organisation list calls.
- The page uses the shared `mcpauth` layout and CSP (no script). "Only these" works with plain form fields.
- Default: all organisations, all resources, read-only.
- The personal space appears as a pseudo organisation.
- Large accounts: the page lists up to a fixed number of resources per organisation. Beyond it, only "All" is offered for that organisation (my call; the cap is a named constant).

### Grant model (`internal/grants`)

- Table `grants`, one row per (user, MCP client): access level, organisation mode (`all` | `only`), resource mode (`all` | `only`), `metrics_enabled` (boolean, default true).
- Table `grant_items`: (grant, kind `org` | `app` | `addon`, id).
- Effective rule: an app or add-on is reachable when its organisation is allowed and (resource mode is `all` or its id is listed). "All" is dynamic: new resources are covered.
- Deleted with the user (`deleteUserChildren`) and with the client (revoke), in the same transaction as `mcpauth` rows.
- The grant is read by the tool server on each call from the verified token's user and client. Refresh tokens keep it.
- `mcpauth` change (small, in scope; the package is owned in this repo): today the client's authorization form is unexported and the verifier exposes only the user id (`mcpauth.UserID`). Add `Pending.ClientID()` for the app step and `mcpauth.ClientID(ctx)` next to `UserID`, with tests.
- Reconnect (my calls):
  - The primary key is (user, client). Connecting the same client again replaces that client's grant, so its existing tokens take the new scope. Two different clients keep two grants.
  - There is one stored OAuth1 token per user, shared by all that user's connections. A new sign-in replaces it and revokes the old one at Clever Cloud.
  - Revoking one connection deletes only its grant. When the user's last grant is gone, the stored OAuth1 token is revoked at Clever Cloud and the user is deleted.
  - A client's own call to the revoke endpoint does this too: `mcpauth.Config.OnGrantEnded` runs once the client holds no live token of the user (after a revoke, a refresh token reuse or the expiry sweep), and the server wires it to the same path (scrub cache dropped, grant deleted, last connection deletes the user). A hook failure is logged; the revoke answer stays 200.

### Enforcement (option C)

- Client wall (`internal/clever`): every operation has a class (`read`, `write`, `secret`, `metrics`; `metrics` is refused when `metrics_enabled` is false) and names the path parameters that identify its organisation and resource. The client receives the grant with the call context and refuses with a typed error before any HTTP request when:
  - the class is `write` and access is read-only;
  - the organisation or resource is outside the grant;
  - the operation is not in the allowlist.
- List operations return results filtered by the grant.
- Organisation id: every allowlisted operation uses an organisation-scoped route (`/v2/organisations/{id}/...`, `/v4/logs/organisations/{orgId}/...`), so the wall reads the organisation from the path and needs no lookup. `/v2/self/...` routes are never allowlisted. Clever Cloud itself returns 404 when an app does not belong to the organisation in the path.
- Add-on ids: Clever Cloud accepts the public add-on id or the provider's real id on most routes. `grant_items` stores the public id (`addon_...`). When a call names a real id, the wall resolves it to the public id through `GET .../addons/{addonId}` (it returns the public id) with a short cache. If the lookup fails, the call is refused (fail closed).
- Registry gate (`internal/tools`): a read-only connection does not see write tools. Tool errors say which part of the grant refused and how to change it (reconnect).
- Mutation tests: removing each check must fail a test (user rule for critical paths).

### Secrets

User decision: mask secret-looking values. Additions (my calls):

- Env var values are masked when the name contains `PASSWORD`, `PASS`, `PWD`, `SECRET`, `TOKEN`, `KEY`, `URI`, `URL`, `DSN`, `CERT`, `CRED`, `AUTH`, `PRIVATE`, `SALT`, `SIGN`, `WEBHOOK` or `CONN` (case-insensitive; list is a named constant).
- Values shaped like a credential are masked whatever the name: DSNs (`@tcp(`, `@unix(`), `password=`, `pwd=`, `secret=`, `token=` pairs, PEM blocks and JWTs. A value longer than 16 KiB is masked without inspection.
- Values that look like `scheme://user:pass@host` are masked whatever the name.
- Add-on env and linked add-on env (credentials) are always masked.
- OAuth consumer secrets, service tokens and webhook secrets are never fetched.
- Every value masked in a call is also scrubbed from log lines returned in the same call. Name matching can miss, so the docs state that masking is best effort.
- Masked values read `[masked]`.

### Tools (v1)

Reads, all `readOnlyHint: true`:

1. `list_organisations`
2. `list_applications` (organisation)
3. `get_application` (status, instances, variant, domains, last deployments)
4. `list_addons` (organisation)
5. `get_addon` (provider, plan, status)
6. `list_deployments` (application)
7. `get_logs` (application or add-on; bounded window: `since`, `until`, `limit`, optional text filter)
8. `list_env` (application; names, masked values, optional linked add-on names)
9. `query_metrics` (see Metrics)

Write:

10. `redeploy_applications`: `items` of application refs, `maxItems` sized from the rate limit. One result per item. Class `write`.

Tool count test: `TestRegistryHas10Tools`. Annotations follow `TestToolAnnotations`.

Logs: checked in the OpenAPI file. `GET /v4/logs/organisations/{orgId}/applications/{appId}/logs` and `.../resources/{resourceId}/logs` (add-ons) are in it, accept OAuth1 with the `access_organisations` right, and answer Server-Sent Events. The stream ends with an `END_OF_STREAM` event at `limit`, `until` or a timeout, and resumes with `Last-Event-ID`. The generated client does not handle SSE, so a small hand-written SSE reader sits behind the same wall. The tool reads a bounded window with a hard cap on lines and bytes, and returns a "more available" marker plus the next `since`.

Redeploy: `POST /v2/organisations/{id}/applications/{appId}/instances` (query `commit`, `useCache`). v1 exposes neither `commit` nor arbitrary commits: it redeploys the application's current commit, without the build cache (`redeploy_applications`) or, in `restart_applications`, with it. A read-write grant therefore cannot deploy chosen code. The tool redeploys immediately; there is no preview step. Read-only connections never see it and the wall refuses it, and the item cap is lower than for reads (a named constant).

### Metrics

- Source: Warp 10 through the Erlenmeyer PromQL proxy (user decision: Prometheus style only).
- Token: a read token minted from the v4 stats API (`POST /v4/stats/organisations/{org}/tokens/read`). The server mints it with a 15-minute TTL and caches it per (user, organisation, resource) for at most 4 minutes. The grant is checked before the cache, so a narrowed grant never reuses a cached token. Not in the OpenAPI file: this client is hand-written.
- Scope of the token, and what it means for the grant: the Clever Cloud metrics docs show Warp 10 series carrying `owner_id` (organisation) and `app_id` labels, and example queries that return every bucket of an organisation or the consumption of all applications of an organisation with one read token. So the token cannot be trusted to hide applications: the server must. Assume a token sees the whole organisation until the smoke test proves otherwise.
  - Mint the narrowest token the stats API allows (the request body names the Warp 10 applications and a TTL; newer clients also advertise "scoped" tokens). Never cache a token across organisations.
  - Every query is templated by the server. The server writes the `owner_id` and `app_id` selectors from the grant, never from tool input. A resource id outside the grant is refused before any query.
  - Defense in depth: drop every returned series whose `app_id` or `owner_id` is not in the grant, and log the drop. A test feeds the fake a series from a foreign app and expects it removed.
  - The token and the proxy credentials never reach the assistant, logs or the store. They stay in memory only (my call).
- `query_metrics` takes a metric name from a fixed enum (CPU, memory, disk, connections and the like, mapped to templated PromQL), a resource and a range. No free-form query.
- **Risk:** I have not confirmed the proxy answers for every add-on type, nor which metric names exist. User decision: build on a fake first (see Testing), so this is checked in the real-account smoke test at the end. Fallback if it fails: ship `query_metrics` for applications only, and answer database health from `get_addon` and instance state. The metric enum and PromQL templates are the part most likely to change at that step, so keep them in one table.

### Codegen pipeline

`endpoints.txt` (allowlist) to `filterspec` to `openapi.filtered.json` to `oapi-codegen` to `api.gen.go`, as today. OpenAPI 3.1: the plan must check `oapi-codegen` and `kin-openapi` support, and fall back to downgrading the filtered file if needed.

### Naming

- Module `github.com/samber/clevercloud-mcp`, binary `clevercloud-mcp`, metrics namespace `clevercloud_mcp`, scope `clever`, callback `/oauth/clever/callback`.

### Testing

- User decision: build and test everything against a fake first. The owner registers the real OAuth consumer later. The plan ends with one real-account smoke test: OAuth1 sign-in, a log read, a redeploy, one metric query. Anything the fake got wrong is fixed there.
- A fake Clever Cloud (`internal/clever/clevertest`): OAuth1 endpoints with signature checking, `/v2/summary`, list, status, logs and redeploy.
- `TestConformanceWiring` runs the shared suite (`TestConformance`) against the new wiring.
- Grant tests cover pivot cases: metrics switch off (tool hidden, call refused, no token request reaches the fake), empty selection, one org of two, an id from another organisation, access flipped, grant deleted with the client, resource created after an "all" grant.
- Every Clever Cloud error kind (no connection, slow, 401, 403, 404, 5xx, malformed, paginated) has a test.

## Left to the builder

- Exact tool argument shapes and response fields.
- The OAuth1 signing code (library or hand-written). It needs HMAC-SHA1 and correct parameter encoding.
- Whether the personal space maps to `/v2/organisations/{id}` or to `/v2/self`.
- Rate-limit numbers for Clever Cloud calls, and the cap constants.
- Site visual changes beyond the text.
