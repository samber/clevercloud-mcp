# Clever Cloud MCP

> Connect ChatGPT or Claude to your Clever Cloud account. Your assistant can then tell you which applications and add-ons you run, whether an application is up, what was deployed last, what its logs say and how much CPU or memory it uses, and change an application (redeploy, restart, scale, domains, environment variables) when you ask. You choose, for each connection, exactly what it can reach.

[![tag](https://img.shields.io/github/tag/samber/clevercloud-mcp.svg)](https://github.com/samber/clevercloud-mcp/releases)
![Go Version](https://img.shields.io/badge/Go-%3E%3D%201.26-%23007d9c)
[![GoDoc](https://godoc.org/github.com/samber/clevercloud-mcp?status.svg)](https://pkg.go.dev/github.com/samber/clevercloud-mcp)
![Build Status](https://github.com/samber/clevercloud-mcp/actions/workflows/test.yml/badge.svg)
[![Go report](https://goreportcard.com/badge/github.com/samber/clevercloud-mcp)](https://goreportcard.com/report/github.com/samber/clevercloud-mcp)
[![Coverage](https://img.shields.io/codecov/c/github/samber/clevercloud-mcp)](https://codecov.io/gh/samber/clevercloud-mcp)
[![Contributors](https://img.shields.io/github/contributors/samber/clevercloud-mcp)](https://github.com/samber/clevercloud-mcp/graphs/contributors)
[![License](https://img.shields.io/github/license/samber/clevercloud-mcp)](./LICENSE)

`clevercloud-mcp` is a **remote** [MCP](https://modelcontextprotocol.io) server. One instance serves many Clever Cloud accounts, each isolated from the others. See the [website](https://clevercloud-mcp.samber.dev) to join.

<img width="1904" height="640" alt="image" src="https://github.com/user-attachments/assets/040c50ca-033b-44b6-89e3-1b3ccb8180d4" />

Clever Cloud MCP is an independent open source project. It uses the Clever Cloud API but is not affiliated with, endorsed by, or certified by Clever Cloud. "Clever Cloud" is a trademark of its owner.

**See also:**

- [Google Contacts MCP](https://google-contacts-mcp.samber.dev): Search, create, enrich and label your Google Contacts
- [Google Meet MCP](https://google-meet-mcp.samber.dev): Ask about your Google Meet meetings: transcripts, smart notes, decisions
- [Google Search Console MCP](https://google-search-console-mcp.samber.dev): Ask why your Google traffic moved, check indexing, manage sitemaps
- [Tesla Companion MCP](https://tesla-mcp.samber.dev): Read your Tesla battery, charging, location and Powerwall data, read-only
- [Trakt MCP](https://trakt-mcp.samber.dev): Browse Trakt's catalog and manage your watchlist, history, ratings and lists
- [WhatsApp MCP](https://whatsapp-mcp.samber.dev): Read your WhatsApp chats and, when enabled, send messages through a linked device

## 🛠️ Tools

53 tools: 32 that only read, 18 that change applications, add-ons or Cellar files, and 3 that query a database. Every id comes from a list tool: the assistant starts with `list_organisations` and works down. List tools return at most 100 entries and say when they cut the list. The application, add-on, deployment and environment tools take `response_format`: `concise` (default) or `detailed`.

Tools are grouped by topic. A connection that is read-only never sees the tools that change something (redeploy, restart, stop, start, cancel, scale, rollback, domains, environment writes, create and delete, `cellar_create_buckets`, `cellar_put_object_urls`, `cellar_delete_objects`). Billing, metrics, Cellar and database tools appear only when you allow them for the connection.

**Organisations and applications**

| Tool                     | What it does                                                                                                       |
| ------------------------ | ------------------------------------------------------------------------------------------------------------------ |
| `list_organisations`     | The organisations this connection can reach, your personal space included.                                         |
| `list_applications`      | The applications of one organisation, with their state.                                                            |
| `get_application`        | One application: state, runtime, instances, domains and its latest deployments.                                    |
| `get_application_status` | Is my application healthy: state, latest deployment, running instances against the configured limits, in one call. |
| `list_instances`         | The running, starting and stopping instances of one application, with size and deployment.                         |
| `list_scalers`           | The configured scaling of one application: instance and size limits, and whether it scales on its own.             |
| `scale_applications`     | Change the instance and size limits of up to 4 applications. Scaling up costs money.                               |
| `list_ssh_access`        | The git address to push to, the deployment type and the branch of one application. Never keys.                     |
| `get_app_exposure`       | Domains, TCP and UDP redirections and exposed variables of one application, values masked.                         |
| `list_runtimes`          | The runtimes an application can be created with (Node.js, Python, Docker and so on).                               |
| `get_zone_info`          | The zones Clever Cloud runs in, optionally filtered by name.                                                       |
| `create_applications`    | Create up to 5 applications. Above 100 EUR per month it needs your explicit go-ahead.                              |
| `delete_applications`    | Delete up to 5 applications for good. Only when you allowed deletions for this connection.                         |

**Deployments and lifecycle**

| Tool                    | What it does                                                                                 |
| ----------------------- | -------------------------------------------------------------------------------------------- |
| `list_deployments`      | The deployments of one application, newest first, with state and commit.                     |
| `get_deployment`        | One deployment: state, action, commit, start time and the recorded cause.                    |
| `diff_deployments`      | Two deployments of one application compared field by field.                                  |
| `redeploy_applications` | Rebuild up to 10 applications from scratch on their current commit, without the build cache. |
| `restart_applications`  | Restart up to 10 applications now, keeping the build cache.                                  |
| `stop_applications`     | Stop up to 10 applications. They go offline until started.                                   |
| `start_applications`    | Start up to 5 stopped applications.                                                          |
| `cancel_deployments`    | Cancel up to 10 deployments still in progress.                                               |
| `rollback_applications` | Redeploy up to 10 applications at a commit you name.                                         |

**Logs and health**

| Tool                  | What it does                                                                                  |
| --------------------- | --------------------------------------------------------------------------------------------- |
| `get_logs`            | A bounded window of the logs of an application or add-on, scrubbed of masked values.          |
| `search_logs`         | A text searched in the logs of one application over a window.                                 |
| `get_deployment_logs` | What one deployment printed, oldest line first, scrubbed of masked values.                    |
| `health_report`       | Up to 10 applications of one organisation checked at once, with the ones that have a problem. |

**Domains**

| Tool             | What it does                                                                  |
| ---------------- | ----------------------------------------------------------------------------- |
| `list_domains`   | The domains routing to one application, the free default one and custom ones. |
| `add_domains`    | Attach up to 10 domains to applications. It does not change DNS.              |
| `remove_domains` | Detach up to 10 domains from applications.                                    |

**Environment variables**

| Tool                   | What it does                                                                                            |
| ---------------------- | ------------------------------------------------------------------------------------------------------- |
| `list_env`             | The environment variable names of one application, with secret-looking values masked.                   |
| `compare_environments` | The variable names of two applications compared: only in one, only in the other, in both. Never values. |
| `set_env_vars`         | Write up to 5 environment variables, replacing existing ones. Values are write-only: never returned.    |
| `delete_env_vars`      | Remove up to 5 environment variables by name.                                                           |

**Metrics**

| Tool            | What it does                                                                                                                                                                |
| --------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `list_metrics`  | The metric names of an organisation or of one application or add-on, with type and help, plus ranges, steps and example PromQL queries, when the connection allows metrics. |
| `query_metrics` | A PromQL query limited to one application or add-on, a value now or a trend of up to 7 days, over the names of `list_metrics`, when the connection allows metrics.          |

**Add-ons**

| Tool                   | What it does                                                                                         |
| ---------------------- | ---------------------------------------------------------------------------------------------------- |
| `list_addons`          | The add-ons (databases and other managed services) of one organisation, with provider and plan.      |
| `get_addon`            | One add-on: provider and plan, never its credentials.                                                |
| `list_addon_providers` | The kinds of add-on Clever Cloud can create, with their plans.                                       |
| `create_addons`        | Create up to 5 add-ons, such as a database. Above 100 EUR per month it needs your explicit go-ahead. |
| `delete_addons`        | Delete up to 5 add-ons for good, with their data. Only when you allowed deletions.                   |

**Databases: only for the engines you allow**

| Tool               | What it does                                                                                                                      |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------------- |
| `query_postgresql` | Run one SQL statement on a PostgreSQL add-on. A read runs as Clever Cloud's read-only database user, in a read-only transaction.  |
| `query_mysql`      | Run one SQL statement on a MySQL add-on. A read runs as Clever Cloud's read-only database user.                                   |
| `query_redis`      | Run one Redis command, as an array, on a Redis add-on. A read must be on a fixed list of read commands; scripts and `KEYS` never. |

Each call fetches the add-on's credentials from Clever Cloud, opens one connection, runs one statement or command and closes the connection. Nothing is pooled, cached or stored. The answer has one shape for the three engines: `columns`, `rows` as arrays, `row_count`, `rows_affected`, `truncated` and a `next_cursor` when a Redis scan continues. A read mode call (the default) never runs on the owner's credentials: if Clever Cloud's read-only user cannot be fetched or created, the call is refused. A `mode` of `write` needs the write permission of that engine and runs as the add-on's owner, so it can change or drop data.

**Cellar buckets (S3): only when the connection allows it**

| Tool                     | What it does                                                                                                                            |
| ------------------------ | --------------------------------------------------------------------------------------------------------------------------------------- |
| `cellar_list_buckets`    | The buckets of one Cellar add-on. Needs "List" on.                                                                                      |
| `cellar_list_objects`    | The files of one bucket, by prefix, one folder level at a time, with a cursor. Needs "List" on.                                         |
| `cellar_head_objects`    | Size, type, date and metadata of up to 30 files, without their content. Needs "Get" on.                                                 |
| `cellar_get_object_urls` | Presigned download links for up to 50 files, valid for a duration you choose (15 minutes by default, 24 hours at most). Needs "Get" on. |
| `cellar_create_buckets`  | Create up to 8 buckets in a Cellar add-on. A name already taken by another account fails; one the add-on owns is not an error. Needs "Put and delete" on. |
| `cellar_put_object_urls` | Presigned upload links for up to 50 files, which can overwrite a file. Needs "Put and delete" on.                                       |
| `cellar_delete_objects`  | Delete up to 8 files from Cellar buckets for good. Needs "Put and delete" on.                                                           |

Files never pass through this server. The server reads the add-on's Cellar key from Clever Cloud at each call, sends only small S3 requests (list, head, create bucket, delete), and signs download and upload links on the spot: the assistant hands them to you, and your browser or script talks to Cellar directly. A link is a bearer secret until it expires, and is never logged.

**Credits and costs: only when billing is allowed**

| Tool              | What it does                                                                                               |
| ----------------- | ---------------------------------------------------------------------------------------------------------- |
| `get_credits`     | The prepaid and free credit of up to 5 organisations.                                                      |
| `list_invoices`   | The most recent invoices of one organisation: number, status, date and totals. Never the documents.        |
| `get_consumption` | How long up to 5 applications or add-ons ran over the last days, with an estimated cost. Needs metrics on. |

The tools that change something take a list of items, run them one after the other and return one result per item. A call is not atomic: items not started in time come back in `remaining`. Each call spends at most 10 writes from your per-minute budget, which caps its items (4 to scale, 5 to start, set or delete variables, 10 for the others). Environment writes first read the application's environment, so that the old value of a replaced secret stays out of earlier logs.

## 🎛️ Fine-grained access control: you choose what each connection can reach

After you sign in to Clever Cloud, and before you return to your assistant, a selection page asks what this connection may use:

- **Organisations**: all of them (including ones you join later), or only the ones you tick. Your personal space is listed first.
- **Applications and add-ons**: all of them (including ones you create later), or only the ones you tick, such as `my-api` and `pg-main`.
- **Access**: read-only, or read-write. A read-only connection never sees a write tool, and the server refuses any change.
- **Metrics**: a switch, on by default. Off, `query_metrics` disappears and no metrics token is ever requested.
- **Credits and billing**: a switch, off by default. On, `get_credits`, `list_invoices` and `get_consumption` appear. Read-only: nothing is ever paid or changed.
- **Deletions**: a switch, off by default, offered only with read-write access. On, `delete_applications` and `delete_addons` appear. A deletion cannot be undone.
- **Cellar buckets (S3)**: three switches, all off by default. "List" shows `cellar_list_buckets` and `cellar_list_objects`; "Get" shows `cellar_head_objects` and `cellar_get_object_urls`; "Put and delete" shows `cellar_create_buckets`, `cellar_put_object_urls` and `cellar_delete_objects` and is offered only with read-write access. They apply to the Cellar add-ons inside the selection; no bucket-level selection exists.
- **Databases**: for PostgreSQL, MySQL and Redis separately, none (default), read, or read and write. Read-and-write is offered only with read-write access. The tools only reach the add-ons inside your selection.

The defaults are all organisations, all resources, read-only, metrics on, billing, deletions, Cellar and databases off. The selection belongs to that one connection: connecting ChatGPT and Claude gives two independent selections. To change a selection, disconnect the connector and connect again.

The server checks the selection on every request it sends to Clever Cloud, before anything leaves. A tool that names an organisation, application or add-on outside the selection gets a refusal that says which part refused it.

## 🚫 What it cannot do

- **Show secret values.** Values of variables whose name contains `PASSWORD`, `SECRET`, `TOKEN`, `KEY`, `URI`, `URL`, `DSN`, `CERT`, `PASS`, `PWD`, `CRED`, `AUTH`, `PRIVATE`, `SALT`, `SIGN`, `WEBHOOK` or `CONN`, values shaped like credentials (`scheme://user:password@host`, `user:pass@tcp(...)`, `password=...`, PEM, JWT), and every add-on variable read `[masked]`. Masking is best effort: a secret stored under another name can still show. See [Security notes](docs/security.md#secrets).
- **Spend without your say.** Creating an application or add-on, or scaling an application up, costs money. The server estimates the monthly cost from Clever Cloud's public prices and refuses above 100 EUR per month unless the assistant passes the amount you agreed to (for a scale, only when the new limits cost more than the current ones). The tool descriptions tell the assistant to ask you first. An unknown price refuses too. The estimate is not a bill.
- **Delete by surprise.** Deletions are off unless you tick them, and each call names the items it deletes.
- **Sensitive actions.** No tool updates billing, members or SSH keys, and none pays an invoice.
- **Read back a variable value.** `set_env_vars` writes a value and never returns it; its arguments are never logged. A variable written under a plain name (one without a secret-looking fragment) is not scrubbed from later logs. A secret that `set_env_vars` replaces or `delete_env_vars` removes stays scrubbed from earlier log lines for 24 hours (for everyone who reads that application's logs), in memory only.
- **Run free-form queries on logs.** Logs come from a bounded window. Metrics take a PromQL query pinned to one resource. A database query runs only if you allowed that engine for the connection.

## 🚀 Getting started

### 1. Connect Claude and ChatGPT

The connector URL of the hosted instance is `https://mcp.clevercloud-mcp.samber.dev/mcp` (or your own base URL followed by `/mcp`).

**Claude** (claude.ai, Desktop, mobile):

1. Open **Settings > Connectors**, choose **Add custom connector**, paste the URL. Leave the OAuth client id and secret empty.
2. Click **Connect** and approve on the consent page. Sign in to Clever Cloud and allow the application, then choose what the connection can reach on the selection page.
3. Enable the connector in a conversation: "Which applications do I run on Clever Cloud?".

On Team and Enterprise plans, an owner may have to add the connector first.

**ChatGPT:**

1. Turn on developer mode in **Settings** (under **Apps & Connectors > Advanced settings** or **Plugins**, depending on your version).
2. Choose **Create app**, paste the URL, select OAuth, save, then sign in as above.

Available plans change often: check OpenAI's documentation before you start.

### 2. Example prompts

- "Is my-api running? What was deployed last, and did it succeed?"
- "Read the last hour of logs of my-api and tell me why it crashes."
- "Which environment variables does my-api have? Is `DATABASE_URL` set?"
- "How much CPU has pg-main used over the last 24 hours?"
- "Redeploy my-api without the build cache."
- "Which of my applications have a problem right now?"
- "Search the logs of my-api and web-front for `timeout`."

## 😰 Known limits

- **Logs need the environment.** To scrub log lines, `get_logs` first reads the variables to hide. If that read fails, it returns no line rather than unscrubbed ones.
- L**ogs are redacted to hide secrets.** Environment variables not named after a list of known keywords (`PASSWORD`, `SECRET`, `TOKEN`...) might not be scrubbed.

## 👮 Security

The selection model, the masking rules and their limits, token encryption, OAuth 2.1 and rate limits are described in [Security notes](docs/security.md).

## 🏃 Self-hosting

A hosted instance is available at `https://mcp.clevercloud-mcp.samber.dev/mcp`.

You can also run your own: it is a single Go binary with one SQLite file and an OAuth consumer you register in the Clever Cloud console. See [Self-hosting](docs/self-hosting.md).

## 🤝 Contributing

- Fork the [project](https://github.com/samber/clevercloud-mcp)
- Fix [open issues](https://github.com/samber/clevercloud-mcp/issues) or request new features

Don't hesitate ;)

```bash
# Install some dev dependencies
make tools

# Gates to pass before a commit
gofmt -l .
go vet ./...
make lint
make test

# Regenerate the Clever Cloud client after editing internal/clever/endpoints.txt
make generate
```

## 👤 Contributors

![Contributors](https://contrib.rocks/image?repo=samber/clevercloud-mcp)

## 💫 Show your support

Give a ⭐️ if this project helped you!

[![GitHub Sponsors](https://img.shields.io/github/sponsors/samber?style=for-the-badge)](https://github.com/sponsors/samber)

## 📝 License

Copyright © 2026 [Samuel Berthe](https://github.com/samber).

This project is [MIT](./LICENSE) licensed.
