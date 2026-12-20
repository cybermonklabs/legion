import { open, stat } from "node:fs/promises";
import { createConnection } from "node:net";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

export type Fields = Record<string, unknown>;
export type TranscriptRow = Fields & { line: number };
export type Runtime = {
  id: string;
  transcript: string;
  home: string;
  fifo: string;
  rpcLog: string;
  stderr: string;
};
/** The Codex CLI session `envoy-session-delivery.sh --codex` starts under its stand-in `codex`. */
export type CodexRuntime = {
  id: string;
  /** The rollout the stand-in keeps and the plugin's follower reads. */
  transcript: string;
  home: string;
  codexHome: string;
  /** The installed plugin, `<codexHome>/plugins/cache/<marketplace>/codex-envoy/<version>`. */
  plugin: string;
  /** The plugin's state directory, which Codex hands its hooks as `PLUGIN_DATA`. */
  pluginData: string;
  cwd: string;
  /** The stand-in's input, one command a line, and its answers. */
  fifo: string;
  out: string;
  stderr: string;
  serverStderr: string;
  hookLog: string;
  pluginVersion: string;
  standin: string;
};
export type Rig = {
  url: string;
  person: string;
  listener: string;
  issue: string;
  plugins: string;
  web: string;
  ccInbox: string;
  /** The bridge's private runtime directory, which holds `ccInbox`. */
  ccRuntime: string;
  claudeReported: string;
  nativeModelUrl?: string;
  /** The stack script's pid, which restarts Claude Code on SIGUSR1 and Oh My Pi on SIGUSR2. */
  stackPid: number;
  dispatchLog: string;
  /** `main`'s Dispatch beside this build's (`SESSION_DELIVERY_MAIN_DISPATCH_BIN`): its origin,
   *  its log, and the SHA-256 of its binary and of its web app's tree, as the stack took them. */
  mainUrl?: string;
  mainDispatchLog?: string;
  mainDispatchSha256?: string;
  mainWebSha256?: string;
  /** The full commit `--plugins-from` resolved to, the plugins' revision, where it names one. */
  pluginsRevision?: string;
  /** This file, which the stack writes again after each restart. */
  manifest: string;
  /** How many times each session has started; each restart writes the manifest again. */
  launches: { pi: number; cc: number };
  pi: Runtime;
  cc: Runtime;
  codex?: CodexRuntime;
};

export function fields(value: unknown): Fields {
  return typeof value === "object" && value !== null ? (value as Fields) : {};
}

export function blocks(value: unknown): Fields[] {
  return Array.isArray(value) ? value.map(fields) : [];
}

export function text(value: unknown): string {
  return typeof value === "string" ? value : "";
}

export function render(value: unknown): string {
  return typeof value === "string" ? value : (JSON.stringify(value) ?? "");
}

export const fixturePng =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6YsAAAAASUVORK5CYII=";

// Indexed kinds not already covered by the dedicated native runtime and delivery cases.
export const piCustomKinds = [
  "irc:incoming",
  "mid-run-todo-nudge",
  "eval-state-context",
  "launch-completion",
  "lsp-late-diagnostic",
  "session-stop-continuation",
  "tool-call-loop-redirect",
  "skill-notice",
  "session-persistence-error",
  "skill-prompt",
  "legion-phase-reminder",
  "advisor",
  "autoresearch-resume",
  "chillax-notice",
  "gemini-tool-call-reminder",
  "goal-continuation",
  "goal-mode-context",
  "image-attachment",
  "legion-cyber-policy-retry",
  "legion-stall-restart",
  "live-delegation",
  "memory-recall",
  "memory-recall-changes",
  "model-fallback-notice",
  "orchestrate-notice",
  "resolve-reminder",
  "session-transfer",
  "settings-notice",
  "thinking-loop-redirect",
  "todo-error-reminder",
  "ttsr-injection",
  "workflow-notice",
  "xdev-mount-notice",
  // Historical messages with no proven producer.
  "inbox-message",
  "post-compaction-reminder",
  "post-compaction-stream-goals",
  "post-compaction-subagent-reminder",
  "rules-refresh",
  "served-model-notice",
  "native-legacy-probe",
  // Additional messages written by the pinned runtime or in-tree plug-ins.
  "anthropic-usage-wrap-up",
  "autolearn-nudge",
  "background-tan-dispatch",
  "checkpoint-active-reminder",
  "collab-entry-too-large",
  "collab-prompt",
  "eager-task-prelude",
  "eager-todo-prelude",
  "eval-prelude-notice",
  "experimental-context-notes-reminder",
  "goal-budget-limit",
  "image-attachment-description",
  "interrupted-thinking",
  "legion-watched-workflows",
  "per-call-model-notice",
  "plan-mode-context",
  "plan-mode-reference",
  "plan-yolo-handoff",
  "prewalk-checklist",
  "prewalk-continue",
  "session-agent-notice",
  "skillful-notice",
  "streaming-edit-recovery",
  "task-agent-notice",
  "unavailable-custom-tools",
  "video-attachment",
] as const;
export const piIrcSender = "ConversationPeer";
export const piCollabSender = "FixtureCollaborator";
export const piInstructionMarker = "CONVERSATION-PRIVATE-INSTRUCTION-SECTION";
export const piRawMarker = "CONVERSATION-RAW-METADATA-";
export const piLongTail = "The last words are violet paper boats.";

