import { chmodSync, closeSync, mkdtempSync, openSync, readSync, rmSync } from "node:fs";
import { readdir, stat } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import type { LegionCapabilityReportBody, LegionCapabilityRow } from "@legion/contracts/legion-api";
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors";
import { withinBudget } from "@legion/pi-shared/daemon-client";

export const CAPABILITY_CHECK_TIMEOUT_MS = 8_000;
const CAPABILITY_REPORT_TIMEOUT_MS = 10_000;
export const WEB_SEARCH_PROBE_QUERY = "jujutsu version control";

export const ENVOY_TOOL_NAMES = [
  "envoy_subscribe",
  "envoy_unsubscribe",
  "envoy_list",
  "envoy_inbox",
  "envoy_send",
  "envoy_publish",
  "envoy_role_set",
  "envoy_role_get",
  "envoy_whoami",
  "envoy_sessions",
  "slack_post",
] as const;

export const LIVE_CAPABILITIES = [
  "subagents",
  "web-search",
  "mcp",
  "repository-extensions",
  "dispatch-envoy-tools",
  "github",
] as const;

export type LiveCapability = (typeof LIVE_CAPABILITIES)[number];

export interface SearchQueryResult {
  readonly content?: readonly { readonly type: string; readonly text?: string }[];
  readonly details?: unknown;
}

export interface MCPServerManager {
  waitForPendingConnections(): Promise<void>;
  getConnectionStatus(name: string): string;
  disconnectAll(): Promise<void>;
}

export interface CommandResult {
  readonly code: number | null;
  readonly stdout: string;
  readonly stderr: string;
}

export interface RunOptions {
  readonly cwd: string;
  readonly signal: AbortSignal;
  readonly env?: Readonly<Record<string, string>>;
}

export interface CapabilityHost {
  readonly discoverAgents: (
    cwd: string
  ) => Promise<{ readonly agents: readonly { readonly name: string }[] }>;
  readonly disabledAgents: () => Promise<readonly string[]>;
  readonly runSearchQuery: (
    args: { readonly query: string; readonly limit: number },
    options: { readonly sessionId?: string; readonly signal: AbortSignal }
  ) => Promise<SearchQueryResult>;
  readonly loadMCPConfigs: (cwd: string) => Promise<{
    readonly configs: Readonly<Record<string, unknown>>;
    readonly sources: Readonly<Record<string, { readonly path: string }>>;
  }>;
  readonly discoverMCPServers: (
    cwd: string
  ) => Promise<{ readonly manager: MCPServerManager; readonly errors: readonly unknown[] }>;
  readonly discoverExtensionPaths: (cwd: string) => Promise<readonly string[]>;
  readonly loadSkills: (
    cwd: string
  ) => Promise<{ readonly skills: readonly { readonly filePath: string }[] }>;
  readonly namesIn: (directory: string) => Promise<readonly string[]>;
  readonly kindOf: (file: string) => Promise<"file" | "directory" | undefined>;
  readonly run: (
    command: string,
    args: readonly string[],
    options: RunOptions
  ) => Promise<CommandResult>;
}

export interface CapabilityInput {
  readonly cwd: string;
  readonly sessionId: string;
  readonly issue: string;
  readonly githubRepository?: string;
  readonly legacyGitHubDiagnostics?: boolean;
  readonly promptAgents: readonly string[];
  readonly activeTools: readonly string[];
  readonly agentsExposed: boolean;
}

export interface CapabilityBudgets {
  readonly checkMs: number;
  readonly reportMs: number;
}

const DEFAULT_BUDGETS: CapabilityBudgets = {
  checkMs: CAPABILITY_CHECK_TIMEOUT_MS,
  reportMs: CAPABILITY_REPORT_TIMEOUT_MS,
};

interface Outcome {
  readonly ok: boolean;
  readonly detail: string;
}

interface CheckRow {
  readonly deadline: number;
  onDeadline(read: () => string | undefined): void;
  missed(): Outcome;
}

type Check = (
  host: CapabilityHost,
  input: CapabilityInput,
  signal: AbortSignal,
  row: CheckRow
) => Promise<Outcome>;

