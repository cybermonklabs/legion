// A served session: real Claude Code under the release `legion claude-bridge`, launched with the
// command line and environment a Legion launch gives it (internal/claudelaunch: Argv, MCPConfig,
// Environment), the claude-envoy server and the role plugins of the implementer, the session's
// envoy.json naming the run's listener and Dispatch, the bridge's held reports on the agent
// token (DISPATCH_URL, DISPATCH_TOKEN_FILE), and the journal in the session store through the
// store proxy (OMP_SESSION_STORAGE=sql, OMP_SESSION_SQL_DSN_FILE). The driver stands where
// `legion worker-shim` stands: it holds the bridge's stdin open and keeps its frames, and it
// stamps each line of the bridge's stderr with the time it read it.
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { type FileSink, SQL } from "bun";
import { field, jsonLines, type RunRecord, type Stack, sleep, waitFor } from "./served-rows-stack";
import type { StoreProxy } from "./served-rows-store";
import { alive, type OwnedProcess, processStart } from "./session-recovery-host";

export interface SessionOptions {
  pin: string;
  // The journal in the session store as well as its local file (the default), or in the file alone.
  store?: boolean;
  // The capture on (the default), or off: a project setting that names ANTHROPIC_BASE_URL, which
  // the bridge's coverage check reads as a bypass, so Claude Code calls its model directly.
  capture?: boolean;
}

export interface StderrLine {
  at: number;
  line: string;
}

let launches = 0;

function stat(pid: number): { ppid: number; state: string } | undefined {
  try {
    const text = readFileSync(`/proc/${pid}/stat`, "utf8");
    const rest = text.slice(text.lastIndexOf(") ") + 2).split(" ");
    return { state: rest[0] as string, ppid: Number(rest[1]) };
  } catch {
    return undefined;
  }
}

function argv(pid: number): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean);
  } catch {
    return [];
  }
}

function exe(pid: number): string {
  try {
    return readlinkSync(`/proc/${pid}/exe`).replace(/ \(deleted\)$/, "");
  } catch {
    return "";
  }
}

/** Every live process below `pid`, by parent, nearest first. */
function descendants(pid: number): number[] {
  const children = new Map<number, number[]>();
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name)) continue;
    const info = stat(Number(name));
    if (!info || info.state === "Z") continue;
    const list = children.get(info.ppid) ?? [];
    list.push(Number(name));
    children.set(info.ppid, list);
  }
  const found: number[] = [];
  const queue = [pid];
  while (queue.length > 0) {
    const next = queue.shift() as number;
    for (const child of children.get(next) ?? []) {
      found.push(child);
      queue.push(child);
    }
  }
  return found;
}

function owned(pid: number): OwnedProcess | undefined {
  const start = processStart(pid);
  return start === undefined ? undefined : { pid, start };
}

export class Session {
  readonly id: string;
  readonly dir: string;
  readonly config: string;
  readonly home: string;
  readonly cwd: string;
  readonly tmp: string;
  readonly pluginData: string;
  readonly stderr: StderrLine[] = [];
  bridge: OwnedProcess | undefined;
  generation = 0;
  private stdin: FileSink | undefined;
  private exited: Promise<number> | undefined;
  private providerUrl = "";

  constructor(
    private readonly stack: Stack,
    private readonly store: StoreProxy,
    private readonly record: RunRecord,
    readonly options: SessionOptions,
    readonly evidence: string
  ) {
    this.id = crypto.randomUUID();
    this.dir = join(stack.work, `s${++launches}`);
    this.home = join(this.dir, "h");
    this.config = join(this.dir, "c");
    this.cwd = join(this.dir, "w");
    this.tmp = join(this.dir, "t");
    this.pluginData = join(this.dir, "p");
    for (const directory of [this.home, this.config, this.cwd, this.tmp, this.pluginData])
      mkdirSync(directory, { recursive: true, mode: 0o700 });
  }

  get claudeBinary(): string {
    const pinned = this.stack.claude[this.options.pin];
    if (!pinned) throw new Error(`the run fetched no Claude Code ${this.options.pin}`);
    return pinned.path;
  }

  get journalPath(): string {
    return join(this.config, "legion-bridge", `${this.id}.jsonl`);
  }

  /** The transcript Claude Code writes, `<config>/projects/<cwd>/<session>.jsonl`, once it exists. */
  get transcriptPath(): string | undefined {
    const projects = join(this.config, "projects");
    if (!existsSync(projects)) return undefined;
    for (const project of readdirSync(projects)) {
      const file = join(projects, project, `${this.id}.jsonl`);
      if (existsSync(file)) return file;
    }
    return undefined;
  }