export type PiModeKind = "prewalk-plan" | "vibe-mode-context";
export const piModeEntry = "envoy-runtime-context";
export const piModeLog = "conversation-native-modes";
// The native bodies have different opening words even in a folded preview.
export const piModePrefixChars = 96;
export const piModePrompts = {
  prewalk: "Reply CONVERSATION-PREWALK-ACK only. Do not call any tool.",
  vibeFirst: "Reply CONVERSATION-VIBE-FIRST only. Do not call any tool.",
  vibeSecond: "Reply CONVERSATION-VIBE-SECOND only. Do not call any tool.",
  disabled: "Reply CONVERSATION-MODES-OFF-ACK only. Do not call any tool.",
} as const;

export function isPiModeKind(value: unknown): value is PiModeKind {
  return value === "prewalk-plan" || value === "vibe-mode-context";
}

export function digest(value: string): string {
  return new Bun.CryptoHasher("sha256").update(value).digest("hex");
}

export function textContent(value: unknown): string {
  return typeof value === "string"
    ? value
    : blocks(value)
        .filter((part) => part.type === "text")
        .map((part) => text(part.text))
        .join("\n");
}

export function piCustomWords(kind: (typeof piCustomKinds)[number]): string[] {
  if (kind === "irc:incoming") return ["Please count the blue kites.\n  Leave the red ones alone."];
  if (kind === "collab-prompt") {
    return ["A collaborator wrote <fixture> & `literal`.\n  Keep \\ and &lt; as written."];
  }
  if (kind === "eval-state-context") {
    const lines = Array.from(
      { length: 500 },
      (_, index) => `${index}: Keep each blue kite in order.`
    );
    return [lines.join("\n"), `The second text part follows the long one.\n${piLongTail}`];
  }
  return [`Local conversation fixture for ${kind}.\n  Keep this indentation.`];
}

export function readObject(line: string): Fields {
  try {
    return fields(JSON.parse(line));
  } catch {
    // A process can be midway through appending its next line.
    return {};
  }
}

/** Read only complete appends, numbering lines from the starting byte offset (zero by default). */
export class Journal {
  private partial = "";
  private readonly decoder = new TextDecoder();
  private readonly rows: TranscriptRow[] = [];
  /** The byte after each row's newline, by the row's line less one. */
  private readonly ends: number[] = [];
  private readonly first: number;
  /** The read that runs now, which every caller meanwhile shares, so no two read the same bytes. */
  private reading: Promise<TranscriptRow[]> | undefined;

  constructor(
    readonly path: string,
    private offset = 0
  ) {
    this.first = offset;
  }

  read(): Promise<TranscriptRow[]> {
    this.reading ??= this.append().finally(() => {
      this.reading = undefined;
    });
    return this.reading;
  }

  /** The byte of the file at which row `line`, one this journal has read, starts. */
  startOf(line: number): number {
    const start = line === 1 ? this.first : this.ends[line - 2];
    if (start === undefined || line > this.ends.length) {
      throw new Error(`The journal has read no row ${line}`);
    }
    return start;
  }

  /** Reads the bytes after the offset, then decodes and appends their complete lines. */
  private async append(): Promise<TranscriptRow[]> {
    const file = await open(this.path, "r").catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT" && this.offset === 0) return undefined;
      throw error;
    });
    if (!file) return this.rows;
    let chunk: string;
    try {
      const { size } = await file.stat();
      if (size < this.offset) throw new Error("The native journal shrank while being read");
      if (size === this.offset) return this.rows;
      const bytes = Buffer.alloc(size - this.offset);
      const { bytesRead } = await file.read(bytes, 0, bytes.length, this.offset);
      this.offset += bytesRead;
      chunk = this.decoder.decode(bytes.subarray(0, bytesRead), { stream: true });
    } finally {
      await file.close();
    }
    const lines = (this.partial + chunk).split("\n");
    this.partial = lines.pop() ?? "";
    for (const line of lines) {
      this.rows.push({ ...readObject(line), line: this.rows.length + 1 });
      this.ends.push((this.ends.at(-1) ?? this.first) + Buffer.byteLength(line) + 1);
    }
    return this.rows;
  }
}

