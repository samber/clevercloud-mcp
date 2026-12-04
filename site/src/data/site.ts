/** Public origin of the website; canonical URLs and the sitemap derive from it. Placeholder until the hostname is confirmed. */
export const SITE_URL = 'https://clevercloud-mcp.samber.dev';

/** Product name, shown in titles, structured data and llms.txt. */
export const SITE_NAME = 'Clever Cloud MCP';

/** One-sentence description of the service, reused by structured data and llms.txt. */
export const SITE_SUMMARY =
  'A remote MCP server that lets Claude and ChatGPT inspect your Clever Cloud applications and add-ons, read their logs and metrics, and redeploy them, within a selection you choose for each connection.';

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

export type ToolGroup = 'browse' | 'diagnose' | 'change';

export type Tool = {
  /** MCP tool name, exactly as registered in internal/tools; scripts/check-dist.mjs compares them. */
  name: string;
  /** What it does, in the user's words. */
  summary: string;
  group: ToolGroup;
};

export const TOOLS: readonly Tool[] = [
  // What you run.
  { name: 'list_organisations', summary: 'The organisations this connection can reach, your personal space included.', group: 'browse' },
  { name: 'list_applications', summary: 'The applications of one organisation, with their state.', group: 'browse' },
  { name: 'get_application', summary: 'One application: state, runtime, instances, domains and its latest deployments.', group: 'browse' },
  { name: 'list_addons', summary: 'The add-ons (databases and other managed services) of one organisation, with provider and plan.', group: 'browse' },
  { name: 'get_addon', summary: 'One add-on: provider and plan, never its credentials.', group: 'browse' },

  // Why something fails or is slow.
  { name: 'list_deployments', summary: 'The deployments of one application, newest first, with state and commit.', group: 'diagnose' },
  { name: 'list_env', summary: 'The environment variable names of one application, with secret-looking values masked.', group: 'diagnose' },
  { name: 'get_logs', summary: 'A bounded window of the logs of an application or add-on, scrubbed of masked values.', group: 'diagnose' },
  { name: 'query_metrics', summary: 'CPU, memory, disk or network of an application or add-on over 1 hour to 7 days, when the connection allows metrics.', group: 'diagnose' },

  // The only tool that changes something.
  { name: 'redeploy_applications', summary: 'Rebuild and restart up to 10 applications on their current commit, on a read-write connection.', group: 'change' },
];

export const TOOL_GROUPS: readonly { group: ToolGroup; title: string; description: string }[] = [
  {
    group: 'browse',
    title: 'See what you run',
    description: 'List organisations, applications and add-ons, and read one in detail, within the selection you made.',
  },
  {
    group: 'diagnose',
    title: 'Find out why',
    description: 'Deployments, environment variable names with secrets masked, bounded logs and a fixed list of metrics.',
  },
  {
    group: 'change',
    title: 'Redeploy',
    description: 'Rebuild an application on the commit it already runs. Read-write connections only.',
  },
];

/**
 * What the server keeps, in plain words for non-technical visitors. Same facts as README
 * and the privacy policy, which give the technical detail.
 */
export const STORED: readonly string[] = [
  'Your Clever Cloud user id',
  'Your Clever Cloud access token, encrypted',
  'The selection you made for each connection',
  'Which assistant apps connected, such as Claude or ChatGPT',
];

/** What the server never keeps. Mirrors the privacy policy and docs/security.md "Data stored". */
export const NEVER_STORED: readonly string[] = [
  'Your applications, add-ons and deployments',
  'Environment values, logs and metrics',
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
      'It can list your organisations, applications and add-ons, read an application and its deployments, list environment variable names with secret values masked, read a bounded window of logs, read CPU, memory, disk and network metrics, and, on a read-write connection, redeploy applications. It cannot create, delete, scale or configure anything, or reach billing, members or SSH keys.',
  },
  {
    question: 'Can it see my secrets?',
    answer:
      'Not by design. Values of variables whose name contains PASSWORD, SECRET, TOKEN, KEY, URI, URL, DSN, CERT, PASS, PWD, CRED, AUTH, PRIVATE, SALT, SIGN, WEBHOOK or CONN show as [masked], as does any value shaped like a credential (a URL or DSN with a password, a password= pair, a PEM key, a JWT) and every add-on variable, and log lines are scrubbed of those values. Masking is best effort: a secret stored under another name and in another shape can still show.',
  },
  {
    question: 'Can it deploy my code?',
    answer:
      'Only a redeploy. The redeploy tool rebuilds and restarts the commit an application already runs, optionally without the build cache, for up to 10 applications per call. It cannot deploy a branch, a commit or an archive. A redeploy briefly interrupts the application and can cost money, and it is available only on a read-write connection.',
  },
  {
    question: 'How do I limit what it can reach?',
    answer:
      'After you sign in to Clever Cloud, a selection page asks which organisations, which applications and add-ons, whether the connection is read-only or read-write, and whether metrics are allowed. The server checks that selection on every request before it reaches Clever Cloud. Each connection has its own selection; to change it, disconnect and connect again.',
  },
  {
    question: 'Does it work with Claude and ChatGPT?',
    answer:
      'Yes. In Claude, add the connector URL as a custom connector. In ChatGPT, turn on developer mode and create an app with the same URL. Then sign in to Clever Cloud and choose what the connection can reach.',
  },
  {
    question: 'Is it free?',
    answer:
      'Yes. The hosted service is free, with no promise of availability, and the server is open source under the MIT license. You can also run your own copy. Anything your assistant redeploys is billed by Clever Cloud as usual.',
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
export const LEGAL_UPDATED = '2026-12-04';
