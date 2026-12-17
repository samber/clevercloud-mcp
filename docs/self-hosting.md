# Self-hosting

Run your own `clevercloud-mcp` instance: one Go binary, one SQLite file, exactly one process. For what the server does and how to use it, see the [README](../README.md).

## Quick start (local)

You need Go 1.26 or newer and a Clever Cloud OAuth consumer (see [OAuth consumer setup](#oauth-consumer-setup); for local use, its callback is `http://localhost:8080/oauth/clever/callback`).

```sh
go install github.com/samber/clevercloud-mcp/cmd/clevercloud-mcp@latest

# Generate an encryption key for the Clever Cloud tokens stored in the database.
export ENCRYPTION_KEYS="$(clevercloud-mcp genkey)"
export CLEVER_CONSUMER_SECRET="<your consumer secret>"

clevercloud-mcp serve \
  --base-url http://localhost:8080 \
  --site-url http://localhost:4321 \
  --clever-consumer-key "<your consumer key>"
```

The server listens on `127.0.0.1:8080`, stores its database in `./data/clevercloud-mcp.db`, and serves the MCP endpoint at `http://localhost:8080/mcp`. The server renders no web page of its own apart from the sign-in pages: `GET /` redirects to `--site-url`.

Plain `http` is accepted only for `localhost` and `127.0.0.1`. Claude and ChatGPT connect from their own cloud, so they cannot reach a server on your laptop: to try them, expose the server through an HTTPS tunnel and use the tunnel URL as `--base-url`, or deploy it on a server with a public HTTPS address.

No prebuilt binary or Docker image is published today: build with `go install`, `go build ./cmd/clevercloud-mcp` or `make build` (`CGO_ENABLED=0` works).

The build sets the version that `clevercloud-mcp version` prints and that every request to Clever Cloud sends in its `User-Agent` header (`clevercloud-mcp/<version>`):

- `make build` compiles every package, then writes `dist/clevercloud-mcp` stamped with the output of `git describe --tags --always --dirty`. Run `make build VERSION=v1.2.3` to stamp another value.
- Without make, stamp it yourself: `go build -ldflags "-X main.version=v1.2.3" ./cmd/clevercloud-mcp`.
- An unstamped binary reports the module version Go recorded: `go install ...@v1.2.3` gives `v1.2.3`, and a plain `go build` in a git checkout gives a pseudo-version. Only when Go recorded no module version does it report the commit (12 characters, plus `-dirty`), else `dev`.

## Health check

There is no dedicated health route. `GET /.well-known/oauth-authorization-server` answers 200 with static JSON once the server runs, without calling Clever Cloud: use it for load balancer and uptime checks.

## Commands

| Command                       | Purpose                                                                   |
| ----------------------------- | ------------------------------------------------------------------------- |
| `serve` (default)             | Runs the server.                                                          |
| `genkey`                      | Prints a new encryption key entry (`keyid:base64`) for `ENCRYPTION_KEYS`. |
| `rekey`                       | Re-encrypts every stored Clever Cloud token with the active (first) key.  |
| `disconnect <clever-user-id>` | Deletes every row about the user, then revokes their Clever Cloud token.  |
| `version`                     | Prints the version.                                                       |

Flags come before positional arguments, for example `clevercloud-mcp disconnect --db-path /data/clevercloud-mcp.db user_00000000-0000-0000-0000-000000000000`. The argument is the user's Clever Cloud id (`user_...`). `disconnect` prints that id, the internal user id, and whether the token was revoked. When Clever Cloud refuses the revoke, or the stored token cannot be decrypted, the user is still deleted and the line says "token NOT revoked": remove the application in the Clever Cloud console.

## Deploys and shutdown

- Run exactly one instance. Rate limits and each user's write lock live in memory, and the sign-in replaces and revokes a user's stored token: two processes on one database would double the budgets and race on that token. Most PaaS hosts overlap old and new instances during a deploy by default; switch that off (stop-then-start, or a single-instance deploy strategy). `rekey` and `disconnect` may run beside the server.
- Give the process a kill grace period of more than 1 minute after `SIGTERM`: on `SIGINT` or `SIGTERM` the server stops within 1 minute.
  - At once: it stops accepting connections, its background jobs stop taking new work, and it ends the open MCP notification streams (`subscriptions/listen`; clients reopen them on the next instance).
  - Requests in flight run to their end. After 53 s the server cancels the ones still running and waits up to 7 s for them to return (the longest detached revoke, 5 s, plus a margin). A sign-in that fails during the stop still revokes the token it created, within 5 s.
  - The background jobs then end and the database closes. The process exits with status 0 after a clean stop, and 1 when it had to cancel requests.
  - A second `SIGTERM` or `SIGINT` during the stop ends the process at once, without the steps left. A shorter grace (Fly.io defaults to 5 s, Cloud Run to 10 s) cuts the stop the same way.
- `serve`, `rekey` and `disconnect` refuse to open a database that records a migration the binary does not embed, with an error naming the file: an older binary does not run on a database a newer one migrated. Run the newer build again or restore a backup made with the older one; never delete the file.

## Configuration

Every flag can also be set with an environment variable of the same name, uppercased, with dashes replaced by underscores (`--db-path` becomes `DB_PATH`). There is no prefix. When both are set, the flag wins. The two secrets, `CLEVER_CONSUMER_SECRET` and `ENCRYPTION_KEYS`, can only be set in the environment, so they never appear in process listings. Printed or logged, the configuration shows `[redacted]` in place of both and of the metrics password.

| Flag                      | Environment variable     | Default                                                 | Purpose                                                                                                                                                                                                 |
| ------------------------- | ------------------------ | ------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `--base-url`              | `BASE_URL`               | required for `serve`                                    | Public HTTPS origin of the server, without a path (a trailing slash is accepted). Also the OAuth issuer. `http` is accepted only for `localhost` and `127.0.0.1`.                                       |
| `--site-url`              | `SITE_URL`               | required for `serve`                                    | Website URL. `GET /` redirects to it with a 302. Must be `https`, or `http` on `localhost` and `127.0.0.1`.                                                                                             |
| `--listen`                | `LISTEN`                 | `127.0.0.1:8080`, or `0.0.0.0:$PORT` when `PORT` is set | Listen address.                                                                                                                                                                                         |
| `--db-path`               | `DB_PATH`                | `./data/clevercloud-mcp.db`                             | SQLite file. One server instance only; `rekey` and `disconnect` may run beside it. Rollback journal: a network volume works.                                                                            |
| `--clever-consumer-key`   | `CLEVER_CONSUMER_KEY`    | required for `serve` and `disconnect`                   | Key of the OAuth 1.0a consumer registered in the Clever Cloud console.                                                                                                                                  |
| `--clever-api-url`        | `CLEVER_API_URL`         | `https://api.clever-cloud.com`                          | Clever Cloud API origin, without a path. `https`, or `http` on `localhost` and `127.0.0.1` for tests. Read by `serve` and `disconnect` only.                                                            |
| (environment only)        | `CLEVER_CONSUMER_SECRET` | required for `serve` and `disconnect`                   | Secret of the Clever Cloud OAuth consumer. It signs every request to Clever Cloud and is never logged.                                                                                                  |
| (environment only)        | `ENCRYPTION_KEYS`        | required for `serve`, `rekey` and `disconnect`          | Comma-separated `keyid:base64` keys from `genkey`. The first one encrypts new data; the others still decrypt.                                                                                           |
| `--enable-dcr`            | `ENABLE_DCR`             | `true`                                                  | Keep OAuth Dynamic Client Registration for clients that do not support Client ID Metadata Documents.                                                                                                    |
| `--log-level`             | `LOG_LEVEL`              | `info`                                                  | `debug`, `info`, `warn` or `error`. `debug` writes tool arguments and most results, which contain personal data, to the logs.                                                                           |
| `--metrics`               | `METRICS`                | `false`                                                 | Enable the Prometheus endpoint.                                                                                                                                                                         |
| `--metrics-path`          | `METRICS_PATH`           | `/metrics`                                              | Metrics endpoint path. Must start with `/`.                                                                                                                                                             |
| `--metrics-listen`        | `METRICS_LISTEN`         | main listener                                           | Optional separate address for metrics, e.g. `127.0.0.1:9090`.                                                                                                                                           |
| `--metrics-user`          | `METRICS_USER`           | none                                                    | Basic-auth user, required with `--metrics`.                                                                                                                                                             |
| `--metrics-password`      | `METRICS_PASSWORD`       | none                                                    | Basic-auth password, 16 characters or more. Required with `--metrics` unless `--metrics-password-file` is set.                                                                                          |
| `--metrics-password-file` | `METRICS_PASSWORD_FILE`  | none                                                    | File holding the basic-auth password. Safer than passing it on the command line. Cannot be combined with `--metrics-password`.                                                                          |
| `--rate-limit-reads`      | `RATE_LIMIT_READS`       | `120`                                                   | Read budget per user per minute.                                                                                                                                                                        |
| `--rate-limit-writes`     | `RATE_LIMIT_WRITES`      | `30`                                                    | Write budget per user per minute. Each item of a write call costs one per request it sends (one for a redeploy, restart, stop or domain, two for a start, three for a scale). A call spends at most 10. |
| `--rate-limit-global`     | `RATE_LIMIT_GLOBAL`      | `1200`                                                  | Budget per minute across all users, so the instance stays inside the consumer's Clever Cloud budget.                                                                                                    |
| `--openai-apps-challenge` | `OPENAI_APPS_CHALLENGE`  | none                                                    | OpenAI domain-verification token, served as plain text at `/.well-known/openai-apps-challenge`. Without it, that path answers 404. See [directory submissions](directory-submission.md).                |

Required values per command:

- `serve`: `--base-url`, `--site-url`, `--db-path`, `--clever-consumer-key`, `CLEVER_CONSUMER_SECRET`, `ENCRYPTION_KEYS`.
- `disconnect`: `--db-path`, `--clever-consumer-key`, `CLEVER_CONSUMER_SECRET`, `ENCRYPTION_KEYS`. The consumer signs the revoke of the user's token at Clever Cloud.
- `rekey`: `--db-path`, `ENCRYPTION_KEYS`. It reads no Clever Cloud setting.
- `genkey` and `version` read no configuration.

**Name collisions.** The unprefixed names can clash with variables your host or shell already sets. Check these before you deploy: `BASE_URL`, `SITE_URL`, `LISTEN`, `DB_PATH`, `CLEVER_CONSUMER_KEY`, `CLEVER_CONSUMER_SECRET`, `CLEVER_API_URL`, `ENCRYPTION_KEYS`, `ENABLE_DCR`, `LOG_LEVEL`, `METRICS`, `METRICS_PATH`, `METRICS_LISTEN`, `METRICS_USER`, `METRICS_PASSWORD`, `METRICS_PASSWORD_FILE`, `RATE_LIMIT_READS`, `RATE_LIMIT_WRITES`, `RATE_LIMIT_GLOBAL`, `OPENAI_APPS_CHALLENGE`, plus `PORT`.

**Outbound hosts.** The server calls only `--clever-api-url`. Metrics queries go to `<clever-api-url>/promql`, an address not yet confirmed against Clever Cloud.

### Metrics

With `--metrics`, the endpoint serves these metrics, all prefixed `clevercloud_mcp_`, beside the standard Go runtime (`go_`) and process (`process_`) metrics. No label carries a user, client, organisation or resource identifier.

| Metric                           | Labels and values                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| -------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `tool_calls_total`               | `tool`; `status`: `ok`, `error`, `rate_limited`, `canceled`, `invalid_input` (arguments the tool's input schema refused), `refused` (the registry gate or the connection's selection refused the call).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `tool_call_duration_seconds`     | `tool` (histogram).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `upstream_calls_total`           | `operation`: `list_organisations`, `list_applications`, `get_application`, `list_addons`, `get_addon`, `list_deployments`, `application_env`, `linked_addon_env`, `addon_env`, `application_logs`, `resource_logs`, `redeploy_application`, `stats_token`, `get_deployment`, `list_vhosts`, `list_instances`, `application_exposed_env`, `list_tcp_redirs`, `list_udp_redirs`, `list_addon_providers`, `list_flavors`, `list_zones`, `stop_application`, `cancel_deployment`, `update_application`, `put_vhost`, `delete_vhost`, `put_env_var`, `delete_env_var`, `create_application`, `delete_application`, `create_addon`, `delete_addon`, `list_runtimes`, `get_credits`, `list_invoices`, `oauth_request_token`, `oauth_access_token`, `self`, `summary`, `revoke_token` (the allowlisted Clever Cloud operations), `other` for any request outside that list; `status`: `2xx`, `3xx`, `4xx`, `5xx`, `other` (any other code), `none` (no response). One per request, retries included. |
| `upstream_call_duration_seconds` | `operation` (histogram).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| `rate_limited_total`             | `kind`: `read`, `write` (a user's per-minute budget), `global` (the instance's budget), `upstream` (Clever Cloud answered 429).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `oauth_grants_total`             | `kind`: `authorization_code` (code exchange), `refresh_token` (refresh). One per token response to an assistant.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| `oauth_client_auth_total`        | `result`: `ok`; `invalid` (unknown client, malformed or unverifiable assertion, a client secret sent); `downgrade` (a `private_key_jwt` client without an assertion, or a public client with one); `bad_alg`; `lifetime` (assertion expired, too long or not yet valid); `jti_reused`; `keys_unavailable` (the client's key set cannot be fetched); `document_unusable` (a CIMD client holding tokens while its document is refused or unreachable: the request answers 500 so the client keeps its tokens); `error` (store failure).                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `oauth_key_set_fetches_total`    | `result`: `ok`, `error`, `stale` (served from cache after a failed fetch), `refetch_throttled` (a refetch for an unknown key id within a minute of the last one).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| `oauth_documents_refused_total`  | `reason`: `status_400`, `status_404`, `status_410`, `invalid_json`, `invalid_metadata`, `client_id_mismatch`, `auth_method`, `invalid_keys`, `content_type`, `too_large`, `redirect`, `forbidden_address`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |

## OAuth consumer setup

The server signs users in with an OAuth 1.0a consumer that you register in the Clever Cloud console, under the organisation that will own it.

The console's labels may differ from the ones below.

1. In the [Clever Cloud console](https://console.clever-cloud.com), open the organisation and create an **OAuth consumer**.
2. Give it a name and a description that users will recognize on Clever Cloud's authorization page, and the URL of your website.
3. Set the callback URL to `https://<host>/oauth/clever/callback`, where `<host>` is the host of `--base-url`. The server appends a `state` parameter to it at each sign-in.
4. Grant exactly these seven rights, no more: `access_personal_information`, `access_organisations`, `manage_organisations_applications`, `manage_organisations_services`, `access_organisations_credit_count`, `access_organisations_bills`, `access_organisations_consumption_statistics`. Together they cover reading the account, its applications and add-ons with their environment, logs and metrics, the changes the tools make (redeploy, restart, stop, start, scale, domains, environment variables, create, delete) and read-only credits, invoices and consumption. The last three exist because of the billing tools: users who connected before them must reconnect. That the rights suffice for every tool is checked at the smoke test.
5. Save, then put the consumer key in `--clever-consumer-key` and the secret in `CLEVER_CONSUMER_SECRET`.

Never grant the members, SSH keys, password or organisation management rights: no tool needs them. The rights are what Clever Cloud lets the token do; the per-connection selection narrows it further, inside the server (see [Security notes](security.md#the-selection-and-how-it-is-enforced)).

A connected user's token works for every organisation their account belongs to. The consumer must be usable by accounts other than the one that owns it.

**Rotating the consumer secret.** Regenerate it in the console, set it in `CLEVER_CONSUMER_SECRET`, and restart. Whether stored user tokens survive a new consumer secret is not documented by Clever Cloud; assume users may have to reconnect, and do it during a quiet period.

## Rotating the encryption key

1. Run `clevercloud-mcp genkey` and put the new entry first in `ENCRYPTION_KEYS`, keeping the old one after it: `ENCRYPTION_KEYS="<new>,<old>"`.
2. Restart the server.
3. Run `clevercloud-mcp rekey` against the live database. It re-encrypts every stored Clever Cloud token with the new key and prints how many rows it rewrote.
4. Keep the old key listed for 180 days. The tokens the server issues to assistants are signed with a secret derived from the keys, so removing the old key early forces users who have not used their assistant since the rotation to reconnect.

## Storage, backups and network volumes

- The database is one SQLite file with a rollback journal (journal mode `DELETE`, not WAL), so it works on a mounted network volume. Keep it on a volume that survives redeploys.
- No backup or replication ships with the project. Back up the file with your host's volume snapshots, or copy it while the server is stopped.

## What the server stores

- The user's Clever Cloud id, the date they connected and the date of their last use.
- Their Clever Cloud OAuth access token and token secret, encrypted with AES-256-GCM. One token per user, shared by all their connections; a new sign-in replaces it and revokes the old one.
- One selection per connection: access level, organisation and resource modes, the metrics switch, and the ids of the organisations, applications and add-ons ticked.
- Signatures of the tokens issued to assistants, and the assistants' client registrations.
- Sign-ins in progress, with the Clever Cloud request token and its encrypted secret. They expire after 10 minutes and are deleted within the hour.

The server never stores environment values, log lines, metrics, deployment data, or the arguments and results of tool calls: every tool call reads Clever Cloud live. Metrics read tokens stay in memory only, 4 minutes at most; the environment values used to scrub log lines stay in memory for 30 seconds at most, except the old values of secret variables that `set_env_vars` or `delete_env_vars` replaced or removed: they stay in memory (never on disk) for 24 hours, per application, so earlier log lines stay scrubbed for every reader of that application, and go with a restart or when the user who made the change is deleted.

**Erasing a user.** A user disconnects the connector in their assistant and removes the application in their Clever Cloud account. A client that calls `/oauth/revoke` ends its connection at once: its selection goes, and with the user's last one the user's rows go and their token is revoked. Otherwise the server deletes their rows after 180 days without use (daily purge, which also revokes their token), or at once with `clevercloud-mcp disconnect`. Clients unused for 180 days, or never used within 24 hours of registering, are purged daily with their selections.

The database lives on your volume, so your backups hold this data until they expire.

## Website

`GET /` redirects to `--site-url`. The `site/` directory holds the Astro site of the hosted instance (landing page, privacy policy, terms), which you can adapt. Publish your own privacy policy: it must match what the server stores (see [What the server stores](#what-the-server-stores)).

Once the server runs, connect your assistant as described in [Connect Claude and ChatGPT](../README.md#1-connect-claude-and-chatgpt).
