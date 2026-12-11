import { chmodSync, closeSync, mkdtempSync, openSync, readSync, rmSync } from "node:fs";
import { readdir, stat } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import type { LegionCapabilityReportBody, LegionCapabilityRow } from "@legion/contracts/legion-api";
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors";

/**
 * The six live capability rows a Legion session measures (LEGION-663): what the daemon's
 * `capabilities` table calls `subagents`, `web-search`, `mcp`, `repository-extensions`,
 * `dispatch-envoy-tools` and `github`. Each check proves the capability from inside the session,
 * the way the agent would use it: the `task` tool resolving the agents the role's prompts
 * dispatch, one real web search, the configured MCP servers connecting (a lazy one, which
 * connects only at its first tool call, free of a recorded error), the repository's own
 * extensions and skills loaded, the Envoy tools registered and `dispatch read` answering, and the
 * role's App login through `gh api graphql {viewer{login}}`.
 *
 * This module measures the rows; when a session measures them and sends them on a `claims/ready`
 * of its own is `./capability-schedule`'s — an idle tick of the session's own 5 s interval, never
 * its boot, which measures nothing (INFRA-927).
 *
 * The daemon renders the report and never refuses a session for it, so a failing check is a
 * failing row and never an error its caller has to handle: `measureCapabilities` never throws.
 * Every row's detail leaves cleaned (`cleanDetail`), since a check quotes upstream errors and the
 * report reaches the daemon's unauthenticated state route. Every collaborator a check needs is
 * behind `CapabilityHost`, so a test fakes it; `ompCapabilityHost()` is the production one.
 */

/** The budget of one check; a check still pending at it is a failing row. */
export const CAPABILITY_CHECK_TIMEOUT_MS = 8_000;
/** The budget of the whole report; a row still pending at it is a failing row. */
export const CAPABILITY_REPORT_TIMEOUT_MS = 10_000;
/** The one query the web-search check runs, against a subject every provider answers. */
export const WEB_SEARCH_PROBE_QUERY = "jujutsu version control";

/** The Envoy tools `@sjawhar/pi-envoy` registers (`envoyToolSpecs` in
 * `@legion/envoy-client/tool-contract`): the ten `envoy_*` tools and `slack_post`, each of which
 * the dispatch-envoy-tools check expects among the session's active tools. */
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

/** The live rows, in the daemon's table order (`internal/capabilities`, `Live()`). */
export const LIVE_CAPABILITIES = [
  "subagents",
  "web-search",
  "mcp",
  "repository-extensions",
  "dispatch-envoy-tools",
  "github",
] as const;

export type LiveCapability = (typeof LIVE_CAPABILITIES)[number];

/** What one web search answered, as far as the check reads it. */
export interface SearchQueryResult {
  readonly content?: readonly { readonly type: string; readonly text?: string }[];
  readonly details?: unknown;
}

/** The slice of Oh My Pi's MCP server manager the mcp check drives. */
export interface MCPServerManager {
  waitForPendingConnections(): Promise<void>;
  getConnectionStatus(name: string): string;
  disconnectAll(): Promise<void>;
}

/** What a finished child command left: its exit code (null when a signal ended it), and both
 * streams in full. */
export interface CommandResult {
  readonly code: number | null;
  readonly stdout: string;
  readonly stderr: string;
}

/** The options of one child command (`CapabilityHost.run`, `runCommand`), which the tests'
 * fake hosts are handed too. */
export interface RunOptions {
  readonly cwd: string;
  readonly signal: AbortSignal;
  readonly env?: Readonly<Record<string, string>>;
}

/**
 * Every collaborator a check needs: Oh My Pi's own discovery and search functions, its settings,
 * the two child commands, and the reads of the workspace the repository-extensions check walks.
 * The production host (`ompCapabilityHost`) reaches each lazily; a test fakes the whole object, so
 * no check of a faked host waits on the machine's disk. Every member answers a promise, since the
 * production ones load their module or read the disk first.
 */
