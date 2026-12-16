# Clever Cloud MCP

> Connect ChatGPT or Claude to your Clever Cloud account. Your assistant can then tell you which applications and add-ons you run, whether an application is up, what was deployed last, what its logs say and how much CPU or memory it uses, and redeploy an application when you ask. You choose, for each connection, exactly what it can reach.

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

## 🛠️ Tools

10 tools: 9 that only read and 1 that changes something. Every id comes from a list tool: the assistant starts with `list_organisations` and works down. List tools return at most 100 entries and say when they cut the list. The application, add-on, deployment and environment tools take `response_format`: `concise` (default) or `detailed`.

| Tool                    | What it does                                                                                                                                                                                                  |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `list_organisations`    | The organisations this connection can reach, your personal space included.                                                                                                                                    |
| `list_applications`     | The applications of one organisation, with their state.                                                                                                                                                       |
| `get_application`       | One application: state, runtime, instance count, domains, last deployment and the most recent deployments.                                                                                                    |
| `list_addons`           | The add-ons (databases and other managed services) of one organisation, with provider and plan.                                                                                                               |
| `get_addon`             | One add-on: provider and plan. Never its credentials.                                                                                                                                                         |
| `list_deployments`      | The deployments of one application, newest first, with state (`OK`, `WIP`, `FAIL`) and commit (default 10, up to 100).                                                                                        |
| `list_env`              | The environment variable names of one application, with secret-looking values masked. Optionally the variables of its linked add-ons, all masked.                                                             |
| `get_logs`              | A window of the logs of one application or add-on: the last hour by default, at most 24 hours and 200 lines per call, with an optional text filter. Lines are scrubbed of masked values.                      |
| `query_metrics`         | One metric (`cpu`, `memory`, `disk`, `network_in` or `network_out`) of one application or add-on, averaged over `1h`, `6h`, `24h` or `7d`. Only when the connection allows metrics.                           |
| `redeploy_applications` | Rebuilds and restarts up to 10 applications on their current commit, optionally without the build cache. Runs at once, briefly interrupts each application, one result per item. Read-write connections only. |

## 🎛️ You choose what each connection can reach

After you sign in to Clever Cloud, and before you return to your assistant, a selection page asks what this connection may use:

- **Organisations**: all of them (including ones you join later), or only the ones you tick. Your personal space is listed first.
- **Applications and add-ons**: all of them (including ones you create later), or only the ones you tick, such as `my-api` and `pg-main`.
- **Access**: read-only, or read-write. A read-only connection never sees `redeploy_applications`, and the server refuses any change.
- **Metrics**: a switch, on by default. Off, `query_metrics` disappears and no metrics token is ever requested.

The defaults are all organisations, all resources, read-only, metrics on. The selection belongs to that one connection: connecting ChatGPT and Claude gives two independent selections. To change a selection, disconnect the connector and connect again.

The server checks the selection on every request it sends to Clever Cloud, before anything leaves. A tool that names an organisation, application or add-on outside the selection gets a refusal that says which part refused it.

## 🚫 What it cannot do

- **Show secret values.** Values of variables whose name contains `PASSWORD`, `SECRET`, `TOKEN`, `KEY`, `URI`, `URL`, `DSN`, `CERT`, `PASS`, `PWD`, `CRED`, `AUTH`, `PRIVATE`, `SALT`, `SIGN`, `WEBHOOK` or `CONN`, values shaped like credentials (`scheme://user:password@host`, `user:pass@tcp(...)`, `password=...`, PEM, JWT), and every add-on variable read `[masked]`. Masking is best effort: a secret stored under another name can still show. See [Security notes](docs/security.md#secrets).
- **Deploy chosen code.** `redeploy_applications` only rebuilds the commit an application already runs. It cannot deploy a branch, a commit or an archive.
- **Create, delete, scale or configure.** No tool creates or deletes applications or add-ons, changes scaling, sets environment variables, or touches billing, members, SSH keys or domains.
- **Run free-form queries.** Metrics come from a fixed list; logs from a bounded window.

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

## 😰 Known limits

- **Revoked access.** When you remove the application in your Clever Cloud account, the tools answer "Clever Cloud access was revoked or expired; reconnect this connector".
- **Rate limits.** Each user gets a per-minute budget of read calls and of write calls, set by the operator (defaults in [Self-hosting](docs/self-hosting.md#configuration)), and the instance shares one budget. Over a limit, the tool answers "rate limited, retry after N s".
- **Logs need the environment.** To scrub log lines, `get_logs` first reads the variables to hide. If that read fails, it returns no line rather than unscrubbed ones.
- **Metrics are early.** `query_metrics` talks to Clever Cloud's metrics stack through a route that is not yet confirmed on a real account; expect it to change.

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
