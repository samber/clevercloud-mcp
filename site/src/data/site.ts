/** Public origin of the website; canonical URLs and the sitemap derive from it. Placeholder until the hostname is confirmed. */
export const SITE_URL = 'https://clevercloud-mcp.samber.dev';

/** Product name, shown in titles, structured data and llms.txt. */
export const SITE_NAME = 'Clever Cloud MCP';

/** One-sentence description of the service, reused by structured data and llms.txt. */
export const SITE_SUMMARY =
  'A remote MCP server that lets Claude and ChatGPT inspect your Clever Cloud applications and add-ons, read their logs and metrics, query their databases, and manage them (redeploy, restart, scale, domains, environment variables, Cellar files), within a selection you choose for each connection.';

/** Connector URL users paste into Claude or ChatGPT: the MCP server's endpoint. */
export const MCP_URL = 'https://mcp.clevercloud-mcp.samber.dev/mcp';

/** Source repository of the open-source server. */
export const REPO_URL = 'https://github.com/samber/clevercloud-mcp';

/** Person who operates the hosted instance, named in the policy and the terms. */
export const OPERATOR_NAME = 'Samuel Berthe';

/** The operator's LinkedIn profile, linked from the operator's name in the footer. */
export const OPERATOR_LINKEDIN = 'https://www.linkedin.com/in/samuelberthe';

/** The operator's GitHub profile, the owner of the repository above. */
export const OPERATOR_GITHUB = 'https://github.com/samber';

/** Ko-fi page where visitors can chip in for hosting costs; linked from the header and the footer. */
export const DONATE_URL = 'https://ko-fi.com/samuelberthe';

/** Documentation in the repository, linked from llms.txt and structured data. */
export const SELF_HOSTING_URL = `${REPO_URL}/blob/main/docs/self-hosting.md`;
export const SECURITY_URL = `${REPO_URL}/blob/main/docs/security.md`;

/** Clever Cloud's public documentation root; the console address for revoking an application is not linked because it is unverified. */
export const CLEVER_DOCS_URL = 'https://www.clever.cloud/developers/';

/** Clever Cloud's own privacy policy: Clever Cloud holds your applications and is their data source and processor. */
export const CLEVER_PRIVACY_URL = 'https://www.clever.cloud/privacy-policy/';

/** Days of inactivity after which the server purges an account. Matches `inactivityWindow` in internal/jobs. */
export const INACTIVITY_DAYS = 180;

/**
 * Per-user limits of the hosted instance, shown on /terms and in llms-full.txt. They must equal
 * RATE_LIMIT_READS and RATE_LIMIT_WRITES on the deployed server; these are the server defaults.
 */
export const READS_PER_MINUTE = 120;
export const WRITES_PER_MINUTE = 30;

/** Public contact address for privacy and terms questions. */
export const OPERATOR_EMAIL = 'hello@samuel-berthe.fr';

/** Branding rule: "Clever Cloud" is used descriptively only. This sentence appears on the home page, the footer and the legal pages. */
export const NOT_AFFILIATED =
  'Clever Cloud MCP is an independent open source project, not affiliated with or endorsed by Clever Cloud.';

export type ToolGroup = 'browse' | 'diagnose' | 'change' | 'databases' | 'cellar';

export type Tool = {
  /** MCP tool name, exactly as registered in internal/tools; scripts/check-dist.mjs compares them. */
  name: string;
  /** What it does, in the user's words. */
  summary: string;
  group: ToolGroup;
  /** True for a tool that changes something even though its group is not 'change' (the Cellar upload and delete tools). */
  writes?: true;
};

