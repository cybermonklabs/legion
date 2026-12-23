// A served session: real Claude Code under the release `legion claude-bridge`, launched with the
// command line and environment a Legion launch gives it (internal/claudelaunch: Argv, MCPConfig,
// Environment), the claude-envoy server and the role plugins of the implementer, the session's
// envoy.json naming the run's listener and Dispatch, the bridge's held reports on the agent
// token (DISPATCH_URL, DISPATCH_TOKEN_FILE), and the journal in the session store through the
// store proxy (OMP_SESSION_STORAGE=sql, OMP_SESSION_SQL_DSN_FILE). Its bridge and claude-envoy
// server reach Dispatch through the session's own Dispatch proxy, which DISPATCH_URL names. The
// driver stands where `legion worker-shim` stands: it holds the bridge's stdin open and keeps its
// frames, and it stamps each line of the bridge's stderr with the time it read it.
import {
  appendFileSync,
  chmodSync,
  type Dirent,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { basename, join } from "node:path";
import { type FileSink, SQL } from "bun";
import { DispatchProxy, type SessionProcesses } from "./served-rows-dispatch-proxy";
import {
  field,
  jsonLines,
  pgUrl,
  type RunRecord,
  type Stack,
  sleep,
  waitFor,
} from "./served-rows-stack";
import type { StoreProxy } from "./served-rows-store";
import { alive, type OwnedProcess, processStart } from "./session-recovery-host";

export interface SessionOptions {
  pin: string;
  // The journal in the session store as well as its local file (the default), or in the file alone.
  store?: boolean;
  // The capture on (the default), or off: `false`, project settings of the working directory and
  // of its repository's root that name different ANTHROPIC_BASE_URLs, both the stand-in's, so the
  // capture cannot start; `managed`, managed settings that set ANTHROPIC_BASE_URL, on the seam
  // bridge, which reads them from the session's own directory (SERVED_ROWS_MANAGED_DIR) since the
  // run cannot write /etc/claude-code. Claude Code calls the stand-in its environment names, as it
  // would the one managed settings name.
  capture?: boolean | "managed";
  // The seam bridge (TestServedRowsSeamBridge) in place of the release one, naming the seam the row
  // uses, for a fault local to the bridge's own files; with a rewrite every `rewriteEvery` appends.
  seam?: { name: string; rewriteEvery?: number };
  // A Stop hook of the project's settings that runs this long, as a pod's Stop hooks wait on the
  // daemon: Claude Code reads no input until its Stop hooks have run.
  stopHookSeconds?: number;
  // A UserPromptSubmit hook of the project's settings, beside Legion's own (the person's hook, as
  // the crash rig's install_check_hook and install_refusing_hook put it): it records each prompt it
  // runs on, and refuses, holds or slows a prompt holding words the row names in its directory
  // (served-rows-held-kit.ts, promptHook).
  promptHook?: boolean;
  // The bridge's stdout read by the driver, as the shim reads it, and copied to the session's rpc
  // file, where pauseShim stops that read: a shim that falls behind, which keeps the bridge from
  // reading Claude Code's output and defers a Stop behind it. By default the bridge writes that
  // file itself.
  pausableShim?: boolean;
  // The Dispatch the session's bridge and claude-envoy server reach, through the session's
  // Dispatch proxy where it has one: the stack's own by default.
  dispatch?: string;
  // The claude-envoy server's stderr copied to plugin-stderr-<session>.log beside the session's
  // other evidence, which pluginLines reads: the MCP document runs bun under a tee of it.
  pluginStderr?: boolean;
  // The claude-envoy server started with LEGION_CLAUDE_INBOX_RECEIPTS unset, through
  // plugin-bun-records.sh: it takes its bridge for one that takes no receipts, so it keeps each
  // attempt's record and marks no line take_receipts, while Claude Code and the bridge run as in
  // any session.
  pluginRecords?: boolean;
  // Each error a socket of the claude-envoy server meets, its inbox connections' among them, kept
  // in plugin-sockets-<session>.jsonl beside the session's other evidence, which socketErrors
  // reads: the server runs under a preload that notes each socket's error event before it goes on
  // as before, since the server logs no error of a connection that never opened.
  pluginSocketErrors?: boolean;
  // Claude Code's stdout copied, every launch's, as it reaches the bridge: the launch runs Claude
  // Code under a tee of it, into the session's own directory, which the run keeps only through its
  // privacy check (RowContext.finish), so that a row that holds lines behind the bridge's records
  // names what Claude Code wrote.
  claudeStdout?: boolean;
}

type SeamName = "journal" | "rewrite" | "transcript" | "answer";
type SeamMode = "pass" | "fail" | "hold";

export interface StderrLine {
  at: number;
  line: string;
}

/** What claude-served-rows.sh's TestServedRowsLaunch wrote: the start command's environment of a
 *  Claude Code implementer's pod launch, and its agent command and MCP document with a placeholder
 *  in braces for each path a session gives. */
interface LaunchSpec {
  role: string;
  env: string[];
  configDir: string;
  generationDir: string;
  fresh: string[];
  resumed: string[];
  mcp: unknown;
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

/** The prompt hook's script (python3, as the crash rig's hooks): it records its start on each
 *  prompt; refuses (exit 2) a prompt that holds the words of a file `refuse-<words>` of its
 *  directory, as many times as the file says, and removes the file at the last; sleeps the
 *  seconds a file `slow-<words>` says; and holds a prompt while a file `hold-<words>` exists, two
 *  minutes at most. */
function promptHookScript(directory: string, runs: string): string {
  return `import json, os, sys, time
directory = ${JSON.stringify(directory)}
runs = ${JSON.stringify(runs)}
prompt = json.load(sys.stdin).get('prompt') or ''
pid = os.getpid()

def record(event):
    with open(runs, 'a') as out:
        out.write(json.dumps(dict(event=event, at=int(time.time() * 1000), pid=pid, prompt=prompt[:300])) + '\\n')

record('start')
for name in sorted(os.listdir(directory)):
    kind, _, words = name.partition('-')
    if not words or words not in prompt:
        continue
    path = os.path.join(directory, name)
    try:
        with open(path) as given:
            value = given.read().strip()
    except OSError:
        continue
    if kind == 'refuse':
        left = int(value or '1')
        if left <= 1:
            os.unlink(path)
        else:
            with open(path, 'w') as rest:
                rest.write(str(left - 1))
        record('refused')
        sys.stderr.write('the served rows prompt hook refuses this prompt\\n')
        sys.exit(2)
    if kind == 'slow':
        time.sleep(float(value or '0'))
deadline = time.monotonic() + 120
while time.monotonic() < deadline and any(
        n.startswith('hold-') and n[len('hold-'):] in prompt for n in os.listdir(directory)):
    time.sleep(0.05)
record('end')
`;
}

/** `value` as one bash word that expands nothing. */
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", `'\\''`)}'`;
}

/** Writes at `path` a script that execs `binary` with its arguments, so that the process started
 *  stays the one its parent finds, with `stream` also appended to `copy` through a tee: stderr
 *  still reaches the script's own stderr. */
function writeTeeScript(
  path: string,
  binary: string,
  stream: "stdout" | "stderr",
  copy: string
): void {
  const redirect = stream === "stdout" ? ">" : "2>";
  const passOn = stream === "stdout" ? "" : " >&2";
  writeFileSync(
    path,
    `#!/usr/bin/env bash\nexec ${shellQuote(binary)} "$@" ${redirect} >(exec tee -a ${shellQuote(copy)}${passOn})\n`,
    { mode: 0o700 }
  );
}

/** The variable whose value, naming the bridge's own inbox socket, tells claude-envoy its bridge
 *  takes receipts (claude-envoy's INBOX_RECEIPTS_VARIABLE). */
const RECEIPTS_VARIABLE = "LEGION_CLAUDE_INBOX_RECEIPTS";

/** A preload for the claude-envoy server that appends each error event of any socket to `log`,
 *  one JSON line each, and then emits it as before. */
function socketErrorsPreload(log: string): string {
  return `const { appendFileSync } = require("node:fs");
const { Socket } = require("node:net");
const emit = Socket.prototype.emit;
Socket.prototype.emit = function (event, ...args) {
  if (event === "error") {
    const error = args[0];
    try {
      appendFileSync(${JSON.stringify(log)}, JSON.stringify({ at: Date.now(), code: error?.code ?? null, message: String(error?.message ?? error) }) + "\\n");
    } catch {}
  }
  return emit.call(this, event, ...args);
};
`;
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
  // The session's door to Dispatch, which the row starts before the session's first launch; none
  // in a run with --no-dispatch-proxy, where the session reaches Dispatch directly.
  readonly dispatchProxy: DispatchProxy | undefined;
  private stdin: FileSink | undefined;
  private exited: Promise<number> | undefined;
  private providerUrl = "";
  // What the launch runs as Claude Code (prepare): its binary, or the script that tees its stdout.
  private claudeCommand = "";
  // The seams as the row last set them, which every later launch of the seam bridge starts with.
  private seamModes: Partial<Record<SeamName, SeamMode>> = {};
  private built: LaunchSpec | undefined;
  // A pausable shim's read paused (pauseShim), and the call that lets it read again.
  private shimPaused = false;
  private shimResumed: (() => void) | undefined;

  constructor(
    private readonly stack: Stack,
    private readonly store: StoreProxy,
    private readonly record: RunRecord,
    readonly options: SessionOptions,
    readonly evidence: string,
    viaDispatchProxy: boolean
  ) {
    this.id = crypto.randomUUID();
    this.dir = join(stack.work, `s${++launches}`);
    this.home = join(this.dir, "h");
    this.config = join(this.dir, "c");
    this.cwd = join(this.dir, "w");
    this.tmp = join(this.dir, "t");
    // Where the launch builder's MCP document has the claude-envoy server keep its data.
    this.pluginData = join(this.config, "envoy-plugin-data");
    for (const directory of [this.home, this.config, this.cwd, this.tmp])
      mkdirSync(directory, { recursive: true, mode: 0o700 });
    this.dispatchProxy = viaDispatchProxy
      ? new DispatchProxy(
          options.dispatch ?? stack.dispatch,
          join(evidence, `dispatch-${this.id.slice(0, 8)}.jsonl`),
          () => this.processes()
        )
      : undefined;
  }

  /** Where the session reaches Dispatch: its Dispatch proxy, or Dispatch itself without one. */
  get dispatchUrl(): string {
    return this.dispatchProxy?.url ?? this.options.dispatch ?? this.stack.dispatch;
  }

  /** Where the claude-envoy server's stderr is copied (`SessionOptions.pluginStderr`). */
  get pluginStderrPath(): string {
    return join(this.evidence, `plugin-stderr-${this.id.slice(0, 8)}.log`);
  }

  /** The lines the claude-envoy server wrote on stderr that match `pattern`, every launch's;
   *  none where the session copies none (`SessionOptions.pluginStderr`). */
  pluginLines(pattern: RegExp): string[] {
    if (!existsSync(this.pluginStderrPath)) return [];
    return readFileSync(this.pluginStderrPath, "utf8")
      .split("\n")
      .filter((line) => pattern.test(line));
  }

  /** Where each error a socket of the claude-envoy server met is kept
   *  (`SessionOptions.pluginSocketErrors`). */
  get socketErrorsPath(): string {
    return join(this.evidence, `plugin-sockets-${this.id.slice(0, 8)}.jsonl`);
  }

  /** Each error a socket of the claude-envoy server met, every launch's, with when, its code and
   *  its message; none where the session keeps none (`SessionOptions.pluginSocketErrors`). */
  socketErrors(): { at: number; code: string | null; message: string }[] {
    return jsonLines(this.socketErrorsPath).map((entry) => ({
      at: Number(entry.at),
      code: typeof entry.code === "string" ? entry.code : null,
      message: String(entry.message ?? ""),
    }));
  }

  /** The claude-envoy server's saved turn state, `turns/<session>.json` below its data directory,
   *  or undefined where it has saved none. */
  savedTurns(): Record<string, unknown> | undefined {
    const name = `${encodeURIComponent(this.id)}.json`;
    const find = (directory: string, depth: number): string | undefined => {
      let entries: Dirent[];
      try {
        entries = readdirSync(directory, { withFileTypes: true });
      } catch {
        return undefined;
      }
      for (const entry of entries) {
        const path = join(directory, entry.name);
        if (entry.isFile() && entry.name === name && basename(directory) === "turns") return path;
        if (entry.isDirectory() && depth > 0) {
          const found = find(path, depth - 1);
          if (found) return found;
        }
      }
      return undefined;
    };
    const file = find(this.pluginData, 3);
    if (!file) return undefined;
    try {
      return JSON.parse(readFileSync(file, "utf8")) as Record<string, unknown>;
    } catch {
      return undefined;
    }
  }

  /** Where Claude Code's stdout is copied (`SessionOptions.claudeStdout`), outside the evidence
   *  until the run keeps it. */
  get claudeStdoutPath(): string {
    return join(this.dir, "claude-stdout.jsonl");
  }

  get claudeBinary(): string {
    const pinned = this.stack.claude[this.options.pin];
    if (!pinned) throw new Error(`the run fetched no Claude Code ${this.options.pin}`);
    return pinned.path;
  }

  get journalPath(): string {
    return join(this.config, "legion-bridge", `${this.id}.jsonl`);
  }

  /** Where the seam bridge keeps its control socket and seams.jsonl. */
  get seamDir(): string {
    return join(this.dir, "seams");
  }

  /** Where the prompt hook (`promptHook`) reads the words it refuses, holds or slows. */
  get promptHookDir(): string {
    return join(this.dir, "prompt-hook");
  }

  /** The prompt hook's record: a line as it starts on a prompt, as it refuses one, and as it ends. */
  get promptHookRuns(): string {
    return join(this.evidence, `prompt-hook-${this.id.slice(0, 8)}.jsonl`);
  }

  /** Where a managed capture's seam bridge reads managed settings. */
  get managedDir(): string {
    return join(this.dir, "managed");
  }

  /** Sets the seam bridge's seam `seam` (journal, rewrite, transcript or a stop's answer) to
   *  `mode`; while no bridge of the session runs, the mode its next launch starts with, as after a
   *  crash ended a fault. */
  async seamMode(seam: SeamName, mode: SeamMode): Promise<void> {
    if (!this.options.seam)
      throw new Error("the session runs the release bridge, which has no seams");
    if (!this.bridge || !alive(this.bridge)) {
      this.seamModes[seam] = mode;
      this.record.emit({ kind: "seam", session: this.id, seam, mode, nextLaunch: true });
      return;
    }
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    let answered = "";
    await Bun.connect({
      unix: join(this.seamDir, "control.sock"),
      socket: {
        open: (socket) => {
          socket.write(`${JSON.stringify({ seam, mode })}\n`);
        },
        data: (socket, chunk) => {
          answered += chunk.toString();
          if (answered.includes("\n")) {
            socket.end();
            resolve();
          }
        },
        error: (_socket, error) => reject(error),
        close: () => resolve(),
      },
    });
    await promise;
    this.seamModes[seam] = mode;
    this.record.emit({ kind: "seam", session: this.id, seam, mode, answered: answered.trim() });
  }

  /** The frames the bridge of the current generation wrote on its stdout (Oh My Pi's RPC). */
  rpcFrames(): Record<string, unknown>[] {
    return jsonLines(join(this.evidence, `rpc-${this.id.slice(0, 8)}-${this.generation}.jsonl`));
  }

  /** Copies a pausable shim's reads of the bridge's stdout to `path`, reading nothing while paused. */
  private async pumpShim(out: ReadableStream<Uint8Array>, path: string): Promise<void> {
    const reader = out.getReader();
    for (;;) {
      while (this.shimPaused) {
        const { promise, resolve } = Promise.withResolvers<void>();
        this.shimResumed = resolve;
        await promise;
      }
      const { done, value } = await reader.read();
      if (done) return;
      appendFileSync(path, value);
    }
  }

  /** Stops a pausable shim's read of the bridge's stdout, so its frames back up unread. */
  pauseShim(): void {
    if (!this.options.pausableShim) throw new Error("the session was started without pausableShim");
    this.shimPaused = true;
    this.record.emit({ kind: "shim-paused", session: this.id });
  }

  /** Lets a paused shim read the bridge's stdout again. */
  resumeShim(): void {
    this.shimPaused = false;
    this.shimResumed?.();
    this.shimResumed = undefined;
    this.record.emit({ kind: "shim-resumed", session: this.id });
  }

  /** How many turns the bridge of the current generation has reported ended (`agent_end`). */
  turnsEnded(): number {
    return this.rpcFrames().filter((frame) => frame.type === "agent_end").length;
  }

  /** The transcript Claude Code writes, `<config>/projects/<cwd>/<session>.jsonl`, once it exists:
   *  a regular file, never a directory a row puts in another project to fail the bridge's reads. */
  get transcriptPath(): string | undefined {
    const projects = join(this.config, "projects");
    if (!existsSync(projects)) return undefined;
    for (const project of readdirSync(projects)) {
      const file = join(projects, project, `${this.id}.jsonl`);
      if (existsSync(file) && statSync(file).isFile()) return file;
    }
    return undefined;
  }

  /** Writes the session's files: envoy.json, the MCP document the launch builder gave, the system
   *  prompt, the project settings the options name (the capture off, a Stop hook, the prompt
   *  hook), and the managed settings of a managed capture. A session's Dispatch proxy must be
   *  serving. */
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
          serverUrl: this.dispatchUrl,
          token: read(this.stack.agentTokenFile),
        },
      }),
      { mode: 0o600 }
    );
    let bun = this.stack.bun;
    if (this.options.pluginStderr) {
      bun = join(this.dir, "plugin-bun.sh");
      writeTeeScript(bun, this.stack.bun, "stderr", this.pluginStderrPath);
    }
    if (this.options.pluginSocketErrors) {
      const preload = join(this.dir, "plugin-socket-errors.cjs");
      writeFileSync(preload, socketErrorsPreload(this.socketErrorsPath), { mode: 0o600 });
      const sockets = join(this.dir, "plugin-bun-sockets.sh");
      writeFileSync(
        sockets,
        `#!/usr/bin/env bash\nexec ${shellQuote(bun)} --preload ${shellQuote(preload)} "$@"\n`,
        { mode: 0o700 }
      );
      bun = sockets;
    }
    if (this.options.pluginRecords) {
      const records = join(this.dir, "plugin-bun-records.sh");
      writeFileSync(
        records,
        `#!/usr/bin/env bash\nunset ${RECEIPTS_VARIABLE}\nexec ${shellQuote(bun)} "$@"\n`,
        { mode: 0o700 }
      );
      bun = records;
    }
    this.claudeCommand = this.claudeBinary;
    if (this.options.claudeStdout) {
      this.claudeCommand = join(this.dir, "claude-stdout.sh");
      writeTeeScript(this.claudeCommand, this.claudeBinary, "stdout", this.claudeStdoutPath);
    }
    const mcp = JSON.stringify(this.launchSpec.mcp)
      .replaceAll("{bun}", bun)
      .replaceAll("{config}", this.config);
    writeFileSync(join(this.config, "mcp.json"), mcp, { mode: 0o600 });
    writeFileSync(
      join(this.dir, "prompt.md"),
      "You are the implementer of a Legion served-stack proof. Answer each message in one line.\n"
    );
    // The working directory's project settings.
    const settings: Record<string, unknown> = {};
    const hooks: Record<string, unknown> = {};
    if (this.options.capture === false) {
      // The capture chains behind the last settings tier that names an ANTHROPIC_BASE_URL, so a
      // file in each of two tiers turns nothing off. Within one tier, the working directory's
      // project settings and those of its repository's root may both apply; where they name
      // different URLs the capture cannot tell which one Claude Code calls, and it does not start
      // (captureRoute). The session's directory is made that repository's root; both URLs reach
      // the stand-in.
      const git = Bun.spawnSync(["git", "init", "-q", this.dir], {
        env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: this.home },
      });
      if (git.exitCode !== 0) throw new Error(`git init of ${this.dir} failed: ${git.stderr}`);
      mkdirSync(join(this.dir, ".claude"), { recursive: true });
      writeFileSync(
        join(this.dir, ".claude", "settings.json"),
        JSON.stringify({
          env: { ANTHROPIC_BASE_URL: providerUrl.replace("127.0.0.1", "localhost") },
        })
      );
      settings.env = { ANTHROPIC_BASE_URL: providerUrl };
    }
    if (this.options.capture === "managed") {
      mkdirSync(this.managedDir, { recursive: true, mode: 0o700 });
      writeFileSync(
        join(this.managedDir, "managed-settings.json"),
        JSON.stringify({ env: { ANTHROPIC_BASE_URL: providerUrl } })
      );
    }
    if (this.options.stopHookSeconds !== undefined)
      hooks.Stop = [
        { hooks: [{ type: "command", command: `sleep ${this.options.stopHookSeconds}` }] },
      ];
    if (this.options.promptHook) {
      mkdirSync(this.promptHookDir, { recursive: true, mode: 0o700 });
      const script = join(this.dir, "prompt-hook.py");
      writeFileSync(script, promptHookScript(this.promptHookDir, this.promptHookRuns));
      hooks.UserPromptSubmit = [{ hooks: [{ type: "command", command: `python3 ${script}` }] }];
    }
    if (Object.keys(hooks).length > 0) settings.hooks = hooks;
    if (Object.keys(settings).length > 0) {
      mkdirSync(join(this.cwd, ".claude"), { recursive: true });
      writeFileSync(join(this.cwd, ".claude", "settings.json"), JSON.stringify(settings));
    }
    if (this.options.store !== false)
      this.store.writeDsnFile(this.stack.storeDsn, join(this.dir, "store.dsn"));
    this.providerUrl = providerUrl;
  }

  /** What the stack's daemon builds for a Claude Code implementer's pod launch (the shell's
   *  TestServedRowsLaunch, over internal/runtime/sandbox and internal/claudelaunch). */
  private get launchSpec(): LaunchSpec {
    this.built ??= JSON.parse(readFileSync(this.stack.launch, "utf8")) as LaunchSpec;
    return this.built;
  }

  /** The command line and environment of this launch: the launch builder's, each path it names
   *  in the pod made this session's own, each address the stack's, and the launcher's and
   *  daemon's own variables left out, since the stack runs neither; the record says which. */
  private launchPlan(resume: boolean): {
    argv: string[];
    env: Record<string, string>;
    record: object;
  } {
    const spec = this.launchSpec;
    const argv = (resume ? spec.resumed : spec.fresh).map((word) =>
      word
        .replaceAll("{claude}", this.claudeCommand)
        .replaceAll("{mcp}", join(this.config, "mcp.json"))
        .replaceAll("{session}", this.id)
        .replaceAll("{prompt}", join(this.dir, "prompt.md"))
    );
    const store = this.options.store !== false;
    const under = (name: string) => join(this.home, name);
    const mapped: Record<string, string | undefined> = {
      CLAUDE_CONFIG_DIR: this.config,
      ENVOY_URL: this.stack.envoy,
      ENVOY_NATS_URL: this.stack.nats,
      DISPATCH_URL: this.dispatchUrl,
      DISPATCH_TOKEN_FILE: this.stack.agentTokenFile,
      ENVOY_TOKEN_FILE: this.stack.envoyTokenFile,
      OMP_SESSION_STORAGE: store ? "sql" : undefined,
      OMP_SESSION_SQL_DSN_FILE: store ? join(this.dir, "store.dsn") : undefined,
      PATH: process.env.PATH ?? "/usr/bin:/bin",
      TMPDIR: this.tmp,
      LEGION_WORKSPACE: this.cwd,
      LEGION_STATE_DIR: under("state"),
      XDG_CONFIG_HOME: under(".config"),
      XDG_CACHE_HOME: under(".cache"),
      XDG_DATA_HOME: under(".local/share"),
      XDG_STATE_HOME: under(".local/state"),
      GH_CONFIG_DIR: under("gh"),
      LEGION_GH_OWNERS_DIR: under("gh"),
      GOCACHE: under("go/build"),
      GOMODCACHE: under("go/mod"),
      BUN_INSTALL_CACHE_DIR: under("bun"),
      UV_PYTHON_INSTALL_DIR: under("uv/python"),
      UV_CACHE_DIR: under("uv/cache"),
      // The daemon's turn reports, the launcher's session save and the installed leak check:
      // the stack runs no daemon, launcher or check.
      LEGION_DAEMON_URL: undefined,
      LEGION_BOOT_TOKEN_FILE: undefined,
      LEGION_CLAUDE_SESSION_ID: undefined,
      LEGION_GH_PATH: undefined,
      PUBLIC_LEAK_CHECK: undefined,
      LEGION_LEAK_CHECKER_MANIFEST_SHA256: undefined,
    };
    const env: Record<string, string> = {};
    const changed: Record<string, { built: string; used: string | null }> = {};
    for (const pair of spec.env) {
      const at = pair.indexOf("=");
      const name = pair.slice(0, at);
      const built = pair.slice(at + 1);
      if (!(name in mapped)) {
        env[name] = built;
        continue;
      }
      const used = mapped[name];
      changed[name] = { built, used: used ?? null };
      if (used !== undefined) env[name] = used;
    }
    const added: Record<string, string> = {
      HOME: this.home,
      XDG_RUNTIME_DIR: this.tmp,
      LEGION_E2E_RUN: this.stack.work,
      ENVOY_HEARTBEAT_MS: String(this.stack.heartbeatMs),
      // The pod reads these from the providers directory; here they name the stand-in, which
      // reads no key, though Claude Code needs one to call it.
      ANTHROPIC_BASE_URL: this.providerUrl,
      ANTHROPIC_API_KEY: this.id,
    };
    Object.assign(env, added);
    const record = {
      source:
        "TestServedRowsLaunch: internal/runtime/sandbox launcherCommand of a launch under dispatch_token_broker that keeps a pod with no exchange identity (keptBy, dispatchCredential: the transition token through DISPATCH_TOKEN_FILE), and claudelaunch.Layouts, MCPConfig",
      role: spec.role,
      argv,
      changed,
      added: Object.keys(added),
      keptAsBuilt: Object.keys(env).filter((name) => !(name in changed) && !(name in added)),
    };
    return { argv, env, record };
  }

  /** Starts the bridge, fresh at the first launch and resumed at every later one. */
  launch(): void {
    if (this.bridge && alive(this.bridge)) throw new Error("the session's bridge still runs");
    const resume = this.generation > 0;
    this.generation++;
    const generation = this.generation;
    const plan = this.launchPlan(resume);
    const managed = this.options.capture === "managed";
    // A managed capture needs the seam bridge, the one bridge whose managed settings' directory a
    // run can name.
    const seam: SessionOptions["seam"] =
      this.options.seam ??
      (managed
        ? { name: "managed settings: SERVED_ROWS_MANAGED_DIR names the session's own" }
        : undefined);
    // The seam bridge takes the claude command line after `legion claude-bridge --` as its own
    // SERVED_ROWS_ARGV, and everything else as the release bridge would.
    const command = seam
      ? [this.stack.seamBridge, "-test.run", "^TestServedRowsSeamBridge$", "-test.timeout", "0"]
      : plan.argv;
    const env = seam
      ? {
          ...plan.env,
          SERVED_ROWS_ARGV: JSON.stringify(plan.argv.slice(plan.argv.indexOf("--") + 1)),
          SERVED_ROWS_SEAMS: this.seamDir,
          ...(seam.rewriteEvery ? { SERVED_ROWS_REWRITE_EVERY: String(seam.rewriteEvery) } : {}),
          ...(managed ? { SERVED_ROWS_MANAGED_DIR: this.managedDir } : {}),
          SERVED_ROWS_SEAM_MODES: Object.entries(this.seamModes)
            .map(([name, mode]) => `${name}=${mode}`)
            .join(","),
        }
      : plan.env;
    if (seam) mkdirSync(this.seamDir, { recursive: true, mode: 0o700 });
    writeFileSync(
      join(this.evidence, `launch-${this.id.slice(0, 8)}-${generation}.json`),
      `${JSON.stringify({ ...plan.record, bridge: seam ? { binary: "seam", seam: seam.name, rewriteEvery: seam.rewriteEvery ?? null } : { binary: "release" } }, null, 2)}\n`
    );
    const rpc = join(this.evidence, `rpc-${this.id.slice(0, 8)}-${generation}.jsonl`);
    const pausable = this.options.pausableShim === true;
    // A process group of the driver's session, not a session of its own: under gVisor a group
    // with no parent in its session is orphaned, and any exit then hangs up a group with a member
    // stopped (a frozen Claude Code, a stopped claude-envoy).
    const child = Bun.spawn(
      [
        "python3",
        "-c",
        "import os, sys; os.setpgid(0, 0); os.execvp(sys.argv[1], sys.argv[1:])",
        ...command,
      ],
      {
        cwd: this.cwd,
        env,
        stdin: "pipe",
        stdout: pausable ? "pipe" : Bun.file(rpc),
        stderr: "pipe",
      }
    );
    if (pausable && child.stdout instanceof ReadableStream) void this.pumpShim(child.stdout, rpc);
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
    const log = join(this.evidence, `bridge-stderr-${this.id.slice(0, 8)}-${generation}.jsonl`);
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

  /** The session's processes now: its bridge, Claude Code and claude-envoy server, and every live
   *  process below the bridge, the bridge first. */
  processes(): SessionProcesses {
    const bridge = this.bridge && alive(this.bridge) ? this.bridge : undefined;
    const claude = this.claude();
    const plugin = this.plugin();
    return {
      ...(bridge ? { bridge } : {}),
      ...(claude ? { claude } : {}),
      ...(plugin ? { plugin } : {}),
      tree: bridge ? [bridge.pid, ...descendants(bridge.pid)] : [],
    };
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

  /** Stops Claude Code (SIGSTOP of its own pid, checked by its start) and gives the process. */
  freeze(): OwnedProcess {
    const claude = this.claude();
    if (!claude) throw new Error("no Claude Code of the session runs to freeze");
    this.signal(claude, "SIGSTOP", "Claude Code");
    return claude;
  }

  /** Continues the Claude Code `freeze` stopped. */
  thaw(claude: OwnedProcess): void {
    this.signal(claude, "SIGCONT", "Claude Code");
  }

  /** Makes the transcript unreadable, so each read of it by the bridge fails, and gives the
   *  call that gives it its mode back. */
  unreadableTranscript(): () => void {
    const path = this.transcriptPath;
    if (!path) throw new Error("the session has no transcript yet");
    const mode = statSync(path).mode & 0o7777;
    chmodSync(path, 0);
    this.record.emit({ kind: "transcript-unreadable", session: this.id, path, mode });
    return () => {
      chmodSync(path, mode);
      this.record.emit({ kind: "transcript-readable", session: this.id, path, mode });
    };
  }

  /** Fails every append Claude Code makes to its transcript, while it lives, until the call it
   *  gives back: Claude Code 2.1.310 and 2.1.311 open the transcript for each batch of rows they
   *  write, so a file this user may only read refuses each open (EACCES), and each batch between
   *  is lost, as a failed write loses it. Readers of the file, the bridge's among them, read it as
   *  before. */
  failTranscriptWrites(): () => void {
    const path = this.transcriptPath;
    if (!path) throw new Error("the session has no transcript yet");
    const mode = statSync(path).mode & 0o7777;
    chmodSync(path, 0o444);
    this.record.emit({ kind: "transcript-writes-fail", session: this.id, path, mode });
    return () => {
      chmodSync(path, mode);
      this.record.emit({ kind: "transcript-writes-kept", session: this.id, path, mode });
    };
  }

  /** Writes one of Oh My Pi's RPC frames on the bridge's stdin, as `legion worker-shim` does. */
  rpc(frame: object): void {
    if (!this.stdin) throw new Error("the bridge has no stdin");
    this.stdin.write(`${JSON.stringify(frame)}\n`);
    this.stdin.flush();
    this.record.emit({ kind: "rpc", session: this.id, frame });
  }

  /** Opens a turns watch on the bridge's inbox (LEGION_CLAUDE_INBOX, read from Claude Code's
   *  environment), as the claude-envoy server does, and gives the reports it receives, each the
   *  time it came, whether a turn runs and which. */
  async watchTurns(): Promise<{ at: number; running: boolean; turn?: string }[]> {
    const claude = this.claude();
    if (!claude) throw new Error("no Claude Code of the session runs to watch");
    const environ = readFileSync(`/proc/${claude.pid}/environ`, "utf8").split("\0");
    const socket = environ
      .find((entry) => entry.startsWith("LEGION_CLAUDE_INBOX="))
      ?.slice("LEGION_CLAUDE_INBOX=".length);
    if (!socket) throw new Error("Claude Code's environment names no LEGION_CLAUDE_INBOX");
    const reports: { at: number; running: boolean; turn?: string }[] = [];
    let pending = "";
    const connection = await Bun.connect({
      unix: socket,
      socket: {
        data: (_socket, chunk) => {
          pending += chunk.toString();
          let newline = pending.indexOf("\n");
          while (newline >= 0) {
            const line = pending.slice(0, newline);
            pending = pending.slice(newline + 1);
            try {
              const report: unknown = JSON.parse(line);
              const turn = field(report, "turn");
              reports.push({
                at: Date.now(),
                running: field(report, "running") === true,
                ...(typeof turn === "string" ? { turn } : {}),
              });
            } catch {}
            newline = pending.indexOf("\n");
          }
        },
      },
    });
    connection.write(
      `${JSON.stringify({ id: `served-rows-turns-${this.id.slice(0, 8)}`, kind: "turns" })}\n`
    );
    return reports;
  }

  /** Starts claude-served-rows/stdin-sampler.ts on the running Claude Code's stdin, and gives
   *  the file of its readings: a rise in the bytes waiting there is a write of the bridge's. */
  sampleStdin(): string {
    const claude = this.claude();
    if (!claude) throw new Error("no Claude Code of the session runs to sample");
    const path = join(this.evidence, `stdin-${this.id.slice(0, 8)}-${this.generation}.jsonl`);
    Bun.spawn(
      [
        this.stack.bun,
        join(this.stack.root, "scripts/e2e/claude-served-rows/stdin-sampler.ts"),
        String(claude.pid),
      ],
      {
        env: { PATH: process.env.PATH ?? "/usr/bin:/bin", LEGION_E2E_RUN: this.stack.work },
        stdout: Bun.file(path),
        stderr: "inherit",
      }
    );
    return path;
  }

  /** Kills the bridge with SIGKILL; Claude Code ends with it (its parent-death signal), and the
   *  claude-envoy server once Claude Code's end closes its stdin. */
  async killBridge(): Promise<void> {
    const bridge = this.bridge;
    this.signal(bridge, "SIGKILL", "the bridge");
    await waitFor("the killed bridge to end", () => !bridge || !alive(bridge), 20_000);
    await this.exited;
  }

  /** Kills the bridge, Claude Code and the claude-envoy server at once with SIGKILL, as a pod's
   *  end kills them: nothing of the session deregisters, so it reads gone at the listener once its
   *  heartbeats stop. */
  async crash(): Promise<void> {
    const bridge = this.bridge;
    if (!bridge || !alive(bridge)) throw new Error("the session's bridge is not running");
    const members = [bridge, this.claude(), this.plugin()].filter(
      (p): p is OwnedProcess => p !== undefined
    );
    // Each member by its own pid as well: a child may run in a process group of its own.
    process.kill(-bridge.pid, "SIGKILL");
    for (const member of members) if (alive(member)) process.kill(member.pid, "SIGKILL");
    this.record.emit({ kind: "crash", session: this.id, members });
    await waitFor(
      "every process of the crashed session to end",
      () => members.every((p) => !alive(p)),
      20_000
    );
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
    const sql = new SQL(pgUrl(this.stack.storeDsn).toString());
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

  /**
   * Kills the session as `kill` says, every process of it at once (`crash`) or the bridge alone
   * (`bridge`, Claude Code and claude-envoy then ending on its parent-death SIGTERM, on their own
   * time), starts the next bridge at once, and waits for claude-envoy's registration of the new
   * bridge: one made after the old claude-envoy has ended. Gives when the next bridge started.
   */
  async relaunch(kill: "crash" | "bridge"): Promise<number> {
    const oldPlugin = this.plugin();
    if (kill === "crash") await this.crash();
    else await this.killBridge();
    const relaunchedAt = Date.now();
    this.launch();
    await waitFor(
      "the old claude-envoy to end",
      () => !oldPlugin || !alive(oldPlugin),
      30_000,
      100
    );
    await this.registered(120_000, Date.now());
    return relaunchedAt;
  }

  /** Waits until the session reads live at the listener, by a registration at `since` or later
   *  where `since` is given: an earlier process's registration reads live for the live window
   *  after that process has ended. */
  async registered(capMs = 120_000, since = 0): Promise<void> {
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
        const body = await answer.json();
        return field(body, "state") === "live" && Number(field(body, "last_seen") ?? 0) >= since;
      },
      capMs,
      250
    );
  }
}