  /** Writes the session's files: envoy.json, the MCP document, the system prompt and, with the
   *  capture off, the project setting that turns it off. */
  prepare(providerUrl: string): void {
    const read = (file: string) => readFileSync(file, "utf8").trim();
    writeFileSync(
      join(this.config, "envoy.json"),
      JSON.stringify({
        envoy: {
          url: this.stack.envoy,
          natsUrls: [this.stack.nats],
          token: read(this.stack.envoyTokenFile),
        },
        dispatch: {
          enabled: true,
          serverUrl: this.stack.dispatch,
          token: read(this.stack.agentTokenFile),
        },
      }),
      { mode: 0o600 }
    );
    writeFileSync(
      join(this.config, "mcp.json"),
      JSON.stringify({
        mcpServers: {
          legion: {
            command: this.stack.bun,
            args: [join(this.stack.plugin, "dist/envoy-channel.js")],
            env: { CLAUDE_PLUGIN_DATA: this.pluginData },
          },
        },
      }),
      { mode: 0o600 }
    );
    writeFileSync(
      join(this.dir, "prompt.md"),
      "You are the implementer of a Legion served-stack proof. Answer each message in one line.\n"
    );
    if (this.options.capture === false) {
      mkdirSync(join(this.cwd, ".claude"), { recursive: true });
      writeFileSync(
        join(this.cwd, ".claude", "settings.json"),
        JSON.stringify({ env: { ANTHROPIC_BASE_URL: providerUrl } })
      );
    }
    if (this.options.store !== false)
      this.store.writeDsnFile(this.stack.storeDsn, join(this.dir, "store.dsn"));
    this.providerUrl = providerUrl;
  }

  /** The `claude` command line claudelaunch.Argv builds for the implementer, fresh or resumed. */
  private claudeArgv(resume: boolean): string[] {
    const roles = join(this.stack.plugin, "legion", "roles", "implementer");
    return [
      this.claudeBinary,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--replay-user-messages",
      "--thinking-display",
      "summarized",
      "--permission-mode",
      "bypassPermissions",
      "--strict-mcp-config",
      "--mcp-config",
      join(this.config, "mcp.json"),
      "--plugin-dir",
      this.stack.plugin,
      ...["legion", "superpowers", "compound-engineering"].flatMap((plugin) => [
        "--plugin-dir",
        join(roles, plugin),
      ]),
      resume ? "--resume" : "--session-id",
      this.id,
      "--append-system-prompt-file",
      join(this.dir, "prompt.md"),
    ];
  }

  private environment(): Record<string, string> {
    const env: Record<string, string> = {
      PATH: process.env.PATH ?? "/usr/bin:/bin",
      HOME: this.home,
      TMPDIR: this.tmp,
      XDG_RUNTIME_DIR: this.tmp,
      LEGION_E2E_RUN: this.stack.work,
      CLAUDE_CONFIG_DIR: this.config,
      CLAUDE_CODE_DISABLE_CRON: "1",
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: "SRV-1",
      ENVOY_HEARTBEAT_MS: String(this.stack.heartbeatMs),
      ANTHROPIC_BASE_URL: this.providerUrl,
      // The stand-in reads no key; Claude Code needs one to call it.
      ANTHROPIC_API_KEY: this.id,
      DISPATCH_URL: this.stack.dispatch,
      DISPATCH_TOKEN_FILE: this.stack.agentTokenFile,
    };
    if (this.options.store !== false) {
      env.OMP_SESSION_STORAGE = "sql";
      env.OMP_SESSION_SQL_DSN_FILE = join(this.dir, "store.dsn");
    }
    return env;
  }