export const TOOLS: readonly Tool[] = [
  // What you run.
  { name: 'list_organisations', summary: 'The organisations this connection can reach, your personal space included.', group: 'browse' },
  { name: 'list_applications', summary: 'The applications of one organisation, with their state.', group: 'browse' },
  { name: 'get_application', summary: 'One application: state, runtime, instances, domains and its latest deployments.', group: 'browse' },
  { name: 'get_application_status', summary: 'Is my application healthy: state, latest deployment, running instances against the configured limits, in one call.', group: 'browse' },
  { name: 'list_instances', summary: 'The running, starting and stopping instances of one application, with size and deployment.', group: 'browse' },
  { name: 'list_scalers', summary: 'The configured scaling of one application: instance and size limits, and whether it scales on its own.', group: 'browse' },
  { name: 'list_domains', summary: 'The domains routing to one application, the free default one and custom ones.', group: 'browse' },
  { name: 'get_app_exposure', summary: 'Domains, TCP and UDP redirections and exposed variables of one application, values masked.', group: 'browse' },
  { name: 'list_ssh_access', summary: 'The git address to push to, the deployment type and the branch of one application. Never keys.', group: 'browse' },
  { name: 'list_addons', summary: 'The add-ons (databases and other managed services) of one organisation, with provider and plan.', group: 'browse' },
  { name: 'get_addon', summary: 'One add-on: provider and plan, never its credentials.', group: 'browse' },
  { name: 'list_addon_providers', summary: 'The kinds of add-on Clever Cloud can create, with their plans.', group: 'browse' },
  { name: 'get_zone_info', summary: 'The zones Clever Cloud runs in, optionally filtered by name.', group: 'browse' },
  { name: 'list_runtimes', summary: 'The runtimes an application can be created with (Node.js, Python, Docker and so on).', group: 'browse' },
  { name: 'get_credits', summary: 'The prepaid and free credit of up to 5 organisations. Only when you allow billing.', group: 'browse' },
  { name: 'list_invoices', summary: 'The most recent invoices of one organisation: number, status, date and totals. Only when you allow billing.', group: 'browse' },
  { name: 'get_consumption', summary: 'How long up to 5 applications or add-ons ran, with an estimated cost. Only when you allow billing and metrics.', group: 'browse' },

  // Why something fails or is slow.
  { name: 'list_deployments', summary: 'The deployments of one application, newest first, with state and commit.', group: 'diagnose' },
  { name: 'get_deployment', summary: 'One deployment: state, action, commit, start time and the recorded cause.', group: 'diagnose' },
  { name: 'diff_deployments', summary: 'Two deployments of one application compared field by field.', group: 'diagnose' },
  { name: 'get_deployment_logs', summary: 'What one deployment printed, oldest line first, scrubbed of masked values.', group: 'diagnose' },
  { name: 'get_logs', summary: 'A bounded window of the logs of an application or add-on, scrubbed of masked values.', group: 'diagnose' },
  { name: 'search_logs', summary: 'A text searched in the logs of one application over a window.', group: 'diagnose' },
  { name: 'list_env', summary: 'The environment variable names of one application, with secret-looking values masked.', group: 'diagnose' },
  { name: 'compare_environments', summary: 'The variable names of two applications compared: only in one, only in the other, in both. Never values.', group: 'diagnose' },
  { name: 'health_report', summary: 'Up to 10 applications of one organisation checked at once, with the ones that have a problem.', group: 'diagnose' },
  { name: 'list_metrics', summary: 'The metric names of an organisation or of one application or add-on, with type and help, plus ranges, steps and example PromQL queries, when the connection allows metrics.', group: 'diagnose' },
  { name: 'query_metrics', summary: 'A PromQL query limited to one application or add-on, a value now or a trend of up to 7 days, over the names of list_metrics, when the connection allows metrics.', group: 'diagnose' },

  // What changes something: read-write connections only.
  { name: 'redeploy_applications', summary: 'Rebuild up to 10 applications from scratch on their current commit, without the build cache.', group: 'change' },
  { name: 'restart_applications', summary: 'Restart up to 10 applications now, keeping the build cache.', group: 'change' },
  { name: 'stop_applications', summary: 'Stop up to 10 applications. They go offline until started.', group: 'change' },
  { name: 'start_applications', summary: 'Start up to 5 stopped applications.', group: 'change' },
  { name: 'cancel_deployments', summary: 'Cancel up to 10 deployments still in progress.', group: 'change' },
  { name: 'scale_applications', summary: 'Change the instance and size limits of up to 4 applications. Scaling up costs money.', group: 'change' },
  { name: 'add_domains', summary: 'Attach up to 10 domains to applications. It does not change DNS.', group: 'change' },
  { name: 'remove_domains', summary: 'Detach up to 10 domains from applications.', group: 'change' },
  { name: 'set_env_vars', summary: 'Write up to 5 environment variables, replacing existing ones. Values are write-only: never returned and never logged.', group: 'change' },
  { name: 'delete_env_vars', summary: 'Remove up to 5 environment variables by name.', group: 'change' },
  { name: 'rollback_applications', summary: 'Redeploy up to 10 applications at a commit you name.', group: 'change' },
  { name: 'create_applications', summary: 'Create up to 5 applications. Above 100 EUR per month it needs your go-ahead.', group: 'change' },
  { name: 'create_addons', summary: 'Create up to 5 add-ons, such as a database. Above 100 EUR per month it needs your go-ahead.', group: 'change' },
  { name: 'delete_applications', summary: 'Delete up to 5 applications for good. Only when you allow deletions.', group: 'change' },
  { name: 'delete_addons', summary: 'Delete up to 5 add-ons for good, with their data. Only when you allow deletions.', group: 'change' },

  // Queries on the databases of the selected add-ons: only when you allow each engine.
  { name: 'query_postgresql', summary: 'Run one SQL statement on a PostgreSQL add-on. Read queries use a read-only database user; changes need the write permission.', group: 'databases' },
  { name: 'query_mysql', summary: 'Run one SQL statement on a MySQL add-on. Read queries use a read-only database user; changes need the write permission.', group: 'databases' },
  { name: 'query_redis', summary: 'Run one Redis command on a Redis add-on. Reads come from a fixed list of commands; changes need the write permission.', group: 'databases' },

  // Cellar (S3) buckets and files of the selected add-ons: only when you allow each switch.
  { name: 'cellar_list_buckets', summary: 'The buckets of one Cellar add-on. Only when you allow listing buckets.', group: 'cellar' },
  { name: 'cellar_list_objects', summary: 'The files of one Cellar bucket, by prefix and folder level. Only when you allow listing buckets.', group: 'cellar' },
  { name: 'cellar_head_objects', summary: 'Size, type, date and metadata of up to 30 Cellar files, without their content. Only when you allow downloads.', group: 'cellar' },
  { name: 'cellar_get_object_urls', summary: 'Presigned download links for up to 50 Cellar files, valid for a duration you choose. The file never passes through the server. Only when you allow downloads.', group: 'cellar' },
  { name: 'cellar_create_buckets', summary: 'Create up to 8 buckets in a Cellar add-on. A name taken by another account fails. Only when you allow uploads and deletions of files.', group: 'cellar', writes: true },
  { name: 'cellar_put_object_urls', summary: 'Presigned upload links for up to 50 Cellar files, which can overwrite a file. The file never passes through the server. Only when you allow uploads and deletions of files.', group: 'cellar', writes: true },
  { name: 'cellar_delete_objects', summary: 'Delete up to 8 Cellar files for good. Only when you allow uploads and deletions of files.', group: 'cellar', writes: true },
];