export interface CapabilityHost {
  /** `discoverAgents(cwd)`: the task agents the `task` tool resolves in this workspace. */
  readonly discoverAgents: (
    cwd: string
  ) => Promise<{ readonly agents: readonly { readonly name: string }[] }>;
  /** The `task.disabledAgents` setting (`cfgTaskDisabledAgents.get(settings)`). */
  readonly disabledAgents: () => Promise<readonly string[]>;
  /** `runSearchQuery`: one web search through the session's configured provider. */
  readonly runSearchQuery: (
    args: { readonly query: string; readonly limit: number },
    options: { readonly sessionId?: string; readonly signal: AbortSignal }
  ) => Promise<SearchQueryResult>;
  /** `loadAllMCPConfigs(cwd)`: every configured MCP server by name, and the file each came from. */
  readonly loadMCPConfigs: (cwd: string) => Promise<{
    readonly configs: Readonly<Record<string, unknown>>;
    readonly sources: Readonly<Record<string, { readonly path: string }>>;
  }>;
  /** `discoverMCPServers(cwd)`: a manager connecting to every configured server, and the errors
   * the connections raised. */
  readonly discoverMCPServers: (
    cwd: string
  ) => Promise<{ readonly manager: MCPServerManager; readonly errors: readonly unknown[] }>;
  /** The `path` of each entry `discoverExtensionPaths([], cwd, disabled)` answers: the module path
   * of every extension Oh My Pi would load for this workspace. */
  readonly discoverExtensionPaths: (cwd: string) => Promise<readonly string[]>;
  /** `loadSkills({...skills settings, cwd, disabledExtensions})`: every skill it loads. */
  readonly loadSkills: (
    cwd: string
  ) => Promise<{ readonly skills: readonly { readonly filePath: string }[] }>;
  /** The names in `directory`, or none where there is no such directory. */
  readonly namesIn: (directory: string) => Promise<readonly string[]>;
  /** What `file` is: a file, a directory, or neither (absent, or another kind). */
  readonly kindOf: (file: string) => Promise<"file" | "directory" | undefined>;
  /** One child command resolved on PATH, run in `cwd`, ended by `signal`, with `env`'s names set
   * over the process's own environment where it is given. */
  readonly run: (
    command: string,
    args: readonly string[],
    options: RunOptions
  ) => Promise<CommandResult>;
}

/** What the checks measure against: the pane's workspace and session, the claim's issue, the
 * agents the role's prompts dispatch (the registration's `promptAgents`), and the host's tool
 * surface as `session_start` sees it. */
export interface CapabilityInput {
  readonly cwd: string;
  readonly sessionId: string;
  readonly issue: string;
  readonly promptAgents: readonly string[];
  readonly activeTools: readonly string[];
  /** Whether the host exposes `pi.agents`, the extension API the `task` tool's agents live behind. */
  readonly agentsExposed: boolean;
}

/** The two budgets; a test shortens them. */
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

/** What a check is told of its own row beside its signal: when the check's budget ends, in Unix
 * milliseconds, where it leaves a reading its deadline adds to the row's detail, and the row's
 * miss. */