const ok = (detail: string): Outcome => ({ ok: true, detail });
const failed = (detail: string): Outcome => ({ ok: false, detail });

function firstLine(text: string): string {
  return text.trim().split("\n", 1)[0] ?? "";
}

function commandFailure(result: CommandResult): string {
  return firstLine(result.stderr) || `exit code ${result.code ?? "none"}`;
}

function whichOnPath(name: string): string {
  return Bun.which(name, { PATH: process.env.PATH ?? "" }) ?? name;
}

const checkSubagents: Check = async (host, input) => {
  if (!input.agentsExposed) return failed("pi.agents is not exposed");
  if (!input.activeTools.includes("task")) return failed("task is not a registered tool");
  const [discovered, disabled] = await Promise.all([
    host.discoverAgents(input.cwd),
    host.disabledAgents(),
  ]);
  const names = new Set(discovered.agents.map((agent) => agent.name));
  const missing = input.promptAgents.filter((agent) => !names.has(agent));
  const off = input.promptAgents.filter((agent) => disabled.includes(agent));
  const problems: string[] = [];
  if (missing.length > 0) {
    problems.push(
      `agents the prompts dispatch that the task tool does not resolve: ${missing.join(", ")}`
    );
  }
  if (off.length > 0) problems.push(`disabled by task.disabledAgents: ${off.join(", ")}`);
  if (problems.length > 0) return failed(problems.join("; "));
  return ok(`task resolves ${names.size} agents, every one the prompts dispatch`);
};

const checkWebSearch: Check = async (host, input, signal) => {
  if (!input.activeTools.includes("web_search")) {
    return failed("web_search is not a registered tool");
  }
  const started = Date.now();
  const result = await host.runSearchQuery(
    { query: WEB_SEARCH_PROBE_QUERY, limit: 1 },
    { sessionId: input.sessionId, signal }
  );
  const elapsed = Date.now() - started;
  const details = (result.details ?? {}) as {
    readonly error?: unknown;
    readonly provider?: unknown;
    readonly response?: { readonly provider?: unknown };
  };
  if (details.error !== undefined && details.error !== null) {
    return failed(`web_search failed: ${String(details.error)}`);
  }
  const provider = details.response?.provider ?? details.provider;
  if (provider === undefined || provider === null || provider === "none") {
    return failed("web_search failed: no provider answered");
  }
  const text = result.content?.[0]?.text ?? "";
  if (text.startsWith("Error")) return failed(`web_search failed: ${firstLine(text)}`);
  return ok(`web_search registered; provider ${String(provider)} answered in ${elapsed} ms`);
};

function mcpErrorFor(errors: readonly unknown[], name: string): string | undefined {
  for (const entry of errors) {
    if (typeof entry !== "object" || entry === null) {
      if (!String(entry).includes(name)) continue;
      return String(entry);
    }
    const record = entry as Record<string, unknown>;
    const names = [record.server, record.name, record.path];
    if (!names.some((value) => value === name || value === `mcp:${name}`)) continue;
    const message = record.error ?? record.message;
    return message === undefined ? String(entry) : String(message);
  }
  return undefined;
}

const checkMCP: Check = async (host, input, signal) => {
  const { configs, sources } = await host.loadMCPConfigs(input.cwd);
  const configured = Object.keys(configs);
  if (configured.length === 0) return ok("no MCP server configured");
  const { manager, errors } = await host.discoverMCPServers(input.cwd);
  let torn: Promise<void> | undefined;
  const tearDown = () => {
    torn ??= manager.disconnectAll().catch(() => undefined);
    return torn;
  };
  signal.addEventListener("abort", tearDown, { once: true });
  if (signal.aborted) void tearDown();
  try {
    await manager.waitForPendingConnections();
    const connected: string[] = [];
    const unconnected: string[] = [];
    for (const name of configured) {
      const status = manager.getConnectionStatus(name);
      if (status === "connected") {
        const source = sources[name]?.path;
        connected.push(
          source === undefined ? name : `${name} (${path.relative(input.cwd, source)})`
        );
      } else {
        unconnected.push(`${name} (${mcpErrorFor(errors, name) ?? `status ${status}`})`);
      }
    }
    if (unconnected.length === 0) return ok(`connected: ${connected.join(", ")}`);
    const suffix = connected.length === 0 ? "" : `; connected: ${connected.join(", ")}`;
    return failed(`not connected: ${unconnected.join(", ")}${suffix}`);
  } finally {
    signal.removeEventListener("abort", tearDown);
    await tearDown();
  }
};