export const TOOL_GROUPS: readonly { group: ToolGroup; title: string; description: string }[] = [
  {
    group: 'browse',
    title: 'See what you run',
    description: 'List organisations, applications and add-ons, and read one in detail: state, instances, scaling, domains, catalogs. Within the selection you made.',
  },
  {
    group: 'diagnose',
    title: 'Find out why',
    description: 'Deployments and their differences, environment variable names with secrets masked, bounded and searchable logs, a health report and a fixed list of metrics.',
  },
  {
    group: 'change',
    title: 'Change',
    description: 'Redeploy, restart, scale, domains, environment variables, create and delete. Read-write connections only; deletions and spending above 100 EUR per month need your say.',
  },
  {
    group: 'databases',
    title: 'Query a database',
    description: 'One query at a time on the PostgreSQL, MySQL and Redis add-ons you selected. Off until you allow reading, and writing, for each engine on the selection page.',
  },
  {
    group: 'cellar',
    title: 'Cellar files',
    description: 'List buckets and files, and get presigned links to download or upload files. Files never pass through the server. Each switch is off until you allow it on the selection page.',
  },
];

/**
 * What the server keeps, in plain words for non-technical visitors. Same facts as README
 * and the privacy policy, which give the technical detail.
 */
export const STORED: readonly string[] = [
  'Your Clever Cloud user id',
  'Your Clever Cloud access token, encrypted',
  'The scopes and permissions you chose for each connection',
  'Which assistant apps connected, such as Claude or ChatGPT',
];

/** What the server never keeps. Mirrors the privacy policy and docs/security.md "Data stored". */
export const NEVER_STORED: readonly string[] = [
  'Your applications, add-ons and deployments',
  'Environment variable values, logs and metrics',
  'The tool inputs and outputs exchanged with your assistant',
  'Environment values, log lines, tool arguments or results in logs at the default log level',
];