/** What decides whether the claude-envoy server of `session` takes its bridge for one that takes
 *  receipts, and what shows it did: the receipts variable in the server's environment and in
 *  Claude Code's (`receiptBridge` is whether the server's names the bridge's own inbox socket),
 *  whether the server's saved turn state keeps attempt records (`attempts`, kept only beside a
 *  bridge that takes no receipts), and how many of the journal's handover records of a person's
 *  Send carry the line's take_receipts mark (`receipt_required`). */
export interface PluginKind {
  pluginVariable: string | null;
  claudeVariable: string | null;
  attemptsSaved: boolean | null;
  handovers: number;
  markedHandovers: number;
}

function variableOf(process: OwnedProcess | undefined): string | null {
  if (!process) return null;
  const prefix = `${RECEIPTS_VARIABLE}=`;
  try {
    const entry = readFileSync(`/proc/${process.pid}/environ`, "utf8")
      .split("\0")
      .find((each) => each.startsWith(prefix));
    return entry === undefined ? null : entry.slice(prefix.length);
  } catch {
    return null;
  }
}

export function pluginKind(session: Session): PluginKind {
  const turns = session.savedTurns();
  const handovers = session
    .journalFile()
    .filter((record) => record.kind === "handover" && typeof record.message === "string");
  return {
    pluginVariable: variableOf(session.plugin()),
    claudeVariable: variableOf(session.claude()),
    attemptsSaved: turns === undefined ? null : Array.isArray(turns.attempts),
    handovers: handovers.length,
    markedHandovers: handovers.filter((record) => record.receipt_required === true).length,
  };
}

/** Whether `kind` is that of a session whose plugin keeps records (`pluginRecords`) where
 *  `records`, and else of one beside a bridge that takes receipts: in both, Claude Code's
 *  environment names the bridge's receipts socket; the server's names it too only beside receipts,
 *  and keeps attempt records and unmarked lines only where it keeps records. */
export function pluginKindHolds(kind: PluginKind, records: boolean): boolean {
  if (kind.claudeVariable === null || kind.handovers === 0) return false;
  return records
    ? kind.pluginVariable === null && kind.attemptsSaved === true && kind.markedHandovers === 0
    : kind.pluginVariable === kind.claudeVariable &&
        kind.attemptsSaved === false &&
        kind.markedHandovers === kind.handovers;
}
