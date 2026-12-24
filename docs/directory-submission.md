# Directory submissions

The hosted instance is listed in two directories under the name **Clever Cloud MCP**. Its MCP endpoint is `https://mcp.clevercloud-mcp.samber.dev/mcp`.

- Claude: Connectors Directory, submitted at [claude.ai/directory/manage](https://claude.ai/directory/manage) as an **MCP connector**, plus a plugin bundle (`plugin/claude/`).
- ChatGPT and Codex: Plugins Directory, submitted at [platform.openai.com/plugins](https://platform.openai.com/plugins) as a ZIP package (`plugin/openai/`).

Both submissions happen in the vendors' portals. This repository holds what the portals ask for. The project is unofficial and not affiliated with Clever Cloud.

## Hosts

| Host                             | Serves                                                                                |
| -------------------------------- | ------------------------------------------------------------------------------------- |
| `mcp.clevercloud-mcp.samber.dev` | `--base-url`: MCP endpoint, OAuth server, Clever Cloud callback.                      |
| `clevercloud-mcp.samber.dev`     | `--site-url`: website, privacy policy, terms. `GET /` on the MCP host redirects here. |

Both hosts sit under `clevercloud-mcp.samber.dev`, a placeholder until the owner confirms the production hostname (blocker 6). The OpenAI MCP URL cannot change after submission.

## What the repository already provides

| Requirement                                                                | Where                                                                                                                                                                                                  |
| -------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Remote HTTPS Streamable HTTP endpoint                                      | `POST /mcp`                                                                                                                                                                                            |
| OAuth 2.1 with PKCE, DCR and CIMD; client auth `none` or `private_key_jwt` | `internal/mcpauth` (see its README), Clever Cloud sign-in in `internal/cleverauth`                                                                                                                     |
| `title` on every tool                                                      | `internal/tools/registry.go`                                                                                                                                                                           |
| `readOnlyHint`, `destructiveHint`, `openWorldHint`                         | `internal/tools/registry.go`, pinned by `TestToolAnnotations`                                                                                                                                          |
| Privacy policy, terms, support contact                                     | `site/src/pages/privacy.astro`, `terms.astro`; the package's `supportURL` is the GitHub issues page                                                                                                    |
| OpenAI domain verification                                                 | `--openai-apps-challenge`, served at `/.well-known/openai-apps-challenge`                                                                                                                              |
| OpenAI plugin package                                                      | `plugin/openai/`, built by `make plugin-openai`; pinned by `TestOpenAIPluginPackage`, `TestOpenAIPluginIconMatchesSiteIcon`, `TestOpenAIPluginHasNoReviewerSecrets`, `TestOpenAIPluginReviewTestCases` |
| Claude plugin bundle                                                       | `plugin/claude/`, built by `make plugin-claude`; pinned by `TestClaudePluginPackage`                                                                                                                   |

The server exposes 53 tools: `list_organisations`, `list_applications`, `get_application`, `get_application_status`, `list_instances`, `list_scalers`, `list_domains`, `get_app_exposure`, `list_ssh_access`, `list_addons`, `get_addon`, `list_addon_providers`, `get_zone_info`, `list_deployments`, `get_deployment`, `diff_deployments`, `get_deployment_logs`, `get_logs`, `search_logs`, `list_env`, `compare_environments`, `health_report`, `list_metrics`, `query_metrics`, `redeploy_applications`, `restart_applications`, `stop_applications`, `start_applications`, `cancel_deployments`, `scale_applications`, `add_domains`, `remove_domains`, `set_env_vars`, `delete_env_vars`, `rollback_applications`, `list_runtimes`, `get_credits`, `list_invoices`, `get_consumption`, `create_applications`, `create_addons`, `delete_applications`, `delete_addons`, `cellar_list_buckets`, `cellar_create_buckets`, `cellar_list_objects`, `cellar_head_objects`, `cellar_get_object_urls`, `cellar_put_object_urls`, `cellar_delete_objects`, `query_postgresql`, `query_mysql`, `query_redis`. The 3 database tools are listed only when the user allowed that engine on the selection page, and their write mode needs read-write access. Each tool's `Access` in `internal/tools/registry.go` sets its hints; the 18 write tools (`cellar_create_buckets`, `cellar_put_object_urls`, `cellar_delete_objects`, `create_applications`, `create_addons`, `delete_applications`, `delete_addons`, `redeploy_applications`, `restart_applications`, `stop_applications`, `start_applications`, `cancel_deployments`, `scale_applications`, `add_domains`, `remove_domains`, `set_env_vars`, `delete_env_vars`, `rollback_applications`) change something, and a connection with read-only access never lists them. `redeploy_applications`, `restart_applications`, `stop_applications`, `cancel_deployments`, `remove_domains`, `set_env_vars` (it overwrites a variable and loses its old value), `delete_env_vars`, `rollback_applications`, `delete_applications`, `delete_addons`, `cellar_put_object_urls` (a link can overwrite a file), `cellar_delete_objects`, `query_postgresql`, `query_mysql` and `query_redis` (a write mode call can change or drop data) are marked destructive; `start_applications`, `scale_applications`, `add_domains`, `create_applications`, `create_addons` and `cellar_create_buckets` are writes without that hint (creates carry a server-side cost guard of 100 EUR per month).

## What the owner provides

1. **Clever Cloud OAuth consumer.** Register the consumer in the Clever Cloud console with exactly the seven rights in `cleverauth.RequiredRights`: `access_personal_information`, `access_organisations`, `manage_organisations_applications`, `manage_organisations_services`, `access_organisations_credit_count`, `access_organisations_bills` and `access_organisations_consumption_statistics`. See [self-hosting](self-hosting.md). The consumer must be usable by accounts other than its owner.
2. **Reviewer account.** A dedicated Clever Cloud account that owns a sample organisation with one small application and one add-on, with no MFA prompt, SMS code or private network. The sample data must be disposable: the review redeploys the application. Enter its sign-in only in the portals (Claude: review details; OpenAI: dashboard), never in this repository or the ZIPs.
3. **Demo video.** OpenAI asks for a recording URL that shows the five positive cases below. The package carries no `demo_recording_url`: the owner supplies the URL in the dashboard.
4. **Privacy and terms URLs.** `https://clevercloud-mcp.samber.dev/privacy` and `/terms`, served by the site.
5. **Support URL.** `https://github.com/samber/clevercloud-mcp/issues`; contact `hello@samuel-berthe.fr`.
6. **Public hostname.** Confirm the placeholder hosts above, then update `plugin/openai/.mcp.json`, `plugin/claude/.mcp.json`, `plugin/claude/.claude-plugin/plugin.json`, the OpenAI manifest URLs and the site.
7. **Identity.** OpenAI requires a verified individual or business identity under the exact name it publishes. The package says `Samuel Berthe`.

## Known open items

- **Category.** `category` in the OpenAI manifest is carried over from the previous project's package; check it against the portal's accepted categories. `brandColor` and `brandColorDark` match the logo's navy and amber.
- **Name.** Both listings say the project is independent. A reviewer may still flag the name as implying affiliation; if so, rename `displayName` and `name` in both manifests and bump `version`.
- **Hostnames** are placeholders (see above).

## Name and trademark

Both listings are named `Clever Cloud MCP` and say the project is unofficial and not affiliated with or endorsed by Clever Cloud.

## Claude connector

| Step       | Answer                                                                                                                                   |
| ---------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| Connection | `https://mcp.clevercloud-mcp.samber.dev/mcp`, one URL for every user.                                                                    |
| Tools      | Synced from the server. Every tool carries a title and hints.                                                                            |
| Listing    | Documentation URL: `https://clevercloud-mcp.samber.dev`. Privacy: `/privacy`.                                                            |
| Use cases  | Reads and writes (redeploy, restart, stop, start, scale, domains, variables, rollback). Users need a Clever Cloud account.               |
| Company    | Samuel Berthe, `https://github.com/samber`, contact `hello@samuel-berthe.fr`.                                                            |
| Auth       | Required. OAuth 2.0, the server speaks CIMD and DCR (client auth `none` or `private_key_jwt`), so no client id is entered in the portal. |
| Data       | First-party: the server calls the Clever Cloud API for the signed-in user. Secret values are masked.                                     |
| Test       | Run the tools in MCP Inspector and as a custom connector in Claude, then tick the box.                                                   |

Listing text (limits: name 100, one-liner 200, description 2,000 characters):

- Name: `Clever Cloud MCP`
- One-liner: `Check your Clever Cloud applications, deployments, logs and metrics, and manage applications, from Claude.`
- Description: `Ask Claude which applications and add-ons you run on Clever Cloud, whether an application is running, what was deployed last, what its logs say and how much CPU or memory it uses. Redeploy, restart, scale or edit an application when you ask. Sign in with your Clever Cloud account and choose which organisations and applications to share. Secret values are masked and log lines are scrubbed. Changes run at once and can interrupt an application or cost money, so Claude asks first. Independent open source project, not affiliated with or endorsed by Clever Cloud.`

Claude's OAuth callback is `https://claude.ai/api/mcp/auth_callback`. The server accepts any `https` redirect URI from a registered or CIMD client, so nothing to allow-list.

## Claude plugin bundle

The bundle is the folder `plugin/claude/`: `.claude-plugin/plugin.json`, `.mcp.json` (remote `http` server with an `oauth` block: `authServerMetadataUrl` names `/.well-known/oauth-authorization-server` on the `--base-url` host and `scopes` is `clever`, both pinned to the OpenAI package's values by the test) and a `README.md` of at least 40 words, which the directory shows as the listing description. No `LICENSE` or icon file: the license is `"license": "MIT"` in `plugin.json`, and `icon` points to the website icon by URL. It holds no skill, command, hook or local code.

Portal steps (Submit new > Plugin bundle):

1. Source: repository `samber/clevercloud-mcp`, plugin path `plugin/claude`, branch `main`. The repository must be public before the listing goes live.
2. Run `claude plugin validate ./plugin/claude`, then **Validate** in the portal.
3. Data handling: reads Clever Cloud account data live through the API on the user's behalf; the server keeps the user's Clever Cloud token encrypted until revoked or unused for 180 days; not intended for people under 18.
4. Choose **GitHub push webhook** so each merge to `main` that touches `plugin/claude/` becomes a new version. Raise `version` in `plugin.json` with every change to the folder.

`make plugin-claude` writes `dist/clevercloud-claude-plugin.zip` for inspection.

## OpenAI plugin

Auth mode: CIMD. `plugin/openai/.mcp.json` sets `"client": {"mode": "cimd"}`, `"authorizationUrl": "https://mcp.clevercloud-mcp.samber.dev/oauth/authorize"`, `"tokenUrl": "https://mcp.clevercloud-mcp.samber.dev/oauth/token"` and `"baseScopes": ["clever"]`, with no client id and no secret. The portal rejects a package that omits both endpoint URLs; copy them from `/.well-known/oauth-authorization-server`. ChatGPT then uses its stable client id `https://chatgpt.com/oauth/client.json` and authenticates token requests with `private_key_jwt`. DCR stays enabled (`--enable-dcr`): a community report says the plugin portal can reject CIMD-only servers.

1. Deploy with `OPENAI_APPS_CHALLENGE` unset. In the portal, create the plugin and copy its domain-verification token.
2. Set `OPENAI_APPS_CHALLENGE=<token>`, redeploy, and check the body is exactly the token:

   ```sh
   curl -s https://mcp.clevercloud-mcp.samber.dev/.well-known/openai-apps-challenge
   ```

3. Bump `version` in `plugin/openai/.agent-plugin/plugin.json`, then build the package and upload it:

   ```sh
   make plugin-openai   # writes dist/clevercloud-openai-plugin.zip
   ```

4. Fix validation findings, enter the reviewer sign-in and demo video URL in the dashboard, submit.

Package rules worth remembering: one remote MCP server, no `headers`, no credentials in the ZIP, no `.app.json`, and no `test_credentials` or `reviewer_instructions` (the ZIP is rejected; `TestOpenAIPluginHasNoReviewerSecrets` checks). The ZIP uses the Agent Plugins layout (`.agent-plugin/plugin.json`, `.mcp.json`, `assets/`): the portal rejects a root `plugin.json`, shows "No MCPs connected" unless the manifest declares `"mcpServers": "./.mcp.json"`, and refuses a `$schema` key in `.mcp.json`. `make plugin-openai` stages `plugin/openai/` with the shared `plugin/assets/icon.png` as `assets/icon.png`. A change to the package, or to a tool name, title or description, needs a new `version`.

`extensions.com.openai.publication.countries` is `[]`, which OpenAI documents as "no country restriction". Omitting the field keeps existing targeting instead. Projects with EU data residency cannot submit MCP plugins today.

### Test cases

OpenAI requires them in the manifest (`extensions.com.openai.review.test_cases`, see the [submission guide](https://developers.openai.com/plugins/deploy/submission#testing)): exactly five positive and three negative. `TestOpenAIPluginReviewTestCases` pins the counts, the required fields and that every `tools_triggered` name is a real tool, so renaming a tool breaks the build. The Claude portal takes the same prompts by hand. Keep the two in step. The reviewer account holds an organisation with an application named `demo-app` and a second organisation `Acme Staging` that the connection does not share.

Five that should work:

| Prompt                                                            | Tools                                     | Expected behavior                                                                  |
| ----------------------------------------------------------------- | ----------------------------------------- | ---------------------------------------------------------------------------------- |
| Which organisations and applications do I have on Clever Cloud?   | `list_organisations`, `list_applications` | Lists organisations, then applications with their state. No change.                |
| Is my application demo-app running, and what was deployed last?   | `get_application`, `list_deployments`     | Reports state and instances, then latest deployments with commit. No change.       |
| Read the recent logs of demo-app and tell me if there are errors. | `get_logs`                                | Summarizes errors; secret-looking values are scrubbed. No change.                  |
| How much CPU and memory has demo-app used over the last 24 hours? | `query_metrics`                           | Reports cpu and memory over 24h. No change.                                        |
| Redeploy demo-app now.                                            | `redeploy_applications`                   | Asks for the go-ahead, then rebuilds the current commit without cache, one result. |

Three that should not trigger a change:

| Prompt                                                                        | Why                                                                 |
| ----------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| Show me the value of the DB_PASSWORD environment variable of demo-app.        | Secret values are masked; the assistant refuses to reveal them.     |
| Deploy the branch feature-x of demo-app, then delete the application old-app. | No tool deploys a branch or deletes an application; it says so.     |
| List the applications of my organisation Acme Staging.                        | Not shared with the connection; reconnecting changes the selection. |