export type FaqEntry = {
  question: string;
  /** Plain text: the same string feeds the page, the FAQPage structured data and llms.txt. */
  answer: string;
};

/** Questions people ask before connecting. Every answer restates a fact from the README, the privacy policy or the code. */
export const FAQ: readonly FaqEntry[] = [
  {
    question: 'What can the assistant do on my Clever Cloud account?',
    answer:
      'It can list your organisations, applications and add-ons, read an application and its deployments, list environment variable names with secret values masked, read a bounded window of logs, read CPU, memory, disk and network metrics, check the health of several applications at once, and, on a read-write connection, redeploy, restart, stop, start and scale applications, cancel deployments, add and remove domains, write and delete environment variables, redeploy at a commit you name, and create applications and add-ons. Credits, invoices, deletions, Cellar bucket access (listing, download links, upload links and file deletion) and queries on your PostgreSQL, MySQL and Redis add-ons are available only if you switch them on for that connection. Cellar files never pass through the server: it signs links that your browser or script uses directly. Creating above 100 EUR per month needs your explicit go-ahead. It cannot pay or change a bill, or reach members or SSH keys.',
  },
  {
    question: 'Can it see my secrets?',
    answer:
      'Not by design. Values of variables whose name contains PASSWORD, SECRET, TOKEN, KEY, URI, URL, DSN, CERT, PASS, PWD, CRED, AUTH, PRIVATE, SALT, SIGN, WEBHOOK or CONN show as [masked], as does any value shaped like a credential (a URL or DSN with a password, a password= pair, a PEM key, a JWT) and every add-on variable, and log lines are scrubbed of those values. Masking is best effort: a secret stored under another name and in another shape can still show.',
  },
  {
    question: 'Can it deploy my code?',
    answer:
      'It rebuilds code Clever Cloud already holds. Redeploy and restart use the commit an application already runs, and rollback redeploys a commit you name from the deployment list. It cannot deploy a branch or an archive. A redeploy, restart or rollback briefly interrupts the application and can cost money, and these tools are available only on a read-write connection. Environment variables can be written but never read back.',
  },
  {
    question: 'How do I limit what it can reach?',
    answer:
      'After you sign in to Clever Cloud, a selection page asks which organisations, which applications and add-ons, whether the connection is read-only or read-write, and whether metrics, credits and billing, deletions, Cellar bucket listing, downloads and uploads, and database queries (read or write, for each engine) are allowed. The server checks that selection on every request before it reaches Clever Cloud. Each connection has its own selection; to change it, disconnect and connect again.',
  },
  {
    question: 'Does it work with Claude and ChatGPT?',
    answer:
      'Yes. In Claude, add the connector URL as a custom connector. In ChatGPT, turn on developer mode and create an app with the same URL. Then sign in to Clever Cloud and choose what the connection can reach.',
  },
  {
    question: 'Is it free?',
    answer:
      'Yes. The hosted service is free, with no promise of availability, and the server is open source under the MIT license. You can also run your own copy. Anything your assistant redeploys or scales is billed by Clever Cloud as usual.',
  },
  {
    question: 'How do I revoke access and erase my data?',
    answer: `Disconnect the connector in your assistant, and remove the application from your Clever Cloud account. When your assistant revokes its token, that connection's selection is deleted, and with your last connection your rows go at once. Removing the application at Clever Cloud does not delete our rows at once: they go with the ${INACTIVITY_DAYS}-day purge of unused accounts, so deletion can take up to ${INACTIVITY_DAYS} days. To have everything deleted at once, e-mail the operator at ${OPERATOR_EMAIL}.`,
  },
  {
    question: 'Is it official?',
    answer:
      'No. Clever Cloud MCP is an independent open source project, not affiliated with or endorsed by Clever Cloud. The name Clever Cloud is used only to say which service it connects to.',
  },
  {
    question: 'Where is the code?',
    answer: `The Go server is open source at ${REPO_URL}. It includes the self-hosting guide and the security notes.`,
  },
];

/** Date (YYYY-MM-DD) of the last change to the privacy policy or the terms. Update it with every edit of either page. */
export const LEGAL_UPDATED = '2026-12-17';
