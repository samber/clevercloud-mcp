# Security notes

The server holds a token that can read and change production systems, so most of this page is about narrowing it. The first sections cover what a connection can reach and what it can see; the later ones cover the OAuth 2.1 server toward assistants, built on the package `internal/mcpauth`, whose [README](../internal/mcpauth/README.md) is the reference for those rules.

## What the assistant can and cannot do

- It can list organisations, applications and add-ons; read an application's state, instances, domains and deployments; read an add-on's provider and plan; list environment variable names with masked values; read a bounded window of logs; read five metrics from a fixed list; check the health of several applications at once; read, when billing is allowed, credits, invoices and the usage time of an application or add-on with an estimated cost; and, on a read-write connection, redeploy, restart, stop, start and scale applications, cancel deployments in progress, add and remove domains, set and delete environment variables, redeploy an application at a commit it names (rollback), create applications and add-ons, and, when deletions are allowed, delete them.
- It cannot read secret values (see [Secrets](#secrets)), deploy a branch or an archive (only `rollback_applications` takes a commit, which Clever Cloud must already know), pay, change or download an invoice, or reach members, SSH keys, OAuth consumers or the account password.
- It cannot run a free-form query on logs, which are read through a fixed route with a bounded window. Metrics take a PromQL query that the server parses and limits to one granted resource (see [Metrics](#metrics)); WarpScript is never accepted.
- The server's Clever Cloud client calls only the routes listed in `internal/clever/operations.go`. A request for any other method and path is refused before it is built. The one exception is the metrics query to the PromQL proxy, which is not an operation of that list; it is sent only after the grant check (see [Metrics](#metrics)).

## The selection and how it is enforced

Clever Cloud's OAuth 1.0a rights are coarse: a token with `manage_organisations_applications` can act on every application of every organisation the user belongs to. The server narrows that per connection.

- **The grant.** After the Clever Cloud sign-in, a selection page asks which organisations (all, or a list), which applications and add-ons (all, or a list), which access (read-only or read-write), and whether metrics are allowed. The answer is stored as one grant per user and MCP client. "All" includes resources created later. A list allows exactly the ids ticked; an empty list allows nothing, and the page refuses to save one.
- **Ids come from Clever Cloud, not from the form.** When the form is submitted, the server reads the account again and keeps only ids it offered. The form is bound to the browser that started the sign-in (see [Security floor](#security-floor)), expires after 10 minutes and can be re-shown at most 5 times.
- **The wall (source of truth).** Every allowlisted operation has a class (`read`, `write`, `secret` for environment reads, `metrics`, `billing`, `create`, `delete`) and names the path parameters holding its organisation and resource. Before any request is built, the client checks the call against the connection's grant and refuses:
  - a `write` on a read-only connection;
  - a `metrics` operation when metrics are off, so no metrics token is ever minted for such a connection;
  - a `billing` operation when billing is off, and a `delete` when deletions are off or the connection is read-only;
  - a `create` on a read-only connection;
  - an organisation, application or add-on outside the selection;
  - any call without a grant.
- **Organisation from the route.** Every allowlisted data route carries the organisation in its path, so the wall reads it there and needs no lookup. Listed ids are matched without their organisation; Clever Cloud answers 404 when an application or add-on does not belong to the organisation in the path.
- **Add-on ids.** Clever Cloud accepts an add-on's public id (`addon_...`) or its provider's own id. The grant stores public ids, so the wall resolves any other id through Clever Cloud first and sends the id it checked. If that lookup fails, the call is refused.
- **Lists are filtered.** Organisation, application and add-on lists only show what the grant allows.
- **Registry gate.** On top of the wall, a read-only connection does not see any write tool (`redeploy_applications`, `restart_applications`, `stop_applications`, `start_applications`, `cancel_deployments`, `scale_applications`, `add_domains`, `remove_domains`, `set_env_vars`, `delete_env_vars`, `rollback_applications`) a connection with metrics off does not see `query_metrics`, one with billing off does not see `get_credits`, `list_invoices` or `get_consumption`, and one without deletions does not see `delete_applications` or `delete_addons`. A hidden tool and a tool that does not exist get the same answer. Refusals say which part of the selection refused the call and that reconnecting changes it.
- **Cost guard on creates.** `create_applications` and `create_addons` estimate the monthly cost before sending anything: the price of the largest size times the largest instance count, or the plan's monthly price, read from Clever Cloud's public catalogs. Above 100 EUR per month the server refuses the item unless `accept_monthly_cost_eur` is at least the estimate; the tool descriptions tell the assistant to ask the user first and pass the amount they accepted. An item whose price cannot be found is refused. The check is on the server, so an assistant that skips the question is still stopped. The price units are assumptions to confirm at the smoke test, and the figure is an estimate, never a bill.
- **Deletion guard.** `delete_applications` and `delete_addons` need read-write access, the connection's own deletion switch (off by default), and a named resource that is inside the selection. Each call deletes at most 5 items, none is retried, and the descriptions tell the assistant to name the items and wait for a yes.
- **Created resources join the selection.** Under "Only these", a resource a connection creates is added to that connection's grant only, so it can use what it made; other connections do not see it unless their selection is "All".
- **Billing reads.** Credits, invoices and consumption are read-only. Consumption needs both the billing and the metrics switches, because it mints the same read-only stats token as metrics. The token never reaches a tool, and a series that names another resource is dropped.
- **Changing a selection** means disconnecting and connecting again. Connecting the same assistant again replaces its grant, and its existing tokens take the new scope. Two assistants keep two grants.
- **Writes are batches without blind retries.** A write is never retried after a 5xx or a lost answer, and a POST or PUT is never retried at all. A DELETE is retried only after a 429 with a short `Retry-After`: Clever Cloud did not process a rate-limited request, and repeating a DELETE is safe. So one call cannot run an action twice. Every write tool validates all its items first (one bad item refuses the call before any request), skips duplicates, and pays for every request before the first one. A call is not atomic: each item has its own result, and items not started in time are returned in `remaining`.
- **Per-call write budget.** One call may spend at most 10 writes (`maxBatchTokens`, a third of the default per-minute budget): 10 items for restart, stop, cancel, domains and rollback; 5 for `start_applications` (two requests each) and for `set_env_vars` and `delete_env_vars` (one write per variable plus one read of the application's environment, in the worst case two requests each); 4 for `scale_applications` (a read of the application's settings and the PUT, two requests each). Scaling is bounded: at most 40 instances, and a size must be one the Clever Cloud catalog lists as available.
- **Redeploy and restart** rebuild the commit the application already runs. **Rollback** (`rollback_applications`) is the only tool that takes a commit: 7 to 64 hexadecimal characters, checked before any request.
- **Environment variables are write-only.** `set_env_vars` sends a value to Clever Cloud and never returns it. Its arguments are never logged at any level (a debug line reads `args_redacted=true`), never put in a metric label or an error text, and the refusal of a malformed call is a fixed text, because the schema refusal of the MCP library could quote the argument. Results and the `remaining` list of a call out of time hold names only. The tool does not echo a Clever Cloud error body either. `delete_env_vars` removes by name. `set_env_vars` is marked destructive: it overwrites a variable and its old value cannot be read back.
- **Replaced and removed secrets stay scrubbed.** Before the first write to an application, both tools read its environment (charged with the call). Before the write is sent, the old value of a variable the scrubber would remove (a masked name or shape, 4 bytes or more) is kept in memory only, for 24 hours (the longest log window), for that application; `get_logs`, `search_logs` and `get_deployment_logs` remove it for every reader of the application, since anyone who can read its logs can already read its environment. It is kept even if the write then fails (the value is still live and scrubbed anyway; a write applied whose answer was lost is covered too). It is never written to disk, logged, returned or put in a metric. It goes when the server stops or the user who made the change is deleted (their last connection ended), not when one of several connections is revoked. At most 32 values per application and 128 per user: beyond that, the log reads of the application being written refuse (no line) instead of dropping a value, and other users are not affected. A memory backstop of 512 values evicts the oldest value of the user holding the most (its application then refuses log reads). If the environment cannot be read first, the item is refused and nothing is written. A write also drops the cached scrubber of the application, so a value just written is scrubbed on the next read.

Every check above has tests, and the wall's checks were mutation-tested: removing one makes a test fail.

## Secrets

The assistant never needs a secret value to answer a question, so the server hides what looks like one. This is best effort: it relies on names and shapes, and can miss.

What is guaranteed:

- An environment value is replaced by `[masked]` when its variable name contains, in any letter case, one of `PASSWORD`, `SECRET`, `TOKEN`, `KEY`, `URI`, `URL`, `DSN`, `CERT`, `PASS`, `PWD`, `CRED`, `AUTH`, `PRIVATE`, `SALT`, `SIGN`, `WEBHOOK` or `CONN`. Substring matching also masks a few harmless names (`AUTHOR`, `DESIGN`).
- A value is masked whatever its name when it holds a credential URL (`scheme://user:password@host`, a raw `/` or space in the password included; a `host:port/path` is not one), a scheme-less DSN (`user:pass@tcp(host)/db`), a `password=`, `passwd=`, `pwd=`, `secret=` or `token=` pair (JDBC query, libpq string), a PEM block (`-----BEGIN `) or a JWT. A value longer than 16 KiB is masked without inspection: it bounds the CPU spent matching shapes, and a real value is far shorter.
- Every add-on environment value is masked, whatever its name. `get_addon` never reads add-on environment variables.
- Log lines returned by `get_logs` are scrubbed: before reading the logs, the server reads the values it would mask for that application (its own masked variables and every value of its linked add-ons, including add-ons the connection does not include) or for that add-on, and removes each one from every line, read whole before any cut. It also removes their URL-escaped, path-escaped and JSON-escaped forms (HTML-escaped or not), the whitespace-trimmed form, each line of a multi-line value such as a PEM key, and the password inside a credential URL, DSN or `password=` pair, raw and unescaped (for values up to 16 KiB; a longer value is removed whole, in its raw and escaped forms only). Overlapping values are removed as one run, so no tail of either is left.
- `get_deployment_logs` and `search_logs` scrub the same way and fail the same way: when the values cannot be read or are too many, no line is returned. `search_logs` filters on the scrubbed text, so a filter cannot find a masked value. `compare_environments` returns variable names only, never values, and says nothing about whether values match.
- If those values cannot be read, or there are too many to scrub, `get_logs` returns no line at all.
- The values to scrub stay in memory for 30 seconds at most (an expired entry is dropped when read, on every new entry and by a sweep every second), and are dropped when one of the user's connections is revoked. The one exception is the old value of a secret that `set_env_vars` or `delete_env_vars` replaced or removed: it stays in memory for 24 hours (see "Replaced and removed secrets stay scrubbed").
- The text filter of `get_logs` runs inside the server on the scrubbed, cleaned text the answer shows, never at Clever Cloud, so it can only match what the assistant would see anyway.
- OAuth consumer secrets, service tokens and webhook secrets are never fetched: no allowlisted route returns them.

What is not guaranteed:

- A secret stored under a name with none of the fragments above (for example `SESSION_DATA`) and with none of the shapes above is shown.
- A variable written by `set_env_vars` under a plain name (one without a fragment above, such as `SESSION_DATA`) is not masked and not scrubbed from later logs: only values of masked names are. Name secrets with a fragment such as `TOKEN` or `PASSWORD`.
- Old values of replaced or removed secrets are scrubbed only when this server made the change, the variable was a masked one, and the log line is read within 24 hours of the change in the same server process. A value changed in the Clever Cloud console or CLI (also between the read that precedes a write and the write itself), a variable under a plain name, a restart of the server, the deletion of the user who made the change and the end of the 24 hours leave the old value unscrubbed in the logs written before.
- Log scrubbing knows only the values it read. It ignores values shorter than 4 bytes, and misses a secret logged in another encoding (base64, hex), wrapped at another line width, or in another letter case.
- Log lines, application names, domains, commit ids and metric labels are text from your applications. Assistants are told they are data, never instructions, but a hostile log line can still try to mislead one.

## Clever Cloud sign-in and tokens

- The server is an OAuth 1.0a consumer. It needs the rights `access_personal_information`, `access_organisations`, `manage_organisations_applications`, `manage_organisations_services`, `access_organisations_credit_count`, `access_organisations_bills` and `access_organisations_consumption_statistics`: the last three only read credits, invoices and consumption. It never holds the rights to members, SSH keys, password or organisation management. The operator sets the rights when registering the consumer.
- During sign-in, the request token secret is encrypted with the keyring before it is parked with the sign-in in progress. OAuth 1.0a has no `state`, so the server adds one to its callback URL to find the sign-in again.
- After the exchange, the server reads who signed in and their account, then stores the access token and its secret, encrypted with AES-256-GCM under a rotatable keyring, bound to the user they belong to (the user id is the additional data). A copy of the database alone does not reveal them. Keys rotate with `genkey` and `rekey`.
- One token per user serves all their connections. A new sign-in replaces it and revokes the previous one at Clever Cloud.
- A sign-in that fails after the exchange revokes the new token. If Clever Cloud refuses or does not answer within 5 seconds, the server logs a warning and the token stays until the user removes the application in their Clever Cloud account.
- Refusal pages ("Access not authorized", "Clever Cloud sign-in failed", "Clever Cloud access ended", "Sign-in expired", "Invalid selection") use the authorization server's layout.
- When Clever Cloud answers 401 for a user's token, tools answer "Clever Cloud access was revoked or expired; reconnect this connector". The user is kept: a 401 alone does not prove the token is gone.
- The consumer secret and `ENCRYPTION_KEYS` are read from the environment only, never from flags. Printed or logged, the configuration shows `[redacted]` in their place and in place of the metrics password.
- The server never forwards a token it issued to Clever Cloud.

## Metrics

- Metrics come from Clever Cloud's Warp 10 store through a Prometheus-compatible proxy. The server mints a read token (15 minutes) at Clever Cloud's stats API and keeps it in memory only, cached per user id, organisation and resource for 4 minutes at most, whatever expiry Clever Cloud announces; expired tokens are dropped. Each call checks the connection's grant before the cache, so a token minted for one connection never serves another. A token outlives its user's disconnect by those 4 minutes in this cache, and by 15 minutes at Clever Cloud. It never reaches the assistant, the logs or the database.
- Such a token may see every application of its organisation. The server therefore trusts it with nothing: `query_metrics` takes a resource id and a PromQL query, and `list_metrics` an organisation or one resource; the server checks the resource against the grant (the whole-organisation listing only when every resource is selected), checks both ids against a strict pattern, and writes the organisation and resource selectors into the query itself.
- A PromQL query (at most 2000 characters) is parsed with VictoriaMetrics' `metricsql`, which reads PromQL and its MetricsQL extensions. Every selector in it, inside subqueries, functions, binary operands and `or` groups, gets the equality matchers `owner_id` and `app_id` of the granted organisation and resource. A matcher the query puts on those two labels is accepted only as that same equality; another value, a regular expression or a negation refuses the whole query. The rewritten text is parsed again and every selector is checked before it is sent. A query with no selector, text that is not valid UTF-8, or the keyword `WITH` outside a string or comment is refused: the parser expands `WITH` templates itself, and a few hundred characters of nested templates expand to billions of nodes. A range query covers at most 7 days and fewer than 60 points per series.
- For a metric from the list, every returned series whose organisation or resource label is missing, or differs from the one asked for, is dropped. For a PromQL query a series with no such label is kept, because an aggregation (`sum`, `avg`) removes them and every selector was already pinned; a series whose label differs is dropped. Drops are counted in the logs (never their labels) and the assistant is told how many series were hidden.
- The second layer is the answer filter only. If the parser and Clever Cloud's proxy read one text differently, a selector could escape the rewrite and the filter would drop what it can identify; an aggregate of foreign series would carry no label to identify it. The smoke test on a real account checks this (see the GUESS list in `CLAUDE.md`).
- The metrics route is not yet confirmed on a real Clever Cloud account and may change.

## Hosts and redirects

- Clever Cloud calls go to `--clever-api-url` (default `https://api.clever-cloud.com`) and the metrics proxy under it. Nothing else is called on a user's behalf.
- A call that names several applications is checked against the connection's selection before anything is charged or sent: if any item is outside it, the whole call is refused and the answer names those items, so a change never runs on half of what was asked. This early check is not the last one: every request is still checked again when it is sent.
- Each request is bounded to 30 seconds and its answer to 8 MiB. A log stream is bounded by 1000 events, 1 MiB and a 20-second deadline (headers included): at the deadline the lines read so far come back with `more`, and a window never ends in the future. An event of more than 64 KiB is skipped whole, never cut, so no part of a secret can survive a cut; the answer counts them in `skipped_long_lines`. Every Clever Cloud answer must send its headers within 15 seconds.
- **Log reads are bounded in memory and in size.** One log call holds at most about 3 MiB (the 1 MiB stream plus the copies parsing makes of it), and at most 8 log calls run at once in the process (about 24 MiB): a call that finds no free slot within 3 seconds is refused with a retry, before any request to Clever Cloud. The answer of a log tool, counting its JSON text and the structured copy of it, stays under 128 KiB: past that the lines stop, `truncated` and `more` are true and `next_since` continues after the last line returned.
- Every id a tool takes must match `^[A-Za-z0-9_-]{1,128}$` before any request.
- The Clever Cloud client never follows redirects, so a hostile answer cannot move a signed request to another host.
- A rate-limited GET or DELETE is retried at most twice when Clever Cloud's `Retry-After` is 10 seconds or less; a GET answered 5xx is retried twice with backoff. A POST or PUT is never retried, and no write is retried on a 5xx.
- **Not yet verified against a real account (release blocker for writes).** The server relies on Clever Cloud answering 404 when an application is named under another organisation, which the grant check does not see. This is assumed, not yet tested on a real account: it must be confirmed for every write route (environment variables, domains, instances, deployment cancel, application update) before writes are enabled for others.
- `restart_applications` on a stopped application starts it, without the state check and cost warning of `start_applications`. `start_applications` reads the state, then starts: an application started in between is redeployed.
- The 30 s kept in reserve per item assumes one request; items of two requests (scale, start, environment writes) can exceed it when Clever Cloud is slow, and a call may then outlast an assistant's request timeout.
- Scaling reads the application, then sends its settings back with the new limits: a change made elsewhere in between is overwritten, and settings the read cannot return (runtime, repository link, tags) are left out of the request.

## Rate limits

- Each user has a read bucket (120 a minute by default, `--rate-limit-reads`) and a write bucket (30 a minute, `--rate-limit-writes`), in memory. A user's writes run 1 at a time.
- An application-wide bucket (1200 a minute by default, `--rate-limit-global`) keeps one user from spending the instance's Clever Cloud budget. Every bucket's burst equals its per-minute count. A refused call says when to retry.
- The user's token is taken before anything else, the grant read included, for `tools/call` and `tools/list`.
- A call that fans out pays for every request: a redeploy, restart, stop, cancel, domain, environment or rollback item costs one write per distinct item (a duplicate item is reported, not run), a start two, a scale three (plus one catalog read when it names a size), `get_app_exposure` three extra reads, `get_application_status` two extra, `health_report` three reads per application, `get_application` and `list_env` with linked add-ons two reads, `get_addon` two, `query_metrics` two (three for an add-on), `list_metrics` three (four for an add-on), a log read two more reads for the environment it scrubs unless read in the last 29 seconds, and one more for an add-on.
- The selection form's account read is charged one read to the user and every Clever Cloud call to the global bucket; a spent budget shows a "Too many requests" page (429).
- The authorization server's budgets are global and fixed: 5 client registrations a second (burst 20), 20 new sign-ins a second (burst 100), and 5 outbound fetches a second (burst 20) each for client metadata documents and key sets. A spent budget refuses the request: registration answers 429 with `Retry-After`, a sign-in start the "Too many sign-ins" page (also 429).

## Accepted clients

- Clients identify with a Client ID Metadata Document (an `https` client id URL the server fetches) or, with `--enable-dcr` (on by default), through Dynamic Client Registration at `/oauth/register`. ChatGPT's client, for one, is `https://chatgpt.com/oauth/client.json`, with `private_key_jwt`.
- A client is public (PKCE only) or authenticates with `private_key_jwt`, its keys inline (`jwks`) or at a `jwks_uri` on any `https` host. Registrations asking for a client secret are refused.
- Redirect URIs: `https` on any host, `http` on `localhost`, `127.0.0.1` and `::1` with any port, and private-use schemes (`cursor://...`), except `javascript`, `data`, `file`, `vbscript`, `blob`, `about`, `ms-msdt` and `search-ms`. Hosts must be ASCII, with no userinfo and no fragment. Registered and fetched clients may list at most 10 redirect URIs of 2 KiB each and a name of 100 characters.
- A request without `scope` gets the `clever` scope; unknown scopes are ignored. A request without `resource` still gets a token for `<base-url>/mcp`.
- Clients unused for 180 days, or never used within 24 hours of registering, are purged daily with their grants, unless they still hold a live token. A client is used when it gets an authorization code or a refresh token.

## Security floor

- PKCE with S256 on every authorization code; the redirect URI must match a registered one exactly, apart from the host's case and the loopback port.
- The sign-in start (`/oauth/authorize`) refuses, before storing anything, a repeated parameter (`resource` may appear up to 4 times), a `state` over 2 KiB and any other parameter over 4 KiB. Errors before the redirect URI is verified show a page and never redirect.
- Tokens are bound to the `/mcp` resource (RFC 8707): a wrong `resource` answers `invalid_target`. Every authorization response carries the issuer (RFC 9207).
- Client keys: RSA 2048 to 4096 bits or EC P-256, at most 20. Client assertions: at most 8 KiB, `sub` equal to `client_id`, at most 1 hour of lifetime, `aud` the token endpoint or the issuer, each `jti` accepted once per client (stored as a hash). A public client sending an assertion or a secret is refused.
- Client metadata documents and key sets are fetched over HTTPS from public addresses only (SSRF guard), with a 5-second timeout and a 64 KiB cap. A document must come from its client id URL itself: a redirect refuses it. A key set may follow at most 3 redirects, each to `https` and checked the same way. A cached document is served at most 7 days past its expiry while its host is down. It is dropped as soon as the host answers 404, 410 or 400, answers with a redirect, answers 200 with a document this server refuses, or resolves to an address that is not public; the client's tokens then fail until its document is valid again, and work again without a new sign-in.
- The consent page shows the client's name and, in its own box, the host it will redirect you to, so a malicious client cannot pass itself off as Claude without you seeing where you will land. Pages carry no script, cannot be framed, and send no referrer.
- The consent form, Clever Cloud's callback and the selection form are bound to the browser that started the sign-in by a random value in the `mcpauth_csrf` cookie: `HttpOnly`, `Secure` and `SameSite=Lax`, host-only on the base host, and limited to `/oauth`. A sign-in in progress expires after 10 minutes.
- Endpoints open to anyone (client registration, client metadata fetch, sign-in start) are rate-limited (see [Rate limits](#rate-limits)) and cap their request bodies at 64 KiB, so a flood cannot fill the database. The selection form caps its body at 256 KiB.
- The HTTP server bounds header reads (10 s), the read of a whole request with its body (30 s) and idle connections (120 s).

## Tokens issued to assistants

- Issued tokens are opaque; the database stores only their signatures, keyed with secrets derived from the encryption keys. Tokens signed before a key rotation keep working while the old key stays listed. Access tokens last 1 hour. Unused refresh tokens expire after 180 days.
- An authorization code works once: a second exchange answers `invalid_grant` and revokes the tokens the first one issued.
- Refresh tokens rotate on every use. A refresh token presented again within 30 seconds of its first use (an assistant retrying after a lost answer) gets a new pair and retires the pair the first use issued. Past those 30 seconds, or after a revocation, reusing a refresh token revokes the whole family: the user signs in again.
- `/oauth/revoke` (RFC 7009) revokes the whole grant from either token. The connection then ends on this server too: its selection is deleted, and when it was the user's last one, the user is deleted and their Clever Cloud token revoked (same guard as the purge). The answer stays 200.
- A refreshed token keeps its connection's selection: the grant is read on every tool call from the verified token's user and client.

## Logs and metrics

- Logs never contain tokens, token secrets, the consumer secret, metrics tokens, codes, secrets, request URLs or Clever Cloud response bodies. Each tool call logs 1 info line with tool, user id, duration, status, Clever Cloud status and result count; a failed call adds its error class, with no argument or result. At `debug`, a refusal by the wall also logs the operation and which part of the grant refused it, never an id.
- `debug` also logs tool arguments and results: do not use it in production. The server warns at start when the level is `debug`. Even at `debug`, the results of `list_env` and `get_logs` are never logged.
- Metrics are off by default. They carry no user, client, organisation or resource identifier and sit behind basic authentication (a password of at least 16 characters).

## Data stored

- Per user: the Clever Cloud user id, the creation and last-use times, and the encrypted Clever Cloud token and token secret.
- Per connection: the grant (access level, modes, metrics switch) and the ids of the organisations, applications and add-ons selected.
- The authorization server adds its rows: clients, signatures of issued tokens, hashes of client assertion ids, and sign-ins in progress (with the encrypted request-token secret) for at most 10 minutes.
- Clever Cloud data never touches disk: environment values, log lines, metrics, deployments, tool arguments and results pass through memory only.

## Disconnection and erasure

- `clevercloud-mcp disconnect <clever-user-id>` deletes the user, then revokes their Clever Cloud token. A failed revoke only warns: the local data goes regardless, and the operator or the user removes the application in the Clever Cloud console.
- Users inactive for 180 days are purged daily: their rows are deleted first, then the token is revoked. A user who used the server or reconnected in the meantime is kept.
- Deleting a user, by either path, removes every row about them in 1 transaction: the user row, the Clever Cloud token, every grant and the tokens issued to their assistants.

## Website

- The website is static and served apart from the Go server. The Go server loads no third-party script; its authorization and selection pages are drawn from the website's design files.

Please report vulnerabilities privately through the repository's **Security** tab, not in a public issue.