export function transcript(path: string): Promise<TranscriptRow[]> {
  return new Journal(path).read();
}

export class WaitTimeout extends Error {}

/** A runtime's refusal or failure of an RPC command, with the code its answer gave beside it
 *  (`session_busy` from a busy session), or "" where it gave none. */
export class RpcRefused extends Error {
  constructor(
    message: string,
    readonly code: string
  ) {
    super(message);
  }
}

export type Budget = { signal: AbortSignal; remaining: () => number };

export async function within<T>(
  what: string,
  run: (budget: Budget) => Promise<T>,
  ms: number,
  parent?: AbortSignal
): Promise<T> {
  const deadline = performance.now() + ms;
  const timer = new AbortController();
  const signal = parent ? AbortSignal.any([parent, timer.signal]) : timer.signal;
  const timeout = new WaitTimeout(`Timed out waiting for ${what}`);
  const alarm = setTimeout(() => timer.abort(timeout), ms);
  const remaining = () => {
    signal.throwIfAborted();
    const left = Math.ceil(deadline - performance.now());
    if (left <= 0) throw timeout;
    return left;
  };
  try {
    remaining();
    const value = await run({ remaining, signal });
    remaining();
    return value;
  } catch (error) {
    signal.throwIfAborted();
    throw error;
  } finally {
    clearTimeout(alarm);
  }
}

export function waitFor<T>(
  what: string,
  read: (budget: Budget) => Promise<T | undefined>,
  ms = 60000,
  parent?: AbortSignal
): Promise<T> {
  return within(
    what,
    async (budget) => {
      for (;;) {
        budget.remaining();
        const found = await read(budget);
        if (found !== undefined) return found;
        await sleep(Math.min(150, budget.remaining()), undefined, { signal: budget.signal });
      }
    },
    ms,
    parent
  );
}

/** The rig already holds the other end of the FIFO open. No runtime or plugin is emulated. */
export function rpc(
  runtime: Runtime,
  command: Fields,
  completion = "response",
  signal?: AbortSignal
): Promise<Fields> {
  const kind = text(command.type);
  const id = crypto.randomUUID();
  return within(
    `${kind} ${completion}`,
    async (budget) => {
      // Read before the command is written: no row before it can answer the new id.
      const log = new Journal(runtime.rpcLog, (await stat(runtime.rpcLog)).size);
      const fifo = await open(runtime.fifo, "r+");
      try {
        budget.signal.throwIfAborted();
        await fifo.writeFile(`${JSON.stringify({ ...command, id })}\n`, { signal: budget.signal });
      } finally {
        await fifo.close();
      }
      const response = await waitFor(
        `${kind} ${completion}`,
        async () =>
          (await log.read()).find(
            (row) =>
              row.id === id &&
              (row.type === completion ||
                (row.type === "response" &&
                  (row.success === false ||
                    (kind === "prompt" && fields(row.data).agentInvoked === false))))
          ),
        budget.remaining(),
        budget.signal
      );
      const data = fields(response.data);
      if (
        response.success === false ||
        response.status === "error" ||
        (response.type === "prompt_result" && response.error != null) ||
        data.cancelled ||
        data.aborted
      ) {
        const code = text(response.code);
        const status = /^[a-zA-Z0-9_-]{1,48}$/.test(code) ? code : "runtime refused";
        throw new RpcRefused(`${kind} refused (${status})`, code);
      }
      return data;
    },
    120000,
    signal
  );
}

export async function idle(runtime: Runtime, signal: AbortSignal): Promise<void> {
  await waitFor(
    "the session to settle",
    async (budget) => {
      const state = await rpc(runtime, { type: "get_state" }, "response", budget.signal);
      return state.isSettled === true ||
        (state.isSettled === undefined && state.isStreaming === false)
        ? true
        : undefined;
    },
    120000,
    signal
  );
}

/**
 * Restarts one served session as `envoy-session-delivery.sh` does on its signal, SIGUSR2 for Oh
 * My Pi and SIGUSR1 for Claude Code: a SIGKILL, then a resume under the same id. Waits for the
 * stack to write its manifest again with that session's next launch, and puts the session's new
 * logs, the bridge's new inbox and the launch counts into `rig` in place.
 */
export async function restartSession(
  rig: Rig,
  label: "pi" | "cc",
  signal: AbortSignal
): Promise<void> {
  const before = rig.launches[label];
  process.kill(rig.stackPid, label === "pi" ? "SIGUSR2" : "SIGUSR1");
  const fresh = await waitFor(
    `the ${label === "pi" ? "Oh My Pi" : "Claude Code"} session's restart`,
    async () => {
      const read = readObject(await Bun.file(rig.manifest).text());
      const launches = fields(read.launches);
      const launch = launches[label];
      return typeof launch === "number" && launch > before ? (read as Rig) : undefined;
    },
    360000,
    signal
  );
  if (fresh[label].id !== rig[label].id) {
    throw new Error(`The ${label} session came back under another id`);
  }
  Object.assign(rig[label], fresh[label]);
  rig.launches = fresh.launches;
  rig.ccInbox = fresh.ccInbox;
}