const EXTENSION_MODULE = /\.(?:ts|js|mjs|cjs)$/;
const EXTENSION_INDEXES = ["index.ts", "index.js", "index.mjs", "index.cjs"];
const SKILL_DIRECTORIES = [path.join(".omp", "skills"), path.join(".claude", "skills")];

interface RepositoryEntry {
  readonly path: string;
  readonly directory: boolean;
}

async function repositoryEntries(host: CapabilityHost, cwd: string): Promise<RepositoryEntry[]> {
  const entries: RepositoryEntry[] = [];
  const extensions = path.join(cwd, ".omp", "extensions");
  for (const name of await host.namesIn(extensions)) {
    const candidate = path.join(extensions, name);
    const kind = await host.kindOf(candidate);
    if (kind === "file" && EXTENSION_MODULE.test(name)) {
      entries.push({ path: candidate, directory: false });
    } else if (kind === "directory") {
      const indexes = await Promise.all(
        EXTENSION_INDEXES.map((index) => host.kindOf(path.join(candidate, index)))
      );
      if (indexes.includes("file")) entries.push({ path: candidate, directory: true });
    }
  }
  for (const skills of SKILL_DIRECTORIES) {
    for (const name of await host.namesIn(path.join(cwd, skills))) {
      const skill = path.join(cwd, skills, name, "SKILL.md");
      if ((await host.kindOf(skill)) === "file") entries.push({ path: skill, directory: false });
    }
  }
  return entries;
}

const checkRepositoryExtensions: Check = async (host, input) => {
  const entries = await repositoryEntries(host, input.cwd);
  if (entries.length === 0) {
    return ok("the repository carries no .omp/extensions, .omp/skills or .claude/skills");
  }
  const [extensionPaths, loaded] = await Promise.all([
    host.discoverExtensionPaths(input.cwd),
    host.loadSkills(input.cwd),
  ]);
  const discovered = new Set(
    [...extensionPaths, ...loaded.skills.map((skill) => skill.filePath)].map((file) =>
      path.resolve(file)
    )
  );
  const isDiscovered = (entry: RepositoryEntry): boolean => {
    const resolved = path.resolve(entry.path);
    if (discovered.has(resolved)) return true;
    if (!entry.directory) return false;
    const prefix = resolved + path.sep;
    return [...discovered].some((file) => file.startsWith(prefix));
  };
  const relative = (selected: RepositoryEntry[]): string =>
    selected
      .map((entry) => path.relative(input.cwd, entry.path))
      .sort()
      .join(", ");
  const found: RepositoryEntry[] = [];
  const lost: RepositoryEntry[] = [];
  for (const entry of entries) (isDiscovered(entry) ? found : lost).push(entry);
  if (lost.length === 0) return ok(`discovered: ${relative(found)}`);
  const suffix = found.length === 0 ? "" : `; discovered: ${relative(found)}`;
  return failed(`not discovered: ${relative(lost)}${suffix}`);
};

const checkDispatchEnvoyTools: Check = async (host, input, signal) => {
  const missing = ENVOY_TOOL_NAMES.filter((tool) => !input.activeTools.includes(tool));
  if (missing.length > 0) return failed(`Envoy tools missing: ${missing.join(", ")}`);
  const result = await host.run("dispatch", ["read", "--issue", input.issue], {
    cwd: input.cwd,
    signal,
  });
  if (result.code !== 0) return failed(`dispatch read failed: ${commandFailure(result)}`);
  return ok(
    `${ENVOY_TOOL_NAMES.length} Envoy tools registered; dispatch read ${input.issue} answered from ${whichOnPath("dispatch")}`
  );
};

