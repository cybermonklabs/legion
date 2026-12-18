/// <reference path="../../../packages/pi-shared/node_modules/@xterm/headless/typings/xterm-headless.d.ts" />
import { appendFileSync } from "node:fs";
import { copyFile, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { basename, dirname, join, resolve } from "node:path";
import type { Terminal as ScreenTerminal } from "@xterm/headless";
import type { ConversationPage } from "./live-conversation-browser";
import { userMessageOf } from "./live-conversation-codex";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  type Rig,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";

// The headless terminal emulator pi-shared installs. It reads the native TUI's actual screen, as
// the plugin's own native terminal test reads it through tmux (`codex-shared-real.test.ts`).
const { Terminal: Screen }: { Terminal: typeof ScreenTerminal } = createRequire(
  new URL("../../../packages/pi-shared/package.json", import.meta.url)
)("@xterm/headless");

/** The ordinary model the private installation names; the full TUI's session header shows it. */
const nativeModelName = "standin-model";
/** The native terminal's size, which its emulator shares. */
const terminalSize = { cols: 140, rows: 42 };
/** The most screen lines and raw output characters a failure keeps as evidence. */
const keptScreenLines = 400;
const keptOutputChars = 65536;

/** The visible rows of the emulated screen, top to bottom, as `tmux capture-pane` reads them. */
function visibleRows(screen: ScreenTerminal): string {
  const buffer = screen.buffer.active;
  return Array.from(
    { length: screen.rows },
    (_, row) => buffer.getLine(buffer.baseY + row)?.translateToString(true) ?? ""
  ).join("\n");
}

/** Whether a session header on the screen still says `model: loading`, as the provisional startup
 *  composer draws it (`startup_session_header`, tui/src/startup_draft.rs in 0.154.0). */
function headerLoading(rows: string): boolean {
  for (let at = rows.indexOf("model:"); at >= 0; at = rows.indexOf("model:", at + 6)) {
    if (
      rows
        .slice(at + 6)
        .trimStart()
        .startsWith("loading")
    )
      return true;
  }
  return false;
}

/** The composer's text on the cursor's row, after its `›` prompt, or undefined where that row is no
 *  composer: the line form `codex-shared-real.test.ts` reads, read forward once. */
function composerAtCursor(screen: ScreenTerminal): string | undefined {
  const buffer = screen.buffer.active;
  const line = buffer.getLine(buffer.baseY + buffer.cursorY)?.translateToString(true) ?? "";
  const prompt = line.indexOf("›");
  if (prompt < 0 || line.slice(line.lastIndexOf("│", prompt) + 1, prompt).trim() !== "") {
    return undefined;
  }
  const rest = line.slice(prompt + 1);
  if (rest !== "" && rest[0] !== " " && rest[0] !== "\t") return undefined;
  return rest.slice(1);
}

/** Whether a composer owns the cursor empty, with bracketed paste on, so a paste goes into it. */
function composerEmpty(screen: ScreenTerminal): boolean {
  const text = composerAtCursor(screen);
  return screen.modes.bracketedPasteMode && (text === "" || text?.startsWith("Ask Codex") === true);
}

/** Whether the full chat composer, not the provisional startup one, owns the cursor empty. The
 *  startup composer draws the same placeholder but drops Enter (`handle_startup_draft_key`,
 *  tui/src/startup_draft.rs), so the configured model in the session header is what tells them
 *  apart, as in the plugin's native terminal test. Startup happens once, so later turns, whose
 *  rows can scroll the header away, need only `composerEmpty`. */
function composerReady(screen: ScreenTerminal): boolean {
  const rows = visibleRows(screen);
  return composerEmpty(screen) && !headerLoading(rows) && rows.includes(nativeModelName);
}

/** One held request of a planned turn: whether it arrived, whether its release came first, and
 *  what lets it answer. */
type Step = { entered: boolean; opened: boolean; resolve?: () => void };
type Plan = { steps: Step[]; tools: boolean; messages?: number };

type ModelHold = { entered(step?: number): boolean; release(step?: number): void };
type NativeModel = {
  url: string;
  requests(): number;
  padding(marker: string, messages: number): void;
  /** Holds the turn's first request, or with `tools`, each of its first `tools` requests, each of
   *  which then answers a real `exec_command` call, until that step is released. */
  hold(marker: string, tools?: number): ModelHold;
  close(): Promise<void>;
};

/** Only the ordinary model is scripted. Codex writes every turn, tool call and rollout row. */
function startModel(): NativeModel {
  const plans = new Map<string, Plan>();
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
        return new Response("Only Responses requests are supported", { status: 404 });
      }
      const body = fields(await request.json());
      const number = ++requests;
      const input = blocks(body.input);
      const latest = JSON.stringify(input.filter((item) => item.role === "user").at(-1)?.content);
      const title = fields(fields(body.text).format).type === "json_schema";
      const planned = title ? undefined : [...plans].find(([marker]) => latest?.includes(marker));
      const plan = planned?.[1];
      // A turn's step is how many of this plan's own calls Codex has already answered.
      const callPrefix = `call_native_origin_${planned?.[0]}_`;
      const answered = input.filter(
        (item) => item.type === "function_call_output" && text(item.call_id).startsWith(callPrefix)
      ).length;
      const step = plan?.steps[answered];
      if (step !== undefined && !step.entered && !step.opened) {
        const { promise, resolve: release } = Promise.withResolvers<void>();
        step.resolve = release;
        step.entered = true;
        await promise;
      }
      const callId = `${callPrefix}${answered}`;
      const tool = plan?.tools === true && answered < plan.steps.length;
      const output: Fields[] = tool
        ? [
            {
              type: "function_call",
              id: `fc_native_origin_${number}`,
              call_id: callId,
              name: "exec_command",
              arguments: JSON.stringify({ cmd: "true" }),
            },
          ]
        : Array.from({ length: title ? 1 : (plan?.messages ?? 1) }, (_, index) => ({
            type: "message",
            role: "assistant",
            id: `msg_native_origin_${number}_${index}`,
            status: "completed",
            content: [
              {
                type: "output_text",
                annotations: [],
                text: title
                  ? JSON.stringify({ title: "Native sender origin" })
                  : `Native reply ${number}.${index}.`,
              },
            ],
          }));
      const id = `resp_native_origin_${number}`;
      const events = [
        { type: "response.created", response: { id } },
        ...output.map((item) => ({ type: "response.output_item.done", item })),
        {
          type: "response.completed",
          response: {
            id,
            usage: {
              input_tokens: 1,
              input_tokens_details: { cached_tokens: 0 },
              output_tokens: output.length,
              output_tokens_details: { reasoning_tokens: 0 },
              total_tokens: output.length + 1,
            },
          },
        },
      ];
      return new Response(
        events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
        { headers: { "content-type": "text/event-stream" } }
      );
    },
  });
  return {
    url: `${server.url.origin}/v1`,
    requests: () => requests,
    padding(marker: string, messages: number) {
      plans.set(marker, { steps: [], tools: false, messages });
    },
    hold(marker: string, tools = 0) {
      const steps = Array.from(
        { length: Math.max(1, tools) },
        (): Step => ({
          entered: false,
          opened: false,
        })
      );
      plans.set(marker, { steps, tools: tools > 0 });
      return {
        entered: (step = 0) => steps[step]?.entered === true,
        release: (step = 0) => {
          const held = steps[step];
          if (held === undefined) return;
          held.opened = true;
          held.resolve?.();
          held.resolve = undefined;
        },
      };
    },
    async close() {
      for (const plan of plans.values()) for (const step of plan.steps) step.resolve?.();
      await server.stop(true);
    },
  };
}