/** Send native input blocks to the fresh Claude bridge and wait for its own receipt. */
export function claudeInput(
  socketPath: string,
  content: string,
  parts: Fields[],
  signal: AbortSignal
): Promise<void> {
  const id = crypto.randomUUID();
  return within(
    "Claude Code to take the inbox input",
    async ({ signal }) => {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      const socket = createConnection({ path: socketPath, signal }, () =>
        socket.write(`${JSON.stringify({ blocks: parts, content, id })}\n`)
      );
      let pending = "";
      socket.setEncoding("utf8");
      socket.on("data", (chunk: string) => {
        pending += chunk;
        const end = pending.indexOf("\n");
        if (end === -1) return;
        const reply = readObject(pending.slice(0, end));
        socket.destroy();
        if (reply.id === id && reply.ok === true) resolve();
        else reject(new Error("Claude Code's inbox refused the fixture input"));
      });
      socket.once("error", () => reject(new Error("Claude Code's inbox connection failed")));
      socket.once("close", () => reject(new Error("Claude Code's inbox closed without a receipt")));
      return promise;
    },
    30000,
    signal
  );
}

/**
 * An inputs watch on the Claude Code bridge's inbox (`inbox.go` in
 * packages/daemon/internal/claudebridge): once the bridge accepts it, the bridge reports each input
 * it writes to Claude Code, the last ones it wrote first, with the uuid of the row the input
 * becomes and, for an inbox line, the id its client wrote the line under. `lines` maps each such
 * row's uuid to that line id as the reports come, until `close`.
 */
export function watchPaneInputs(
  socketPath: string,
  signal: AbortSignal
): Promise<{ lines: ReadonlyMap<string, string>; close: () => void }> {
  const id = crypto.randomUUID();
  return within(
    "the Claude Code bridge to accept an inputs watch",
    ({ signal }) => {
      const lines = new Map<string, string>();
      const { promise, resolve, reject } = Promise.withResolvers<{
        lines: ReadonlyMap<string, string>;
        close: () => void;
      }>();
      const socket = createConnection({ path: socketPath, signal }, () =>
        socket.write(`${JSON.stringify({ id, kind: "inputs" })}\n`)
      );
      const close = () => socket.destroy();
      let accepted = false;
      let pending = "";
      socket.setEncoding("utf8");
      socket.on("data", (chunk: string) => {
        pending += chunk;
        for (let end = pending.indexOf("\n"); end !== -1; end = pending.indexOf("\n")) {
          const answer = readObject(pending.slice(0, end));
          pending = pending.slice(end + 1);
          if (answer.id !== id) continue;
          if (!accepted) {
            accepted = answer.ok === true;
            if (accepted) resolve({ lines, close });
            else {
              close();
              reject(new Error("The Claude Code bridge refused the inputs watch"));
            }
            continue;
          }
          const uuid = text(answer.uuid);
          const line = text(answer.line);
          if (answer.source === "inbox" && uuid !== "" && line !== "") lines.set(uuid, line);
        }
      });
      socket.once("error", () => reject(new Error("Claude Code's inbox connection failed")));
      socket.once("close", () =>
        reject(new Error("The Claude Code bridge closed the inputs watch before accepting it"))
      );
      return promise;
    },
    15000,
    signal
  );
}

/** A version-2 journal containing the one historical role the current host no longer writes. */
export async function legacySession(runtime: Runtime): Promise<Runtime> {
  const id = crypto.randomUUID();
  const date = new Date();
  const timestamp = date.toISOString();
  const cwd = join(runtime.home, "cwd");
  const path = join(runtime.home, "sessions", `${timestamp.replace(/[:.]/g, "-")}_${id}.jsonl`);
  const lines = [
    { cwd, id, timestamp, type: "session", version: 2 },
    {
      id: "5eed0001",
      parentId: null,
      timestamp,
      type: "message",
      message: {
        content: [{ type: "text", text: "CONVERSATION-LEGACY-HOOK-PRIVATE" }],
        customType: "conversation-legacy-hook",
        display: false,
        hookId: "conversation-legacy-hook",
        role: "hookMessage",
        timestamp: date.getTime(),
      },
    },
  ];
  await Bun.write(path, `${lines.map((line) => JSON.stringify(line)).join("\n")}\n`, {
    mode: 0o600,
  });
  return { ...runtime, id, transcript: path };
}