interface CheckRow {
  readonly deadline: number;
  /** `read` is called each time the row reads its miss (`missed`): from the row's own timer at
   * the check's deadline, before its signal aborts, and from the check itself, which may read its
   * miss once its work has ended. Where the timer read it first, the abort ends the check's work
   * and the check can read it again, so `read` can run twice for one row, the second outcome
   * thrown away, and a reading with a side effect must bear a second run. A text it answers
   * follows the missed budget in the detail, after `; `. A check that leaves none, and one whose
   * reading answers undefined, reads the missed budget alone. */
  onDeadline(read: () => string | undefined): void;
  /** The outcome the row reads when its budget runs out, the missed budget and then what the
   * deadline's reading answers, read now: the one the row's own timer gives a check still running
   * at its deadline, for a check whose work another party ended at that deadline. */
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

/** The first line of `text`, without surrounding blank lines. */
function firstLine(text: string): string {
  return text.trim().split("\n", 1)[0] ?? "";
}

/** A command's failure as its first stderr line, else its exit code. */
function commandFailure(result: CommandResult): string {
  return firstLine(result.stderr) || `exit code ${result.code ?? "none"}`;
}

/** The first executable `name` on `process.env.PATH`, or `name` itself when none is. */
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

/** The error `discoverMCPServers` recorded for `name`, when its `errors` carry one. Oh My Pi
 * records `{path: "mcp:<name>", error}`; a `server` or `name` member and a `message` are read the
 * same way, and anything else naming the server is quoted whole. */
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
  // The session's own MCP clients are the host's; these are a second, short-lived set, torn down
  // when the check ends and when its budget aborts it, so a server that never finishes connecting
  // leaves no client running for the session's lifetime. The listener covers an abort after the
  // manager exists; the line after it, one that came while the manager was still being made,
  // which no listener added since can hear.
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
    const lazy: string[] = [];
    const unconnected: string[] = [];
    const located = (name: string) => {
      const source = sources[name]?.path;
      return source === undefined ? name : `${name} (${path.relative(input.cwd, source)})`;
    };
    for (const name of configured) {
      const status = manager.getConnectionStatus(name);
      if (status === "connected") {
        connected.push(located(name));
        continue;
      }
      // Oh My Pi connects a server configured `lazy: true` at its first tool call, which the check
      // never makes, so its status reads `disconnected` while nothing is wrong with it. One it
      // recorded an error for (a configuration it refused) is broken, not dormant.
      const config = configs[name];
      const lazyConfig =
        typeof config === "object" && config !== null && "lazy" in config && config.lazy === true;
      const error = mcpErrorFor(errors, name);
      if (error === undefined && lazyConfig) lazy.push(located(name));
      else unconnected.push(`${name} (${error ?? `status ${status}`})`);
    }
    const usable = [
      ...(connected.length === 0 ? [] : [`connected: ${connected.join(", ")}`]),
      ...(lazy.length === 0 ? [] : [`lazy: ${lazy.join(", ")}`]),
    ];
    if (unconnected.length === 0) return ok(usable.join("; "));
    return failed([`not connected: ${unconnected.join(", ")}`, ...usable].join("; "));
  } finally {
    signal.removeEventListener("abort", tearDown);
    await tearDown();
  }
};

const EXTENSION_MODULE = /\.(?:ts|js|mjs|cjs)$/;
const EXTENSION_INDEXES = ["index.ts", "index.js", "index.mjs", "index.cjs"];
const SKILL_DIRECTORIES = [path.join(".omp", "skills"), path.join(".claude", "skills")];

interface RepositoryEntry {
  /** Absolute. */
  readonly path: string;
  /** A directory extension: discovered when a discovered module path is inside it. */
  readonly directory: boolean;
}

/** What the repository carries for Oh My Pi to load: `.omp/extensions/` modules (a file, or a
 * directory with an index), and the `SKILL.md` of each `.omp/skills/*` and `.claude/skills/*`,
 * read through the host. */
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

/** The one line `legion gh` writes to the step file the row names (cmd/legion's ghSteps): the
 * step it started last, one of its six in their order, and the milliseconds since it started, as
 * Go's `%d` writes them. */
const GH_STEP_LINE = /^(config|help|check|visibility|rules|gh) (0|[1-9][0-9]*)\n$/;
/** The longest step file the row reads, in bytes: a step's line is far shorter. */
const GH_STEP_FILE_MAX_BYTES = 64;
const GH_NO_STEP = "legion gh wrote no step";

/** A directory of mode 0700 of the row's own under the temporary directory, for `legion gh`'s
 * step file, or undefined where none can be made, and the row then names no step file. It is made
 * and removed synchronously: the deadline that reads and removes it is itself synchronous, and the
 * call then starts in the same turn as the check, before the check's budget is counting. */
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

/** `directory` removed with all it holds; a failure to remove it is ignored, since the row's
 * outcome does not rest on it. */
function removeStepDirectory(directory: string): void {
  try {
    rmSync(directory, { recursive: true, force: true });
  } catch {
    // A directory left behind holds a step line and nothing else.
  }
}

/** The step the file at `file` names, as the row's detail says it, or GH_NO_STEP where there is no
 * such file, or it is longer than GH_STEP_FILE_MAX_BYTES, or it is not exactly one step's line.
 * It reads at most one byte past the bound, so a file of any size costs the deadline one read. */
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

