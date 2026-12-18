import {
  FAQ,
  MCP_URL,
  NEVER_STORED,
  NOT_AFFILIATED,
  OPERATOR_NAME,
  READS_PER_MINUTE,
  REPO_URL,
  SECURITY_URL,
  SELF_HOSTING_URL,
  SITE_NAME,
  SITE_SUMMARY,
  SITE_URL,
  STORED,
  TOOLS,
  TOOL_GROUPS,
  CLEVER_DOCS_URL,
  WRITES_PER_MINUTE,
} from './site.ts';

/**
 * Text of /llms.txt (summary) and /llms-full.txt (every fact of the public pages in one file), built from the
 * constants the pages use, so neither can drift from the site or from the tool list the gate compares with
 * internal/tools.
 */

const intro = (): string[] => [
  `# ${SITE_NAME}`,
  '',
  `> ${SITE_SUMMARY} Every call goes to Clever Cloud directly; your applications, logs and environment values are never stored. Open source, written in Go. ${NOT_AFFILIATED}`,
  '',
  `${SITE_NAME} is a hosted remote MCP server for Clever Cloud: paste one URL into Claude or ChatGPT, with no stdio, npx or local install. It is free, MIT licensed, and operated by ${OPERATOR_NAME}.`,
  '',
];

/** Short, quotable facts: what it is, who it is for, price, privacy, limits. */
const keyFacts = (): string[] => [
  '## Key facts',
  '',
  `- What: a hosted remote MCP server for Clever Cloud, with ${TOOLS.length} tools: ${TOOLS.filter((tool) => tool.group === 'browse' || tool.group === 'diagnose' || (tool.group === 'cellar' && tool.writes !== true)).length} that only read and ${TOOLS.filter((tool) => tool.group === 'change' || tool.group === 'databases' || tool.writes === true).length} that can change something, within a selection you make for each connection.`,
  '- For: Clever Cloud users who use Claude or ChatGPT. Nothing to install: paste one connector URL.',
  '- Price: free, with no promise of availability. The server is open source under the MIT license, and you can run your own copy.',
  '- Privacy: your applications, add-ons, environment values, logs and metrics are never stored; every call goes to Clever Cloud directly. Secret values are masked on a best-effort basis.',
  `- Limits: ${READS_PER_MINUTE} reading calls and ${WRITES_PER_MINUTE} writing calls per user per minute, plus a shared limit. Clever Cloud's own limits and billing apply.`,
  `- Operator: ${OPERATOR_NAME}. ${NOT_AFFILIATED}`,
  '',
];

const connectSection = (): string[] => [
  '## How to connect',
  '',
  `Connector URL to add in an assistant: ${MCP_URL}`,
  '',
  '1. Claude: Settings, Connectors, Add custom connector. ChatGPT: turn on developer mode, then Create app.',
  '2. Paste the connector URL.',
  `3. Sign in to Clever Cloud, approve access, then choose the organisations, applications, add-ons, access level (read-only or read-write) and metrics switch of this connection. Access can be revoked by removing the application from your Clever Cloud account (documentation: ${CLEVER_DOCS_URL}).`,
  '',
];

/** Tools by group; the full text also says what each group is for. */
const toolSection = (withGroupDescriptions: boolean): string[] => [
  '## Tools',
  '',
  ...TOOL_GROUPS.flatMap(({ group, title, description }) => [
    `### ${title}`,
    '',
    ...(withGroupDescriptions ? [description, ''] : []),
    ...TOOLS.filter((tool) => tool.group === group).map((tool) => `- \`${tool.name}\`: ${tool.summary}`),
    '',
  ]),
];

const storedSection = (): string[] => [
  '## What the server stores',
  '',
  ...STORED.map((item) => `- ${item}`),
  '',
  '## What the server never stores',
  '',
  ...NEVER_STORED.map((item) => `- ${item}`),
  '',
];

const faqSection = (): string[] => ['## FAQ', '', ...FAQ.flatMap(({ question, answer }) => [`### ${question}`, '', answer, ''])];

const pagesSection = (): string[] => [
  '## Pages',
  '',
  `- [Home](${SITE_URL}/): what the service does and how to connect it.`,
  `- [Privacy policy](${SITE_URL}/privacy): what is stored, what is never stored, and how to erase it.`,
  `- [Terms of service](${SITE_URL}/terms): the conditions for using the hosted service.`,
  `- [Full text for AI assistants](${SITE_URL}/llms-full.txt): every fact above plus the FAQ and what each group of tools is for.`,
  '',
];

const sourceSection = (): string[] => [
  '## Source',
  '',
  `- [Source code and documentation](${REPO_URL}): the Go server and the list of tools.`,
  `- [Self-hosting guide](${SELF_HOSTING_URL}): run your own copy.`,
  `- [Security notes](${SECURITY_URL}): how the selection, masking, OAuth and Clever Cloud credentials are handled.`,
  '',
];

export const llmsText = (): string =>
  [...intro(), ...keyFacts(), ...connectSection(), ...toolSection(false), ...storedSection(), ...pagesSection(), ...sourceSection()].join('\n');

export const llmsFullText = (): string =>
  [
    ...intro(),
    ...keyFacts(),
    ...connectSection(),
    ...toolSection(true),
    ...storedSection(),
    ...faqSection(),
    ...pagesSection(),
    ...sourceSection(),
  ].join('\n');