export type NativeCodexThread = { id: string; journal: Journal };

export function nativeWords(item: Fields): string {
  return blocks(item.content)
    .map((part) => text(part.text))
    .join("\n");
}

/** Resolve the npm launcher's actual executable, so the version and digest name the producer. */
async function nativeExecutable(selected: string): Promise<string> {
  const entry = await realpath(selected);
  const file = Bun.file(entry);
  const magic = new Uint8Array(await file.slice(0, 4).arrayBuffer());
  if (magic[0] === 0x7f && magic[1] === 0x45 && magic[2] === 0x4c && magic[3] === 0x46)
    return entry;
  const require = createRequire(entry);
  const platform = process.arch === "arm64" ? "aarch64" : "x86_64";
  let vendor: string;
  try {
    const pkg = require.resolve(
      `@openai/codex-linux-${process.arch === "arm64" ? "arm64" : "x64"}/package.json`
    );
    vendor = join(dirname(pkg), "vendor");
  } catch {
    vendor = resolve(dirname(entry), "../vendor");
  }
  return realpath(join(vendor, `${platform}-unknown-linux-musl`, "bin/codex"));
}

export type NativeCodexOptions = {
  rig: Rig;
  scratch: string;
  evidence: string;
  realtimeUrl: string;
  cli?: string;
  signal: AbortSignal;
};