/** Where `checkGitHub` runs its command: a directory that is no git repository, so the `legion gh`
 * wrapper names no owner and uses `GH_CONFIG_DIR`, the issue owner's directory
 * (`packages/daemon/cmd/legion/gh.go`, `runGh`; `packages/daemon/internal/ghroute/remotes.go`,
 * `ReadGitRemotes` answers none outside a repository). From the workspace, remotes naming two
 * owners — every fork checkout has `origin` and `upstream` — would turn this credential row into
 * the wrapper's argument refusal. */
const GITHUB_PROBE_CWD = "/";

/** The role's own GitHub identity through GraphQL `viewer`, never REST `GET /user`: a role's `gh`
 * runs on its App's installation token, which GitHub answers `GET /user` to with 403 "Resource not
 * accessible by integration". `{viewer{login}}` reads the bot login instead.
 *
 * A role's gh is `legion gh`, and the row hands it two names of its own (cmd/legion's runGh),
 * which change neither the command nor its argv. LEGION_GH_STEP_FILE names a file in a directory
 * of mode 0700 the row makes, where `legion gh` writes the step it is in as each starts: a call
 * still running at the row's deadline reads `did not finish within 8 s; at <step>, <ms> ms after
 * legion gh started`, or `…; legion gh wrote no step`, so a miss says where its time went, and so
 * does a call that fails at or after that deadline. The row removes the directory when the call
 * ends or at its deadline, whichever comes first. LEGION_GH_DEADLINE is the row's own deadline, in
 * Unix milliseconds, so the leak guard in `legion gh` waits for no rate-limit reset the row would
 * not see the end of; `legion gh` also stops the guard's children there, and exits 2. */