  /** Starts the bridge, fresh at the first launch and resumed at every later one. */
  launch(): void {
    if (this.bridge && alive(this.bridge)) throw new Error("the session's bridge still runs");
    const resume = this.generation > 0;
    this.generation++;
    const generation = this.generation;
    const command = [
      "setsid",
      this.stack.legion,
      "claude-bridge",
      "--",
      ...this.claudeArgv(resume),
    ];
    const child = Bun.spawn(command, {
      cwd: this.cwd,
      env: this.environment(),
      stdin: "pipe",
      stdout: Bun.file(join(this.evidence, `rpc-${generation}.jsonl`)),
      stderr: "pipe",
    });
    this.stdin = child.stdin;
    this.exited = child.exited;
    const bridge = owned(child.pid);
    if (!bridge) throw new Error("the bridge exited before its start was read");
    this.bridge = bridge;
    this.record.emit({
      kind: "bridge-started",
      session: this.id,
      generation,
      resume,
      ...bridge,
      pin: this.options.pin,
    });
    const log = join(this.evidence, `bridge-stderr-${generation}.jsonl`);
    void (async () => {
      const decoder = new TextDecoder();
      let pending = "";
      const reader = child.stderr.getReader();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        const at = Date.now();
        pending += decoder.decode(value, { stream: true });
        let newline = pending.indexOf("\n");
        while (newline >= 0) {
          const line = pending.slice(0, newline);
          pending = pending.slice(newline + 1);
          this.stderr.push({ at, line });
          appendFileSync(log, `${JSON.stringify({ at, generation, line })}\n`);
          newline = pending.indexOf("\n");
        }
      }
    })();
  }

  /** The Claude Code process the current bridge started, once it runs. */
  claude(): OwnedProcess | undefined {
    if (!this.bridge || !alive(this.bridge)) return undefined;
    const binary = this.claudeBinary;
    for (const pid of descendants(this.bridge.pid)) {
      if (stat(pid)?.ppid !== this.bridge.pid || exe(pid) !== binary) continue;
      if (argv(pid).includes(this.id)) return owned(pid);
    }
    return undefined;
  }

  /** The claude-envoy server Claude Code started, once it runs. */
  plugin(): OwnedProcess | undefined {
    const claude = this.claude();
    if (!claude) return undefined;
    for (const pid of descendants(claude.pid))
      if (argv(pid).some((word) => word.endsWith("dist/envoy-channel.js"))) return owned(pid);
    return undefined;
  }

  /** The stderr lines of the bridge read at or after `since` that match `pattern`. */
  lines(pattern: RegExp, since = 0): StderrLine[] {
    return this.stderr.filter((line) => line.at >= since && pattern.test(line.line));
  }

  /** Signals the process `who` by its pid, only while it is still that process. */
  signal(who: OwnedProcess | undefined, signal: NodeJS.Signals, what: string): void {
    if (!who || !alive(who)) throw new Error(`${what} is not running`);
    process.kill(who.pid, signal);
    this.record.emit({ kind: "signal", session: this.id, what, signal, ...who });
  }

  /** Kills the bridge with SIGKILL; Claude Code ends with it (its parent-death signal), and the
   *  claude-envoy server once Claude Code's end closes its stdin. */
  async killBridge(): Promise<void> {
    const bridge = this.bridge;
    this.signal(bridge, "SIGKILL", "the bridge");
    await waitFor("the killed bridge to end", () => !bridge || !alive(bridge), 20_000);
    await this.exited;
  }

  /** Stops the session for good, as a clean stop does: the bridge's stdin closes. */
  async close(): Promise<void> {
    if (!this.stdin || !this.exited || !this.bridge || !alive(this.bridge)) return;
    try {
      this.stdin.end();
    } catch {}
    const ended = await Promise.race([
      this.exited.then(() => true),
      sleep(20_000).then(() => false),
    ]);
    if (!ended && alive(this.bridge)) process.kill(-this.bridge.pid, "SIGKILL");
  }

  /** The bridge's journal as its local file holds it. */
  journalFile(): Record<string, unknown>[] {
    return jsonLines(this.journalPath);
  }

  /** The bridge's journal as the session store's row holds it. */
  async journalStore(): Promise<Record<string, unknown>[]> {
    const sql = new SQL(this.stack.storeDsn);
    try {
      const rows: unknown[] = await sql.unsafe(
        "SELECT 0 AS kind, 0::bigint AS start_offset, content FROM public.omp_session_files WHERE path = $1 " +
          "UNION ALL SELECT 1, start_offset, content FROM public.omp_session_files_parts WHERE path = $1 " +
          "ORDER BY kind, start_offset",
        [this.journalPath]
      );
      const text = rows.map((row) => String(field(row, "content") ?? "")).join("");
      return text
        .split("\n")
        .filter(Boolean)
        .map((line): Record<string, unknown> => JSON.parse(line));
    } catch {
      return [];
    } finally {
      await sql.close();
    }
  }

  /** Claude Code's transcript rows. */
  transcript(): Record<string, unknown>[] {
    const path = this.transcriptPath;
    return path === undefined ? [] : jsonLines(path);
  }

  /** The user rows (and queued-command attachments) of the transcript whose text holds `token`. */
  userRows(token: string): Record<string, unknown>[] {
    return this.transcript().filter((row) => {
      const text = JSON.stringify(row);
      if (!text.includes(token)) return false;
      if (row.type === "user" && !row.isMeta)
        return !JSON.stringify(field(row.message, "content") ?? "").includes("tool_result");
      return row.type === "attachment" && field(row.attachment, "type") === "queued_command";
    });
  }

  /** Waits until the session reads live at the listener. */
  async registered(capMs = 120_000): Promise<void> {
    const header = `Bearer ${readFileSync(this.stack.envoyTokenFile, "utf8").trim()}`;
    await waitFor(
      `session ${this.id} to read live at the listener`,
      async () => {
        if (this.bridge && !alive(this.bridge))
          throw new Error(`the bridge of ${this.id} exited before it registered`);
        const answer = await fetch(
          `${this.stack.envoy}/v1/registry/${this.id}?include=unresponsive`,
          {
            headers: { Authorization: header },
            signal: AbortSignal.timeout(3_000),
          }
        ).catch(() => undefined);
        if (!answer?.ok) return false;
        return field(await answer.json(), "state") === "live";
      },
      capMs,
      250
    );
  }
}