export type NativeCodex = {
  receipt: Fields;
  pluginData: string;
  cwd: string;
  model: NativeModel;
  packets: Journal;
  call(method: string, params: Fields): Promise<Fields>;
  startThread(): Promise<NativeCodexThread>;
  startTurn(target: NativeCodexThread, body: string, overrides?: Fields): Promise<string>;
  completed(target: NativeCodexThread, turn: string): Promise<void>;
  user(target: NativeCodexThread, marker: string, after?: number): Promise<TranscriptRow>;
  registered(target: NativeCodexThread): Promise<unknown>;
  startTerminal(bootstrap: string): Promise<NativeCodexThread>;
  submit(body: string): void;
  terminalCompleted(target: NativeCodexThread, row: TranscriptRow): Promise<void>;
  execThread(body: string): Promise<NativeCodexThread>;
  pad(
    view: ConversationPage,
    target: NativeCodexThread,
    terminalInput: boolean
  ): Promise<{
    rows: number;
    characters: number;
    modelCalls: number;
  }>;
  close(): Promise<void>;
};

async function pinnedCodexVersion(): Promise<string> {
  const [version = ""] = (await readFile(new URL("../../../.codex-pin", import.meta.url), "utf8"))
    .trim()
    .split(/\s+/);
  if (!/^[0-9]+\.[0-9]+\.[0-9]+$/.test(version)) {
    throw new Error(`.codex-pin names '${version}', not a version`);
  }
  return version;
}

/** How the native turn `turn` of `thread` ended, from the app server's notifications `packets` and
 *  the thread's rollout `rows`, or undefined while it runs. A turn the app server started ends at
 *  its `turn/completed`. Codex persists a turn it runs without inference, the realtime transcript
 *  tail it keeps at an explicit stop, to the rollout alone, with no turn notification
 *  (codex-rs/core/src/realtime_conversation/transcript_tail.rs:83-84 at rust-v0.171.0), so a turn
 *  the app server never started ends at the rollout's `task_complete`. */
export function nativeTurnEnd(
  packets: readonly Fields[],
  rows: readonly Fields[],
  thread: string,
  turn: string
): "completed" | "failed" | undefined {
  let started = false;
  for (const row of packets) {
    const params = fields(row.params);
    if (params.threadId !== thread || fields(params.turn).id !== turn) continue;
    if (row.method === "turn/completed") {
      return fields(params.turn).status === "completed" ? "completed" : "failed";
    }
    if (row.method === "turn/started") started = true;
  }
  if (started) return undefined;
  const ended = rows.find(
    (row) =>
      row.type === "event_msg" &&
      fields(row.payload).type === "task_complete" &&
      fields(row.payload).turn_id === turn
  );
  if (ended === undefined) return undefined;
  const error = fields(ended.payload).error;
  return error === undefined || error === null ? "completed" : "failed";
}