const checkGitHub: Check = async (host, _input, signal, row) => {
  const stepDirectory = makeStepDirectory();
  const env: Record<string, string> = { LEGION_GH_DEADLINE: String(row.deadline) };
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
  try {
    const result = await host.run(
      "gh",
      ["api", "graphql", "-f", "query={viewer{login}}", "--jq", ".data.viewer.login"],
      { cwd: GITHUB_PROBE_CWD, signal, env }
    );
    if (result.code !== 0) {
      // A call that failed at or after the deadline reads as the row's miss, whatever ended it,
      // which this branch does not ask: `legion gh` may have stopped it at that deadline
      // (LEGION_GH_DEADLINE) before the row's own timer fired, since that timer started only once
      // the call had been started; the timer's abort may have ended it, where the row has taken
      // its miss already and this one is thrown away; or it may have failed on its own that late.
      // It reads as that timer's miss, with the step read now: the reading reads the step and
      // removes the directory itself, so the `finally` below finds nothing left to remove.
      if (Date.now() >= row.deadline) return row.missed();
      return failed(`gh viewer login failed: ${commandFailure(result)}`);
    }
    return ok(`gh viewer login: ${result.stdout.trim()}`);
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

/** The longest detail a row carries, in UTF-8 bytes: the daemon's `capabilities.MaxReportDetail`. */
export const MAX_DETAIL_BYTES = 1024;

/** What `cleanDetail` holds a control character as while it redacts, what it holds U+009B as, and
 * what its second reading holds a control sequence's introducer as: the daemon's `held`,
 * `c1Introducer` and `opener`. */
const HELD = "\uffff";
const C1_INTRODUCER = "\ufffe";
const OPENER = "\ufdd0";

/** `cleanDetail`'s readings of held text after the first, in order: the daemon's `heldReadings`,
 * whose second takes no `.` as an intermediate, since it separates a JWT's segments. Each is named
 * for the analyzer rows of `capability-report-patterns.test.ts` (`CLEAN_DETAIL_PATTERNS`). */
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

/** `C1_INTRODUCER`, `OPENER`, held alone, or a held escape with the `[`, parameters and final byte
 * that complete a control sequence: the daemon's `heldSequence`, as regular-expression source. */
const HELD_SEQUENCE = String.raw`\ufffe|\ufdd0|\uffff(?:\[[0-?]*[@-~])?`;

/** `HELD_SEQUENCE` without `OPENER`: what a JWT's first segment runs across, the daemon's
 * `jwtFirstHeldSequence`. */
const JWT_FIRST_HELD_SEQUENCE = String.raw`\ufffe|\uffff(?:\[[0-?]*[@-~])?`;

/** Go's `unicode.IsSpace`, the space runes the daemon's cleanup splits on. */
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

/** `text` cut to at most `max` UTF-8 bytes on a character boundary. */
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

/** One credential shape `cleanDetail` replaces: the shared fixture's name for it (`pattern` in
 * `capability-redaction.json`), every regular expression it runs, by name, and the text with every
 * credential of that shape redacted. */
export interface CredentialRule {
  readonly name: string;
  readonly patterns: Readonly<Record<string, RegExp>>;
  readonly redact: (text: string) => string;
}

/** The rule that replaces every match of `pattern` with `replacement`. */
function replacing(name: string, pattern: RegExp, replacement: string): CredentialRule {
  return {
    name,
    patterns: { [name]: pattern },
    redact: (text) => text.replace(pattern, replacement),
  };
}

/** The userinfo rule's pattern: a scheme, `://` and a userinfo up to its `@`; or else the whole run
 * of scheme characters a search starts in, which `redactUserinfo` gives back as it is. That second
 * branch is what starts the rule only where a run of scheme characters starts: the next search
 * begins after the run, never inside it, so no run is read once per character in it. It takes the
 * place of a look-behind for a scheme character, which recheck's automaton checker cannot read. */
const URL_USERINFO = /([0-9+.-]*[a-z][a-z0-9+.-]*:\/\/)[^ /?#]+@|[a-z0-9+.-]+/gi;

/** `text` with every URL's userinfo replaced by `***`, its scheme kept. */
function redactUserinfo(text: string): string {
  return text.replace(URL_USERINFO, (match, scheme: string | undefined) =>
    scheme === undefined ? match : `${scheme}***@`
  );
}

/** A JWT's first segment and the dot that ends it, from each of its three starts, each read only
 * at the `eyJ` it starts on (`jwtStartAt` says which, from the text before it): a first segment
 * that runs across a `JWT_FIRST_HELD_SEQUENCE`; one right after held, which crosses no held
 * character and no opener, only a C1 introducer; and one right after a held `[`, its parameters
 * and an optional final byte or `\uXXXX`, which holds a C1 introducer and crosses nothing else
 * held. */
const JWT_FIRST_UNHELD = new RegExp(
  String.raw`eyJ(?:[A-Za-z0-9_-]|${JWT_FIRST_HELD_SEQUENCE}){8,}\.`,
  "y"
);
const JWT_FIRST_AFTER_HELD = /eyJ(?:[A-Za-z0-9_-]|\ufffe){8,}\./y;
const JWT_FIRST_AFTER_SEQUENCE = /eyJ[A-Za-z0-9_-]*\ufffe(?:[A-Za-z0-9_-]|\ufffe)*\./y;

/** A JWT's second segment and the dot that ends it, and its third segment. No segment reads a
 * dot, so each ends at the one dot that can follow it, and reading the three one after another
 * matches what one pattern of all three would. */
const JWT_SECOND = new RegExp(String.raw`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){8,}\.`, "y");
const JWT_THIRD = new RegExp(`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE})*`, "y");

/** Whether `code` is a hexadecimal digit, `0`–`9`, `A`–`F` or `a`–`f`. */
function isHexDigit(code: number): boolean {
  return (
    (code >= 0x30 && code <= 0x39) ||
    (code >= 0x41 && code <= 0x46) ||
    (code >= 0x61 && code <= 0x66)
  );
}

/** Whether `code` is a character a JWT's first segment reads as its own: a base64url character,
 * held or a C1 introducer. */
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

/** Whether a `\uXXXX` escape ends at `end` in `text`. */
function escapeEndsAt(text: string, end: number): boolean {
  if (end < 6 || text.charCodeAt(end - 6) !== 0x5c || text.charCodeAt(end - 5) !== 0x75) {
    return false;
  }
  for (let at = end - 4; at < end; at++) if (!isHexDigit(text.charCodeAt(at))) return false;
  return true;
}

/** Whether a percent escape (`%` and two hexadecimal digits) ends at `end` in `text`. */
function percentEndsAt(text: string, end: number): boolean {
  return (
    end >= 3 &&
    text.charCodeAt(end - 3) === 0x25 &&
    isHexDigit(text.charCodeAt(end - 2)) &&
    isHexDigit(text.charCodeAt(end - 1))
  );
}

/** Whether a held `[` and its parameters (`0`–`?`) end at `end` in `text`. A `[` is no parameter,
 * so the parameters are the whole run of them before `end`. */
function parametersEndAt(text: string, end: number): boolean {
  let at = end;
  while (at > 0 && text.charCodeAt(at - 1) >= 0x30 && text.charCodeAt(at - 1) <= 0x3f) at--;
  return at >= 2 && text.charCodeAt(at - 1) === 0x5b && text.charCodeAt(at - 2) === 0xffff;
}

/** Whether a held `[` and its parameters, then a final byte (`@`–`~`), a `\uXXXX` escape or
 * nothing, end at `end` in `text`. */
function sequenceEndsAt(text: string, end: number): boolean {
  if (parametersEndAt(text, end)) return true;
  const last = end > 0 ? text.charCodeAt(end - 1) : -1;
  if (last >= 0x40 && last <= 0x7e && parametersEndAt(text, end - 1)) return true;
  return escapeEndsAt(text, end) && parametersEndAt(text, end - 6);
}

/** The JWT rule's first segment that may read the `eyJ` at `at` in `text`, as the text before it
 * allows, or undefined where none may. At most one does: after a held `[` and its parameters
 * (`sequenceEndsAt`), only `JWT_FIRST_AFTER_SEQUENCE`; right after held, only
 * `JWT_FIRST_AFTER_HELD`; and `JWT_FIRST_UNHELD` after neither, where no value character stands
 * right before `eyJ` or a percent or `\uXXXX` escape ends there. */
function jwtStartAt(text: string, at: number): RegExp | undefined {
  if (sequenceEndsAt(text, at)) return JWT_FIRST_AFTER_SEQUENCE;
  const before = at > 0 ? text.charCodeAt(at - 1) : -1;
  if (before === 0xffff) return JWT_FIRST_AFTER_HELD;
  if (!isJwtValue(before) || percentEndsAt(text, at) || escapeEndsAt(text, at)) {
    return JWT_FIRST_UNHELD;
  }
  return undefined;
}

/** Where the sticky `pattern`, read at `at` in `text`, ends, or -1 where it does not match there. */
function matchEnd(pattern: RegExp, text: string, at: number): number {
  pattern.lastIndex = at;
  return pattern.test(text) ? pattern.lastIndex : -1;
}

/** Where the JWT that starts at `at` in `text` ends, or -1 where none starts there. */
function jwtEnd(text: string, at: number): number {
  const first = jwtStartAt(text, at);
  if (first === undefined) return -1;
  const afterFirst = matchEnd(first, text, at);
  if (afterFirst === -1) return -1;
  const afterSecond = matchEnd(JWT_SECOND, text, afterFirst);
  return afterSecond === -1 ? -1 : matchEnd(JWT_THIRD, text, afterSecond);
}

/** `text` with every JWT replaced by `***`, searched as a global regular expression is: at each
 * `eyJ` from where the last JWT ended, from the one start the text before it allows. */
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

/** The value of the API-key and bare bearer rules, as the daemon's `labeledWord`, whose comment
 * explains it: the word after the label up to the next space or quote, held markers included,
 * whatever its shape, except a trailing run of backslashes, closing brackets and the punctuation
 * `,;:.!?`, which stays outside the word where only a space, a quote or the line's end follows it.
 * So a quoted value keeps its closing quote, a word keeps the punctuation of the sentence after it
 * (`Bearer ***, retrying`), a header the Authorization rule masked keeps its closing bracket and
 * the text after it where only that punctuation or a space follows the bracket (`): 401`), and a
 * word made only of such characters is not masked. A run that any other character follows is
 * masked with the word (a URL's `://`, `ab).x`, `ab).)x`), a masked header's bracket glued to
 * anything else among them (`)\n401`), whose tail is then lost: where the word's end is in doubt
 * the rule masks too much and never too little. Only the run's alternative takes a character of
 * the run, and the run shares no character with the one that must follow it, so the word reads
 * each run once, from the character that starts it: JavaScriptCore backtracks, where the daemon's
 * RE2 does not, and an alternative that could start inside a run would read that run once per
 * start. */
const LABELED_WORD = String.raw`(?:[^ "'\\)\]}>,;:.!?]|[\\)\]}>,;:.!?]+[^ "'\\)\]}>,;:.!?])+`;

/**
 * The credential shapes `cleanDetail` replaces, as the daemon's `credentialRules` in
 * `packages/daemon/internal/capabilities` and in its order, which its comment explains. The shared
 * fixture is the fixed list of the shapes they cover, each with an example; a secret that no named
 * pattern marks, such as a positional argument (`mysql -p hunter2`, `curl -u user:pw`), is not
 * masked. A value class runs across a `HELD_SEQUENCE`, and a separator takes a space or `HELD`. The
 * userinfo rule starts only where a run of scheme characters starts. After an API-key label or a
 * bare `Bearer`, the word up to the next space or quote is masked (`LABELED_WORD`, which says what
 * it leaves outside), whatever its shape, so a URL there reads `Bearer ***` with or without a
 * userinfo. The JWT rule starts nowhere its first segment's class could have run on from: not
 * after held, a C1 introducer or a value character, and not after a held `[` and its parameters,
 * followed by any final byte or by a `\uXXXX` escape whose backslash is that final byte. It may
 * start after an opener, which its first segment does not run across, and right after a percent or
 * `\u` escape that no held sequence closes. It may also start right after held when its first
 * segment crosses no held character and no opener, only a C1 introducer, and right after a held
 * `[`, its parameters and an optional final byte or `\uXXXX` when its first segment holds a C1
 * introducer and crosses nothing else held, as the daemon's comment explains. These segments stop
 * at the next held character, and a first segment ends at its one dot, so no start reads another's
 * run: JavaScriptCore backtracks, where the daemon's RE2 does not, and a start inside a run its
 * first segment reads through would read that run once per start. The two rules that look at the
 * text before a start read it in code (`redactUserinfo`, `redactJwts`) rather than in a
 * look-behind, so recheck's automaton checker reads every pattern here
 * (`capability-report-patterns.test.ts`).
 */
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

/** Every regular expression `cleanDetail` runs, by name: each rule's and each held reading's. The
 * analyzer rows of `capability-report-patterns.test.ts` read each one; its trailing-space trim
 * runs none (`withoutTrailingSpaces`). */
export const CLEAN_DETAIL_PATTERNS: Readonly<Record<string, RegExp>> = Object.fromEntries([
  ...CREDENTIAL_RULES.flatMap((rule) => Object.entries(rule.patterns)),
  ...HELD_READINGS.map(({ name, pattern }) => [name, pattern] as const),
]);

/** The most passes `redactCredentials` makes: the daemon's `maxRedactionPasses`. */
const MAX_REDACTION_PASSES = 8;

/**
 * The work `cleanDetail` has done in this process, counted where it is spent, so a test holds it
 * to the length of the detail rather than to the time it took: each character a rule's pass is
 * handed (`redactCredentials`), and each character its trailing-space trim is handed
 * (`withoutTrailingSpaces`). A step a regular expression takes inside one pass is not counted,
 * because JavaScriptCore counts none; recheck's reading of each pattern is what holds a pass
 * linear (`capability-report-patterns.test.ts`).
 */
let ruleCharactersHanded = 0;
let trimCharactersHanded = 0;

/** How many characters the passes of `CREDENTIAL_RULES` have been handed in this process. */
export function credentialRuleCharacters(): number {
  return ruleCharactersHanded;
}

/** How many characters `cleanDetail`'s trailing-space trim has been handed in this process. */
export function trailingSpaceTrimCharacters(): number {
  return trimCharactersHanded;
}

/** `text` with every `CREDENTIAL_RULES` match replaced, rule by rule, pass after pass until a pass
 * changes nothing (at most `MAX_REDACTION_PASSES`), as the daemon's `redactCredentials` does. */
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

/** `text` without its trailing spaces: the daemon's `strings.TrimRight(cut, " ")`. It reads back
 * from the end once, where the pattern `/ +$/` it replaces starts a scan at every space of a run,
 * which recheck reads as quadratic. */
function withoutTrailingSpaces(text: string): string {
  trimCharactersHanded += text.length;
  let end = text.length;
  while (end > 0 && text.charCodeAt(end - 1) === 0x20) end--;
  return text.slice(0, end);
}

/** `text` without its last code point, a surrogate pair's two halves together. */
function withoutLastCodePoint(text: string): string {
  const last = text.charCodeAt(text.length - 1);
  return text.slice(0, last >= 0xdc00 && last <= 0xdfff && text.length > 1 ? -2 : -1);
}

/**
 * A detail as the daemon's `cleanDetail` (`packages/daemon/internal/capabilities`) keeps it, in its
 * steps, which its comment explains, and held to the same shared fixture: one line, every
 * credential redacted, cut at 1024 UTF-8 bytes. Every space rune is a space, U+009B is held as
 * `C1_INTRODUCER`, and every other control character (and each marker itself) is held; the rules
 * run on that, then, when anything was held, on each of `HELD_READINGS` in turn, each time until a
 * pass changes nothing. After a cut, trailing space goes, then trailing words, and within a last
 * word trailing characters, while the rules would still change what is left, but never the last
 * character; so cleaning what this returns gives it back unchanged, and a cut never empties a
 * detail that had text. The daemon cleans the report again, which leaves it as it is; this copy
 * keeps a credential inside the pod when the daemon is a contract-21 release from before that
 * cleaning (legion-v11.5.0, v11.5.1).
 */
export function cleanDetail(text: string): string {
  let marked = "";
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    // Go's unicode.IsControl (C0, DEL and C1), the three markers themselves, and the replacement
    // character an invalid UTF-8 byte decodes to.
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

/** A budget as a message reads it: `8 s` for a whole number of seconds, else the milliseconds.
 * Exported so the schedule's send bound writes its timeout the same way this module's checks
 * write theirs (`./capability-schedule`). */
export function budgetLabel(ms: number): string {
  return ms % 1_000 === 0 ? `${ms / 1_000} s` : `${ms} ms`;
}

/** `work`'s answer, or `onDeadline()` once `ms` have passed without one. */
async function withinBudget<T>(work: Promise<T>, ms: number, onDeadline: () => T): Promise<T> {
  const deadline = Promise.withResolvers<T>();
  const timer = setTimeout(() => deadline.resolve(onDeadline()), ms);
  try {
    return await Promise.race([work, deadline.promise]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * Measures the six live rows concurrently: each check under `budgets.checkMs` (its signal is
 * aborted at the deadline), the whole report under `budgets.reportMs`. A check that throws, or
 * is still pending at its deadline, is a failing row with the reason; the function itself never
 * throws. A check is told its own deadline, and may leave a reading, which runs each time the row
 * reads its miss: from the row's timer at the deadline, before it aborts the check's signal, or
 * from the check itself (`CheckRow.missed`). What it answers follows the missed budget in the
 * detail (`CheckRow`): the `github` row's names the step `legion gh` was in, and that row reads a
 * call that exited non-zero at or after the deadline as the same miss, whatever ended the call.
 * Every row's detail is cleaned here (`cleanDetail`), the one place every check's outcome passes,
 * so no branch of a check quotes a credential into the report. `measuredAt` is when the measuring
 * started, `elapsedMs` how long it took, and the rows are in `LIVE_CAPABILITIES` order.
 */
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
        // Read before the abort, which ends the check's work, so the reading is of the moment
        // the budget ran out.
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

/** `command` run from PATH in `cwd`, ended by `signal`, with `env`'s names over the process's own
 * environment, and both streams read in full. */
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

/**
 * The production host: Oh My Pi's own modules, the workspace on disk, and the pane's `dispatch`
 * and `gh`.
 *
 * Every `@oh-my-pi/pi-coding-agent` import below is a lazy, string-literal `import()`, and must
 * stay one: the package and its subpaths exist only inside Oh My Pi's bundle, whose loader
 * resolves a bare specifier of it only when written as a string literal (a variable specifier
 * fails with "Cannot find package"), and a top-level import of a subpath would fail `bun test`
 * and every non-Legion session this entry loads in, which never measure. Loaded here, the
 * modules are reached only inside a Legion session, at measurement time.
 */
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
      // The host answers one `{path, scope}` entry per extension, and a host before
      // 18.18.6-sami.20261124-152326 a bare path; the check reads the path alone.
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