const GH_STEP_LINE = /^(config|help|check|visibility|rules|gh) (0|[1-9][0-9]*)\n$/;
const GH_STEP_FILE_MAX_BYTES = 64;
const GH_NO_STEP = "legion gh wrote no step";

function makeStepDirectory(): string | undefined {
  let directory: string;
  try {
    directory = mkdtempSync(path.join(os.tmpdir(), "legion-gh-step-"));
  } catch {
    return undefined;
  }
  try {
    chmodSync(directory, 0o700);
    return directory;
  } catch {
    removeStepDirectory(directory);
    return undefined;
  }
}

function removeStepDirectory(directory: string): void {
  try {
    rmSync(directory, { recursive: true, force: true });
  } catch {}
}

function stepAt(file: string): string {
  let text: string;
  try {
    const fd = openSync(file, "r");
    try {
      const buffer = Buffer.alloc(GH_STEP_FILE_MAX_BYTES + 1);
      const bytes = readSync(fd, buffer, 0, buffer.length, 0);
      if (bytes > GH_STEP_FILE_MAX_BYTES) return GH_NO_STEP;
      text = buffer.toString("utf8", 0, bytes);
    } finally {
      closeSync(fd);
    }
  } catch {
    return GH_NO_STEP;
  }
  const step = GH_STEP_LINE.exec(text);
  return step === null ? GH_NO_STEP : `at ${step[1]}, ${step[2]} ms after legion gh started`;
}

const GITHUB_PROBE_CWD = "/";

const checkGitHub: Check = async (host, input, signal, row) => {
  const repository = input.githubRepository;
  if (repository === undefined || repository === "") {
    return failed("GitHub repository access not measured: no repository selected for this launch");
  }
  const stepDirectory = input.legacyGitHubDiagnostics ? makeStepDirectory() : undefined;
  let env: Record<string, string> | undefined;
  if (input.legacyGitHubDiagnostics) {
    env = { LEGION_GH_DEADLINE: String(row.deadline) };
    if (stepDirectory !== undefined) {
      const file = path.join(stepDirectory, "step");
      env.LEGION_GH_STEP_FILE = file;
      row.onDeadline(() => {
        const step = stepAt(file);
        removeStepDirectory(stepDirectory);
        return step;
      });
    } else {
      row.onDeadline(() => GH_NO_STEP);
    }
  }
  try {
    const result = await host.run("gh", ["api", `repos/${repository}`, "--jq", ".full_name"], {
      cwd: GITHUB_PROBE_CWD,
      signal,
      env,
    });
    if (result.code !== 0) {
      if (Date.now() >= row.deadline) return row.missed();
      return failed(`gh repository read failed: ${commandFailure(result)}`);
    }
    if (result.stdout.trim().toLowerCase() !== repository.toLowerCase()) {
      return failed("gh repository read did not identify the selected repository");
    }
    return ok(`gh repository access: ${repository}`);
  } finally {
    if (stepDirectory !== undefined) removeStepDirectory(stepDirectory);
  }
};

const CHECKS: Readonly<Record<LiveCapability, Check>> = {
  subagents: checkSubagents,
  "web-search": checkWebSearch,
  mcp: checkMCP,
  "repository-extensions": checkRepositoryExtensions,
  "dispatch-envoy-tools": checkDispatchEnvoyTools,
  github: checkGitHub,
};

export const MAX_DETAIL_BYTES = 1024;

const HELD = "\uffff";
const C1_INTRODUCER = "\ufffe";
const OPENER = "\ufdd0";

export const HELD_READINGS: readonly {
  readonly name: string;
  readonly pattern: RegExp;
  readonly replacement: string;
}[] = [
  {
    name: "introducer-as-opener",
    pattern: /(?:\uffff\[|\ufffe)[0-?]*[!-)+,/-]*/g,
    replacement: OPENER,
  },
  { name: "opener-as-held", pattern: /\ufdd0[@-~]?/g, replacement: HELD },
  { name: "held-as-space", pattern: /\uffff/g, replacement: " " },
];

const HELD_SEQUENCE = String.raw`\ufffe|\ufdd0|\uffff(?:\[[0-?]*[@-~])?`;