/** A scenario-owned native installation. It never reads the stack's credential file. */
export async function startNativeCodex(options: NativeCodexOptions): Promise<NativeCodex> {
  const { rig, signal } = options;
  const pinned = await pinnedCodexVersion();
  const selected =
    options.cli ??
    process.env.SESSION_DELIVERY_NATIVE_CODEX ??
    process.env.LEGION_TEST_CODEX ??
    Bun.which("codex");
  if (!selected)
    throw new Error(`Set SESSION_DELIVERY_NATIVE_CODEX or --native-codex to Codex ${pinned}`);
  const binary = await nativeExecutable(selected);
  // This call's own scratch directory, the only one its cleanup removes.
  const root = await mkdtemp(join(await realpath(options.scratch), "nco."));
  const evidence = options.evidence;
  const home = join(root, "home");
  const codexHome = join(root, "c");
  const cwd = join(root, "work");
  const temp = join(root, "tmp");
  const env = {
    PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
    HOME: home,
    CODEX_HOME: codexHome,
    TMPDIR: temp,
    XDG_CONFIG_HOME: join(home, ".config"),
    XDG_STATE_HOME: join(home, ".local/state"),
    ENVOY_CONFIG_FILE: join(rig.cc.home, "config/envoy.json"),
    ENVOY_HEARTBEAT_MS: "1000",
    TERM: "xterm-256color",
    LANG: "C.UTF-8",
  };
  const children: Bun.Subprocess[] = [];
  let terminal: Bun.Terminal | undefined;
  let screen: ScreenTerminal | undefined;
  let terminalOutput = "";
  let closing: Promise<void> | undefined;
  // Set as the start makes each, so the cleanup of a start that failed part way stops the model
  // only once it started, and keeps the installation's state only once its directories exist.
  let stopModel: (() => Promise<void>) | undefined;
  let installed = false;
  const threads = new Map<string, NativeCodexThread>();
  const commands = join(evidence, "native-commands.jsonl");
  const writeEvidence = (file: string, value: unknown) =>
    appendFileSync(file, `${JSON.stringify(value)}\n`, { mode: 0o600 });

  function spawn(argv: string[], stdout: string) {
    const child = Bun.spawn([binary, ...argv], {
      cwd,
      env,
      detached: true,
      stdin: "pipe",
      stdout: Bun.file(stdout),
      stderr: Bun.file(`${stdout}.stderr`),
    });
    children.push(child);
    return child;
  }
  async function command(argv: string[], label: string) {
    const output = join(evidence, `${label}.log`);
    const child = spawn(argv, output);
    child.stdin.end();
    const code = await waitFor(label, async () => child.exitCode ?? undefined, 60000, signal);
    if (code !== 0) throw new Error(`Native ${label} exited ${code}; see ${output}.stderr`);
    return (await readFile(output, "utf8")).trim();
  }
  const onAbort = () => {
    void close().catch(() => undefined);
  };
  /** The terminal as a failure left it: the emulated screen and its state, and the raw output's
   *  tail, kept before any process is stopped. */
  async function keepTerminalState() {
    const kept = screen;
    if (kept === undefined) return;
    // The emulator parses what it is fed asynchronously; an empty write's callback runs once
    // everything before it is parsed.
    const parsed = Promise.withResolvers<void>();
    kept.write("", () => parsed.resolve());
    await parsed.promise;
    const buffer = kept.buffer.active;
    const lines: string[] = [];
    for (let row = Math.max(0, buffer.length - keptScreenLines); row < buffer.length; row++) {
      lines.push(buffer.getLine(row)?.translateToString(true) ?? "");
    }
    const state = {
      ...terminalSize,
      baseY: buffer.baseY,
      cursorX: buffer.cursorX,
      cursorY: buffer.cursorY,
      bracketedPasteMode: kept.modes.bracketedPasteMode,
      headerLoading: headerLoading(visibleRows(kept)),
      composer: composerAtCursor(kept) ?? null,
    };
    await writeFile(
      join(evidence, "native-terminal-screen.txt"),
      `${JSON.stringify(state)}\n${lines.join("\n")}\n`,
      { mode: 0o600 }
    );
    await writeFile(join(evidence, "native-terminal-output.log"), terminalOutput, { mode: 0o600 });
  }
  /** What the plugin's inbox held when the run ended, before a stopping server withdraws a waiting
   *  line: each file under `codex-inbox/` (waiting, taken, queued, contexts, sent) and, for each
   *  delivery it records, whose it is and how long its words were, never the words. */
  async function keepInboxState() {
    const facts: Fields[] = [];
    for await (const name of new Bun.Glob("plugins/data/*/codex-inbox/**/*.json").scan(codexHome)) {
      const raw = await readFile(join(codexHome, name), "utf8").catch(
        (error: NodeJS.ErrnoException) => {
          // Taken by the hook or a sweep meanwhile.
          if (error.code === "ENOENT") return undefined;
          throw error;
        }
      );
      if (raw === undefined) continue;
      const record = fields(JSON.parse(raw));
      const entries = Array.isArray(record.sent)
        ? blocks(record.sent)
        : Array.isArray(record.items)
          ? blocks(record.items)
          : [record];
      facts.push({
        file: name.slice(name.indexOf("codex-inbox/")),
        entries: entries.map((entry) => ({
          eventId: entry.eventId,
          dispatchMessageId: entry.dispatchMessageId,
          at: entry.at,
          cut: entry.cut,
          contentChars: typeof entry.content === "string" ? entry.content.length : undefined,
        })),
      });
    }
    await writeFile(
      join(evidence, "native-inbox-state.json"),
      `${JSON.stringify(facts, null, 2)}\n`,
      { mode: 0o600 }
    );
  }
  /** Every rollout this private installation wrote, matched to a case or not. */
  async function keepRollouts() {
    const kept = join(evidence, "rollouts");
    await mkdir(kept, { recursive: true, mode: 0o700 });
    for await (const name of new Bun.Glob("sessions/**/*.jsonl").scan(codexHome)) {
      await copyFile(join(codexHome, name), join(kept, basename(name)));
    }
  }
  async function cleanup() {
    signal.removeEventListener("abort", onAbort);
    const problems: unknown[] = [];
    const step = async (run: () => Promise<void>) => {
      try {
        await run();
      } catch (error) {
        problems.push(error);
      }
    };
    // A start that failed before the installation's directories existed ran nothing in it.
    if (installed) {
      await step(keepTerminalState);
      await step(keepInboxState);
      await step(stopProcesses);
      terminal?.close();
      screen?.dispose();
      await step(keepRollouts);
    }
    if (stopModel !== undefined) await step(stopModel);
    await rm(root, { recursive: true, force: true });
    if (problems.length === 1) throw problems[0];
    if (problems.length > 1) throw new AggregateError(problems, "Native Codex cleanup failed");
  }
  /** Stops and reaps every process this installation started, and every plugin process that still
   *  runs in it. */
  async function stopProcesses() {
    const pluginPids = new Set<number>();
    for await (const name of new Bun.Glob("plugins/data/**/codex-servers/**/*.json").scan(
      codexHome
    )) {
      const raw = await readFile(join(codexHome, name), "utf8").catch(
        (error: NodeJS.ErrnoException) => {
          if (error.code === "ENOENT") return "{}";
          throw error;
        }
      );
      const entry = fields(JSON.parse(raw));
      if (typeof entry.pid === "number" && Number.isSafeInteger(entry.pid))
        pluginPids.add(entry.pid);
    }
    const stillOurs = async (pid: number) => {
      const directory = await realpath(`/proc/${pid}/cwd`).catch((error: NodeJS.ErrnoException) => {
        if (error.code === "ENOENT" || error.code === "ESRCH") return "";
        // Every process this installation starts runs as this user with a cwd it can read, so an
        // unreadable cwd means the pid now names another process: one that reused it after exit.
        if (error.code === "EACCES" || error.code === "EPERM") return "";
        throw error;
      });
      return directory.startsWith(`${codexHome}/plugins/`);
    };
    for (const child of children) {
      if (child.exitCode !== null) continue;
      try {
        process.kill(-child.pid, "SIGTERM");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
      }
    }
    for (const child of children) {
      if (child.exitCode === null) {
        const timer = setTimeout(() => {
          try {
            process.kill(-child.pid, "SIGKILL");
          } catch {
            /* Already reaped. */
          }
        }, 10000);
        try {
          await child.exited;
        } finally {
          clearTimeout(timer);
        }
      }
    }
    // Shared-app-server standbys can start in a detached process group. Let their own
    // parent-exit path finish; kill only a still-running process in this private installation.
    for (const pid of pluginPids) {
      try {
        await waitFor(
          "the native plugin process to stop",
          async () => ((await stillOurs(pid)) ? undefined : true),
          10000
        );
      } catch (error) {
        if (!(error instanceof WaitTimeout)) throw error;
        if (await stillOurs(pid)) {
          try {
            process.kill(pid, "SIGKILL");
          } catch (error) {
            if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
          }
        }
        await waitFor(
          "the stopped native plugin process",
          async () => ((await stillOurs(pid)) ? undefined : true),
          10000
        );
      }
    }
  }
  function close(): Promise<void> {
    closing ??= cleanup();
    return closing;
  }

  try {
    await mkdir(evidence, { recursive: true, mode: 0o700 });
    const model = startModel();
    stopModel = () => model.close();
    for (const path of [home, codexHome, cwd, temp]) await mkdir(path, { recursive: true });
    installed = true;
    signal.addEventListener("abort", onAbort, { once: true });
    const version = await command(["--version"], "native-version");
    if (version !== `codex-cli ${pinned}`)
      throw new Error(`Expected codex-cli ${pinned}, the release .codex-pin names, got ${version}`);
    const sha256 = new Bun.CryptoHasher("sha256")
      .update(await Bun.file(binary).arrayBuffer())
      .digest("hex");
    await writeFile(
      join(codexHome, "config.toml"),
      [
        `model = ${JSON.stringify(nativeModelName)}`,
        'model_provider = "standin"',
        'approval_policy = "never"',
        'sandbox_mode = "danger-full-access"',
        "check_for_update_on_startup = false",
        `experimental_realtime_ws_base_url = ${JSON.stringify(options.realtimeUrl)}`,
        "[features]",
        "realtime_conversation = true",
        "[analytics]",
        "enabled = false",
        "[model_providers.standin]",
        'name = "standin"',
        `base_url = ${JSON.stringify(model.url)}`,
        'wire_api = "responses"',
        // Native realtime insists on a key even for a local peer. This is not a credential.
        'experimental_bearer_token = "synthetic-local-only-no-credential"',
        "requires_openai_auth = false",
        `[projects.${JSON.stringify(cwd)}]`,
        'trust_level = "trusted"',
        "",
      ].join("\n"),
      { mode: 0o600 }
    );
    const market = join(dirname(rig.manifest), "codex-market");
    const marketplace = fields(
      JSON.parse(await readFile(join(market, ".agents/plugins/marketplace.json"), "utf8"))
    );
    const marketName = text(marketplace.name);
    if (!marketName) throw new Error("The stack's native marketplace has no name");
    // The count of hooks Codex must list comes from the hooks file of the plugin the stack packed,
    // so it holds whichever build that is: the head's, or an older `--plugins-from` revision's.
    // Codex lists each command hook of each event as one hook.
    const listing = blocks(marketplace.plugins).find((plugin) => plugin.name === "codex-envoy");
    const pluginPath = text(fields(listing?.source).path);
    if (!pluginPath) throw new Error("The stack's native marketplace names no codex-envoy path");
    const hooksFile = resolve(market, pluginPath, "hooks/hooks.json");
    let pluginHooks: Fields;
    try {
      pluginHooks = fields(fields(JSON.parse(await readFile(hooksFile, "utf8"))).hooks);
    } catch (error) {
      throw new Error(
        `Cannot read the installed codex-envoy plugin's hooks in ${hooksFile}: ${error}`
      );
    }
    const expectedHooks = Object.values(pluginHooks)
      .flatMap((entries) => blocks(entries))
      .flatMap((entry) => blocks(entry.hooks))
      .filter((hook) => hook.type === "command").length;
    if (expectedHooks === 0)
      throw new Error(`The installed codex-envoy plugin declares no command hook in ${hooksFile}`);
    await command(["plugin", "marketplace", "add", market], "native-marketplace");
    await command(["plugin", "add", `codex-envoy@${marketName}`], "native-plugin");
    const pluginData = join(codexHome, "plugins/data", `codex-envoy-${marketName}`);
    const packetsFile = join(evidence, "native-app-server.jsonl");
    const child = spawn(["app-server", "--stdio"], packetsFile);
    const packets = new Journal(packetsFile);
    let sequence = 0;
    async function call(method: string, params: Fields): Promise<Fields> {
      const id = ++sequence;
      signal.throwIfAborted();
      writeEvidence(commands, { method, params, id });
      child.stdin.write(`${JSON.stringify({ method, params, id })}\n`);
      await child.stdin.flush();
      const reply = await waitFor(
        `native ${method}`,
        async () => {
          const reply = (await packets.read()).find((row) => row.id === id);
          if (reply) return reply;
          if (child.exitCode !== null)
            throw new Error(`Native app-server exited ${child.exitCode}`);
          return undefined;
        },
        60000,
        signal
      );
      if (reply.error !== undefined)
        throw new Error(`Native ${method} refused; see ${packetsFile}`);
      return fields(reply.result);
    }
    await call("initialize", {
      clientInfo: { name: "native_sender_origin", version: "1" },
      capabilities: { experimentalApi: true },
    });
    child.stdin.write(`${JSON.stringify({ method: "initialized", params: {} })}\n`);
    await child.stdin.flush();
    const hooks = async () =>
      blocks((await call("hooks/list", { cwds: [cwd] })).data)
        .flatMap((entry) => blocks(entry.hooks))
        .filter((hook) => text(hook.pluginId).includes("codex-envoy"));
    const declared = await hooks();
    const keyed = declared.filter((hook) => hook.key && hook.currentHash).length;
    if (declared.length !== expectedHooks || keyed !== expectedHooks) {
      throw new Error(
        `Native Codex listed ${declared.length} codex-envoy hooks, ${keyed} with a key and a currentHash, of the ${expectedHooks} the installed plugin declares`
      );
    }
    await call("config/batchWrite", {
      edits: declared.map((hook) => ({
        keyPath: `hooks.state.${JSON.stringify(hook.key)}.trusted_hash`,
        value: hook.currentHash,
        mergeStrategy: "upsert",
      })),
    });
    const trusted = await hooks();
    const trustedCount = trusted.filter((hook) => hook.trustStatus === "trusted").length;
    if (trusted.length !== expectedHooks || trustedCount !== expectedHooks) {
      throw new Error(
        `Native Codex listed ${trusted.length} codex-envoy hooks after the trust write, ${trustedCount} trusted, of the ${expectedHooks} the installed plugin declares`
      );
    }
    const receipt = {
      binary,
      version,
      sha256,
      marketplace: market,
      pluginData,
      expectedHooks,
      hooks: trusted,
      noRealtimeModel: true,
    };
    await writeFile(
      join(evidence, "native-runtime.json"),
      `${JSON.stringify(receipt, null, 2)}\n`,
      { mode: 0o600 }
    );

    async function thread(id: string): Promise<NativeCodexThread> {
      const found = threads.get(id);
      if (found) return found;
      const transcript = await waitFor(
        "the native thread's rollout",
        async () => {
          for await (const name of new Bun.Glob("sessions/**/*.jsonl").scan(codexHome)) {
            if (name.endsWith(`${id}.jsonl`)) return join(codexHome, name);
          }
          return undefined;
        },
        60000,
        signal
      );
      const created = { id, journal: new Journal(transcript) };
      threads.set(id, created);
      return created;
    }
    async function startThread(): Promise<NativeCodexThread> {
      const result = await call("thread/start", {
        cwd,
        approvalPolicy: "never",
        sandbox: "danger-full-access",
      });
      const native = fields(result.thread);
      const id = text(native.id);
      const transcript = text(native.path);
      if (!id || !transcript) throw new Error("Native thread/start returned no persistent rollout");
      const created = { id, journal: new Journal(transcript) };
      threads.set(id, created);
      return created;
    }
    async function startTurn(
      target: NativeCodexThread,
      body: string,
      overrides: Fields = {}
    ): Promise<string> {
      const result = await call("turn/start", {
        threadId: target.id,
        input: [{ type: "text", text: body }],
        ...overrides,
      });
      return text(fields(result.turn).id);
    }
    async function completed(target: NativeCodexThread, turn: string): Promise<void> {
      const end = await waitFor(
        "the native turn's completion",
        async () =>
          nativeTurnEnd(await packets.read(), await target.journal.read(), target.id, turn),
        90000,
        signal
      );
      if (end !== "completed") throw new Error("Native turn did not complete successfully");
    }
    async function user(
      target: NativeCodexThread,
      marker: string,
      after = 0
    ): Promise<TranscriptRow> {
      return waitFor(
        "the native UserMessage",
        async () =>
          (await target.journal.read()).find((row) => {
            const item = userMessageOf(row);
            return row.line > after && item !== undefined && nativeWords(item).includes(marker);
          }),
        90000,
        signal
      );
    }
    async function registered(target: NativeCodexThread) {
      return waitFor(
        "native SessionStart, listener and Dispatch registration",
        async () => {
          let record: Fields | undefined;
          for await (const name of new Bun.Glob("codex-sessions/**/*.json").scan(pluginData)) {
            const candidate = fields(JSON.parse(await readFile(join(pluginData, name), "utf8")));
            if (candidate.session_id === target.id) {
              record = candidate;
              break;
            }
          }
          if (!record) return undefined;
          const [listener, agents] = await Promise.all([
            fetch(`${rig.listener}/v1/sessions`, { signal }).then((response) => response.json()),
            fetch(`${rig.url}/api/v1/agents`, {
              headers: { "X-Dispatch-User": rig.person },
              signal,
            }).then((response) => response.json()),
          ]);
          const listenerRows = blocks(listener).filter((row) => row.session_id === target.id);
          const dispatchRows = blocks(agents).filter((row) => row.session_id === target.id);
          if (listenerRows.length !== 1 || dispatchRows.length !== 1) return undefined;
          if (listenerRows[0]?.plugin !== "@sjawhar/codex-envoy")
            throw new Error("Native thread registered the wrong plugin");
          // Keep only identity facts, never a registry entry's transport/auth configuration.
          const result = {
            sessionStart: record,
            listener: { session_id: listenerRows[0]?.session_id, plugin: listenerRows[0]?.plugin },
            dispatch: { session_id: dispatchRows[0]?.session_id },
          };
          await writeFile(
            join(evidence, `${target.id}.registration.json`),
            `${JSON.stringify(result, null, 2)}\n`,
            { mode: 0o600 }
          );
          return result;
        },
        90000,
        signal
      );
    }
    async function startTerminal(bootstrap: string): Promise<NativeCodexThread> {
      if (terminal) throw new Error("A native terminal is already running");
      const emulator = new Screen({ ...terminalSize, allowProposedApi: true });
      screen = emulator;
      const decoder = new TextDecoder();
      const tty = new Bun.Terminal({
        ...terminalSize,
        data(_current, bytes) {
          const chunk = decoder.decode(bytes, { stream: true });
          terminalOutput = (terminalOutput + chunk).slice(-keptOutputChars);
          emulator.write(chunk);
        },
      });
      terminal = tty;
      // The emulator answers the TUI's terminal queries (cursor position, device attributes) as
      // the terminal it draws on, from its own state.
      emulator.onData((reply) => tty.write(reply));
      const running = Bun.spawn(
        [binary, "--no-alt-screen", "--dangerously-bypass-approvals-and-sandbox", "-C", cwd],
        {
          cwd,
          env,
          detached: true,
          terminal: tty,
        }
      );
      children.push(running);
      await waitFor(
        "the native Codex terminal's full composer (see native-terminal-screen.txt)",
        async () => {
          if (running.exitCode !== null || tty.closed)
            throw new Error("Native terminal closed during startup");
          return composerReady(emulator) || undefined;
        },
        90000,
        signal
      );
      submit(bootstrap);
      return waitFor(
        "the native terminal's thread id",
        async () => {
          for await (const name of new Bun.Glob("sessions/**/*.jsonl").scan(codexHome)) {
            const journal = new Journal(join(codexHome, name));
            const rows = await journal.read();
            if (
              !rows.some((row) => {
                const item = userMessageOf(row);
                return item && nativeWords(item) === bootstrap;
              })
            )
              continue;
            const meta = rows.find((row) => row.type === "session_meta");
            const id = text(fields(meta?.payload).id);
            const target = { id, journal };
            threads.set(id, target);
            return target;
          }
          return undefined;
        },
        90000,
        signal
      );
    }
    function submit(body: string) {
      signal.throwIfAborted();
      if (!terminal || terminal.closed || screen === undefined)
        throw new Error("The native terminal is not open");
      // A paste a disabled or a non-empty composer would take without submitting fails here.
      if (!composerEmpty(screen)) {
        throw new Error(
          "The native terminal's full composer did not own the cursor empty; see native-terminal-screen.txt"
        );
      }
      writeEvidence(commands, { method: "terminal/bracketed-paste", body });
      terminal.write(`\x1b[200~${body}\x1b[201~\r`);
    }
    async function terminalCompleted(target: NativeCodexThread, row: TranscriptRow) {
      const turn = text(fields(row.payload).turn_id);
      await waitFor(
        "the terminal's native task_complete",
        async () =>
          (await target.journal.read()).find(
            (later) =>
              later.line > row.line &&
              later.type === "event_msg" &&
              fields(later.payload).type === "task_complete" &&
              fields(later.payload).turn_id === turn
          ),
        90000,
        signal
      );
    }
    async function execThread(body: string): Promise<NativeCodexThread> {
      const stdout = await command(
        [
          "exec",
          "--json",
          "--skip-git-repo-check",
          "--dangerously-bypass-approvals-and-sandbox",
          "-C",
          cwd,
          body,
        ],
        "native-exec"
      );
      const event = stdout
        .split("\n")
        .map((line) => fields(JSON.parse(line)))
        .find((row) => row.type === "thread.started");
      const target = await thread(text(event?.thread_id));
      await call("thread/resume", {
        threadId: target.id,
        cwd,
        approvalPolicy: "never",
        sandbox: "danger-full-access",
      });
      return target;
    }
    async function pad(view: ConversationPage, target: NativeCodexThread, terminalInput: boolean) {
      const marker = `NATIVE-PADDING-${crypto.randomUUID()}`;
      const before = (await target.journal.read()).length;
      const asked = model.requests();
      // Multiple native model messages in one native turn keep this proof small and deterministic.
      model.padding(marker, 205);
      if (terminalInput) {
        submit(marker);
        await terminalCompleted(target, await user(target, marker, before));
      } else {
        await completed(target, await startTurn(target, marker));
      }
      const rows = (await target.journal.read()).filter(
        (row) =>
          row.line > before &&
          row.type === "response_item" &&
          fields(row.payload).role === "assistant"
      );
      const ids = new Set(rows.map((row) => text(fields(row.payload).id)));
      if (ids.size < 205 || ids.has(""))
        throw new Error("Native padding wrote fewer than 205 distinct assistant rows");
      await waitFor(
        "all drawable padding rows through the real plugin",
        async () => {
          const frames = new Set(
            view.frames.flatMap(({ frame }) =>
              frame.kind === "message" && ids.has(text(fields(frame.message).id))
                ? [text(fields(frame.message).id)]
                : []
            )
          );
          return frames.size === ids.size ? true : undefined;
        },
        90000,
        signal
      );
      return {
        rows: ids.size,
        characters: rows.reduce((sum, row) => sum + nativeWords(fields(row.payload)).length, 0),
        modelCalls: model.requests() - asked,
      };
    }
    return {
      receipt,
      pluginData,
      cwd,
      model,
      packets,
      call,
      startThread,
      startTurn,
      completed,
      user,
      registered,
      startTerminal,
      submit,
      terminalCompleted,
      execThread,
      pad,
      close,
    };
  } catch (error) {
    await close();
    throw error;
  }
}