const JWT_FIRST_HELD_SEQUENCE = String.raw`\ufffe|\uffff(?:\[[0-?]*[@-~])?`;

function isSpace(code: number): boolean {
  return (
    (code >= 0x09 && code <= 0x0d) ||
    code === 0x20 ||
    code === 0x85 ||
    code === 0xa0 ||
    code === 0x1680 ||
    (code >= 0x2000 && code <= 0x200a) ||
    code === 0x2028 ||
    code === 0x2029 ||
    code === 0x202f ||
    code === 0x205f ||
    code === 0x3000
  );
}

function truncateUtf8(text: string, max: number): string {
  let bytes = 0;
  let end = 0;
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
    if (bytes > max) break;
    end += char.length;
  }
  return text.slice(0, end);
}

export interface CredentialRule {
  readonly name: string;
  readonly patterns: Readonly<Record<string, RegExp>>;
  readonly redact: (text: string) => string;
}

function replacing(name: string, pattern: RegExp, replacement: string): CredentialRule {
  return {
    name,
    patterns: { [name]: pattern },
    redact: (text) => text.replace(pattern, replacement),
  };
}

const URL_USERINFO = /([0-9+.-]*[a-z][a-z0-9+.-]*:\/\/)[^ /?#]+@|[a-z0-9+.-]+/gi;

function redactUserinfo(text: string): string {
  return text.replace(URL_USERINFO, (match, scheme: string | undefined) =>
    scheme === undefined ? match : `${scheme}***@`
  );
}

const JWT_FIRST_UNHELD = new RegExp(
  String.raw`eyJ(?:[A-Za-z0-9_-]|${JWT_FIRST_HELD_SEQUENCE}){8,}\.`,
  "y"
);
const JWT_FIRST_AFTER_HELD = /eyJ(?:[A-Za-z0-9_-]|\ufffe){8,}\./y;
const JWT_FIRST_AFTER_SEQUENCE = /eyJ[A-Za-z0-9_-]*\ufffe(?:[A-Za-z0-9_-]|\ufffe)*\./y;

const JWT_SECOND = new RegExp(String.raw`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){8,}\.`, "y");
const JWT_THIRD = new RegExp(`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE})*`, "y");

function isHexDigit(code: number): boolean {
  return (
    (code >= 0x30 && code <= 0x39) ||
    (code >= 0x41 && code <= 0x46) ||
    (code >= 0x61 && code <= 0x66)
  );
}

function isJwtValue(code: number): boolean {
  return (
    (code >= 0x41 && code <= 0x5a) ||
    (code >= 0x61 && code <= 0x7a) ||
    (code >= 0x30 && code <= 0x39) ||
    code === 0x5f ||
    code === 0x2d ||
    code === 0xfffe ||
    code === 0xffff
  );
}

function escapeEndsAt(text: string, end: number): boolean {
  if (end < 6 || text.charCodeAt(end - 6) !== 0x5c || text.charCodeAt(end - 5) !== 0x75) {
    return false;
  }
  for (let at = end - 4; at < end; at++) if (!isHexDigit(text.charCodeAt(at))) return false;
  return true;
}

function percentEndsAt(text: string, end: number): boolean {
  return (
    end >= 3 &&
    text.charCodeAt(end - 3) === 0x25 &&
    isHexDigit(text.charCodeAt(end - 2)) &&
    isHexDigit(text.charCodeAt(end - 1))
  );
}

function parametersEndAt(text: string, end: number): boolean {
  let at = end;
  while (at > 0 && text.charCodeAt(at - 1) >= 0x30 && text.charCodeAt(at - 1) <= 0x3f) at--;
  return at >= 2 && text.charCodeAt(at - 1) === 0x5b && text.charCodeAt(at - 2) === 0xffff;
}

function sequenceEndsAt(text: string, end: number): boolean {
  if (parametersEndAt(text, end)) return true;
  const last = end > 0 ? text.charCodeAt(end - 1) : -1;
  if (last >= 0x40 && last <= 0x7e && parametersEndAt(text, end - 1)) return true;
  return escapeEndsAt(text, end) && parametersEndAt(text, end - 6);
}

function jwtStartAt(text: string, at: number): RegExp | undefined {
  if (sequenceEndsAt(text, at)) return JWT_FIRST_AFTER_SEQUENCE;
  const before = at > 0 ? text.charCodeAt(at - 1) : -1;
  if (before === 0xffff) return JWT_FIRST_AFTER_HELD;
  if (!isJwtValue(before) || percentEndsAt(text, at) || escapeEndsAt(text, at)) {
    return JWT_FIRST_UNHELD;
  }
  return undefined;
}

function matchEnd(pattern: RegExp, text: string, at: number): number {
  pattern.lastIndex = at;
  return pattern.test(text) ? pattern.lastIndex : -1;
}

function jwtEnd(text: string, at: number): number {
  const first = jwtStartAt(text, at);
  if (first === undefined) return -1;
  const afterFirst = matchEnd(first, text, at);
  if (afterFirst === -1) return -1;
  const afterSecond = matchEnd(JWT_SECOND, text, afterFirst);
  return afterSecond === -1 ? -1 : matchEnd(JWT_THIRD, text, afterSecond);
}

function redactJwts(text: string): string {
  let redacted = "";
  let kept = 0;
  for (let at = text.indexOf("eyJ"); at !== -1; ) {
    const end = jwtEnd(text, at);
    if (end === -1) {
      at = text.indexOf("eyJ", at + 1);
      continue;
    }
    redacted += `${text.slice(kept, at)}***`;
    kept = end;
    at = text.indexOf("eyJ", end);
  }
  return `${redacted}${text.slice(kept)}`;
}

const LABELED_WORD = String.raw`(?:[^ "'\\)\]}>,;:.!?]|[\\)\]}>,;:.!?]+[^ "'\\)\]}>,;:.!?])+`;

export const CREDENTIAL_RULES: readonly CredentialRule[] = [
  { name: "url-userinfo", patterns: { "url-userinfo": URL_USERINFO }, redact: redactUserinfo },
  replacing(
    "query-credential",
    /([?&](?:token|key|secret|password|access_token|accesstoken|refresh_token|id_token|auth_token|private_token|api_key|apikey|client_secret|sig|signature|x-amz-security-token|x-amz-signature|x-goog-signature)=)[^ &#"'<>]+/gi,
    "$1***"
  ),
  replacing(
    "connection-string-password",
    /\b(password[ \ufffe\uffff]*=[ \ufffe\uffff]*)(?:(')(?:[^'\\]|\\.)*('?)|[^ &#"'<>]+)/gi,
    "$1$2***$3"
  ),
  replacing(
    "authorization-header",
    /(authorization\\?["']?[ \ufffe\uffff]*[:=][ \ufffe\uffff]*)(?:(\\["'](?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)[^"'\\]+|(["'](?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)(?:[^"'\\]|\\.)+|(\[?(?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)[^)\]}>]+)/gi,
    "$1$2$3$4***"
  ),
  replacing(
    "api-key-header",
    new RegExp(
      String.raw`((?:api-key|application-key|ocp-apim-subscription-key|x-subscription-token)\\?["']?[ \ufffe\uffff]*[:=][ \ufffe\uffff]*\\?["']?)${LABELED_WORD}`,
      "gi"
    ),
    "$1***"
  ),
  replacing(
    "json-member",
    /(\\?["'](?:api_key|access_token)\\?["'][ \ufffe\uffff]*:[ \ufffe\uffff]*\\?["'])[^"'\\]+/gi,
    "$1***"
  ),
  replacing(
    "bearer",
    new RegExp(String.raw`\b(bearer[ \ufffe\uffff]+)${LABELED_WORD}`, "gi"),
    "$1***"
  ),
  replacing(
    "github-token",
    new RegExp(String.raw`\b(gh[pousr]_|github_pat_)(?:[A-Za-z0-9._-]|${HELD_SEQUENCE}){20,}`, "g"),
    "$1***"
  ),
  {
    name: "jwt",
    patterns: {
      "jwt-first-unheld": JWT_FIRST_UNHELD,
      "jwt-first-after-held": JWT_FIRST_AFTER_HELD,
      "jwt-first-after-sequence": JWT_FIRST_AFTER_SEQUENCE,
      "jwt-second": JWT_SECOND,
      "jwt-third": JWT_THIRD,
    },
    redact: redactJwts,
  },
  replacing(
    "prefixed-token",
    new RegExp(
      String.raw`\b(sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){20,}`,
      "g"
    ),
    "$1***"
  ),
  replacing(
    "google-api-key",
    new RegExp(String.raw`\b(AIza)(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){35,}`, "g"),
    "$1***"
  ),
  replacing(
    "aws-access-key-id",
    new RegExp(String.raw`\b(AKIA|ASIA)(?:(?:${HELD_SEQUENCE})*[A-Z0-9]){16}\b`, "g"),
    "$1***"
  ),
];

export const CLEAN_DETAIL_PATTERNS: Readonly<Record<string, RegExp>> = Object.fromEntries([
  ...CREDENTIAL_RULES.flatMap((rule) => Object.entries(rule.patterns)),
  ...HELD_READINGS.map(({ name, pattern }) => [name, pattern] as const),
]);

const MAX_REDACTION_PASSES = 8;

let ruleCharactersHanded = 0;
let trimCharactersHanded = 0;

export function credentialRuleCharacters(): number {
  return ruleCharactersHanded;
}

export function trailingSpaceTrimCharacters(): number {
  return trimCharactersHanded;
}

function redactCredentials(text: string): string {
  let line = text;
  for (let pass = 0; pass < MAX_REDACTION_PASSES; pass++) {
    let next = line;
    for (const rule of CREDENTIAL_RULES) {
      ruleCharactersHanded += next.length;
      next = rule.redact(next);
    }
    if (next === line) break;
    line = next;
  }
  return line;
}

function withoutTrailingSpaces(text: string): string {
  trimCharactersHanded += text.length;
  let end = text.length;
  while (end > 0 && text.charCodeAt(end - 1) === 0x20) end--;
  return text.slice(0, end);
}

function withoutLastCodePoint(text: string): string {
  const last = text.charCodeAt(text.length - 1);
  return text.slice(0, last >= 0xdc00 && last <= 0xdfff && text.length > 1 ? -2 : -1);
}

export function cleanDetail(text: string): string {
  let marked = "";
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    const control =
      code < 0x20 ||
      (code >= 0x7f && code < 0xa0) ||
      code === 0xfffe ||
      code === 0xfdd0 ||
      code === 0xfffd;
    marked += isSpace(code) ? " " : code === 0x9b ? C1_INTRODUCER : control ? HELD : char;
  }
  let redacted = redactCredentials(marked);
  if (marked.includes(HELD) || marked.includes(C1_INTRODUCER)) {
    for (const { pattern, replacement } of HELD_READINGS) {
      const read = redacted.replace(pattern, replacement);
      if (read !== redacted) redacted = redactCredentials(read);
    }
  }
  const line = redacted
    .split(" ")
    .filter((field) => field !== "")
    .join(" ");
  let cut = withoutTrailingSpaces(truncateUtf8(line, MAX_DETAIL_BYTES));
  if (cut.length < line.length) {
    while (redactCredentials(cut) !== cut) {
      const space = cut.lastIndexOf(" ");
      cut = space > 0 ? cut.slice(0, space) : withoutLastCodePoint(cut);
    }
  }
  return cut;
}

export function budgetLabel(ms: number): string {
  return ms % 1_000 === 0 ? `${ms / 1_000} s` : `${ms} ms`;
}

export async function measureCapabilities(
  host: CapabilityHost,
  input: CapabilityInput,
  budgets: CapabilityBudgets = DEFAULT_BUDGETS
): Promise<LegionCapabilityReportBody> {
  const started = Date.now();
  const measuredAt = new Date(started).toISOString();
  const outcomes = new Map<LiveCapability, Outcome>();
  const controllers: AbortController[] = [];
  const checks = LIVE_CAPABILITIES.map(async (name) => {
    const controller = new AbortController();
    controllers.push(controller);
    let reading: (() => string | undefined) | undefined;
    const row: CheckRow = {
      deadline: Date.now() + budgets.checkMs,
      onDeadline: (read) => {
        reading = read;
      },
      missed: () => {
        const said = reading?.();
        const missed = `did not finish within ${budgetLabel(budgets.checkMs)}`;
        return failed(said === undefined ? missed : `${missed}; ${said}`);
      },
    };
    const outcome = await withinBudget(
      CHECKS[name](host, input, controller.signal, row).catch((error: unknown) =>
        failed(firstLine(messageFor(error)))
      ),
      budgets.checkMs,
      () => {
        const missed = row.missed();
        controller.abort();
        return missed;
      }
    );
    outcomes.set(name, outcome);
  });
  await withinBudget(
    Promise.all(checks).then(() => undefined),
    budgets.reportMs,
    () => undefined
  );
  for (const controller of controllers) controller.abort();
  const rows: LegionCapabilityRow[] = LIVE_CAPABILITIES.map((name) => {
    const { ok, detail } =
      outcomes.get(name) ?? failed(`did not finish within ${budgetLabel(budgets.reportMs)}`);
    return { name, ok, detail: cleanDetail(detail) };
  });
  return { measuredAt, elapsedMs: Date.now() - started, rows };
}

async function runCommand(
  command: string,
  args: readonly string[],
  options: RunOptions
): Promise<CommandResult> {
  const child = Bun.spawn([command, ...args], {
    cwd: options.cwd,
    env: options.env === undefined ? process.env : { ...process.env, ...options.env },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
    signal: options.signal,
  });
  const [stdout, stderr] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code: child.exitCode, stdout, stderr };
}

export function ompCapabilityHost(): CapabilityHost {
  const hostSettings = async () =>
    (await import("@oh-my-pi/pi-coding-agent/config/settings")).settings;
  return {
    discoverAgents: async (cwd) => (await import("@oh-my-pi/pi-coding-agent")).discoverAgents(cwd),
    disabledAgents: async () => {
      const [{ cfgTaskDisabledAgents }, settings] = await Promise.all([
        import("@oh-my-pi/pi-coding-agent/task/settings"),
        hostSettings(),
      ]);
      return cfgTaskDisabledAgents.get(settings);
    },
    runSearchQuery: async (args, options) =>
      (await import("@oh-my-pi/pi-coding-agent")).runSearchQuery(args, options),
    loadMCPConfigs: async (cwd) =>
      (await import("@oh-my-pi/pi-coding-agent/mcp/config")).loadAllMCPConfigs(cwd),
    discoverMCPServers: async (cwd) =>
      (await import("@oh-my-pi/pi-coding-agent")).discoverMCPServers(cwd),
    discoverExtensionPaths: async (cwd) => {
      const [{ discoverExtensionPaths }, { cfgDisabledExtensions }, settings] = await Promise.all([
        import("@oh-my-pi/pi-coding-agent/extensibility/extensions/loader"),
        import("@oh-my-pi/pi-coding-agent/extensibility/settings"),
        hostSettings(),
      ]);
      const entries: readonly (string | { readonly path: string })[] = await discoverExtensionPaths(
        [],
        cwd,
        cfgDisabledExtensions.get(settings)
      );
      return entries.map((entry) => (typeof entry === "string" ? entry : entry.path));
    },
    loadSkills: async (cwd) => {
      const [{ loadSkills }, { cfgDisabledExtensions, cfgSkills }, settings] = await Promise.all([
        import("@oh-my-pi/pi-coding-agent"),
        import("@oh-my-pi/pi-coding-agent/extensibility/settings"),
        hostSettings(),
      ]);
      return loadSkills({
        ...cfgSkills.get(settings),
        cwd,
        disabledExtensions: cfgDisabledExtensions.get(settings),
      });
    },
    namesIn: async (directory) => {
      try {
        return await readdir(directory);
      } catch (error) {
        if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) return [];
        throw error;
      }
    },
    kindOf: async (file) => {
      try {
        const stats = await stat(file);
        return stats.isFile() ? "file" : stats.isDirectory() ? "directory" : undefined;
      } catch (error) {
        if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) return undefined;
        throw error;
      }
    },
    run: runCommand,
  };
}
