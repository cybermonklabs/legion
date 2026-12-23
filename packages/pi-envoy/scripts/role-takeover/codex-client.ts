#!/usr/bin/env bun
import { randomBytes, randomUUID } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import { exitProcess } from "@legion/envoy-client/process-exit";
import type { Subprocess } from "bun";

const CODEX_DEFAULT_ENV = [
  "HOME",
  "LANG",
  "LC_ALL",
  "LOGNAME",
  "PATH",
  "SHELL",
  "TERM",
  "TMPDIR",
  "TZ",
  "USER",
] as const;

const QUEUE_POLL_MS = 50;

const QUEUE_EXIT_FLUSH_MS = 5_000;

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly session?: string;
}

interface Hook {
  readonly type?: string;
  readonly command?: string;
  readonly timeout?: number;
}

const codexHome = process.env["CODEX_HOME"] ?? "";
if (codexHome === "") throw new Error("codex: CODEX_HOME is required");
const queueDirectory = join(codexHome, "ncs-standin", "queue");
const takerFile = join(codexHome, "ncs-standin", "taker.json");

function startOf(pid: number): string | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
  } catch {
    return undefined;
  }
}

function writeWhole(file: string, text: string): void {
  const temporary = `${file}.${process.pid}.tmp`;
  writeFileSync(temporary, text, { mode: 0o600 });
  renameSync(temporary, file);
}

/** Hands the line `message` for `thread`, under the client id `clientId`, to the running session
 *  and answers once it took the line or refused it, or once no session process takes the queue. */
async function handOver(
  thread: string,
  message: string,
  clientId: string
): Promise<{ readonly ok: boolean; readonly error?: string }> {
  mkdirSync(queueDirectory, { recursive: true, mode: 0o700 });
  const name = `${Date.now()}-${randomBytes(4).toString("hex")}`;
  writeWhole(join(queueDirectory, `${name}.json`), JSON.stringify({ thread, message, clientId }));
  const answerFile = join(queueDirectory, `${name}.answer`);
  for (;;) {
    if (existsSync(answerFile)) {
      return JSON.parse(readFileSync(answerFile, "utf8")) as {
        readonly ok: boolean;
        readonly error?: string;
      };
    }
    let taker: { readonly pid?: unknown; readonly started?: unknown } = {};
    try {
      taker = JSON.parse(readFileSync(takerFile, "utf8"));
    } catch {}
    if (typeof taker.pid !== "number" || startOf(taker.pid) !== taker.started) {
      return { error: `no codex session is running for thread ${thread}`, ok: false };
    }
    await Bun.sleep(QUEUE_POLL_MS);
  }
}

async function queue(args: readonly string[]): Promise<never> {
  const clientId = Bun.randomUUIDv7();
  let thread: string | undefined;
  let message: string | undefined;
  for (let index = 0; index < args.length; index++) {
    const arg = args[index] ?? "";
    if (arg === "--thread") thread = args[++index];
    else if (arg.startsWith("--message=")) message = arg.slice("--message=".length);
    else if (arg === "--message") message = args[++index];
  }
  if (thread === undefined || message === undefined) {
    process.stderr.write("codex queue: --thread and --message are required\n");
    return await exitProcess(2, QUEUE_EXIT_FLUSH_MS);
  }
  const said = await handOver(thread, message, clientId);
  if (said.ok) {
    process.stdout.write(`Queued message for thread ${thread}.\n`);
    return await exitProcess(0, QUEUE_EXIT_FLUSH_MS);
  }
  process.stderr.write(`codex queue: ${said.error ?? "refused"}\n`);
  return await exitProcess(1, QUEUE_EXIT_FLUSH_MS);
}

/** `codex app-server` on stdio, as the plugin's queue reaches it where no app-server daemon runs:
 *  it answers each request at once, and a `thread/queue/add` once the session took its line, under
 *  the client id the request names, or with the error that refused it. It ends with its input. */
function appServer(): Promise<never> {
  const { promise } = Promise.withResolvers<never>();
  let buffer = "";
  process.stdin.setEncoding("utf8");
  process.stdin.on("data", (chunk: string) => {
    buffer += chunk;
    for (let at = buffer.indexOf("\n"); at >= 0; at = buffer.indexOf("\n")) {
      const message = JSON.parse(buffer.slice(0, at)) as {
        readonly id?: number | string;
        readonly method?: string;
        readonly params?: {
          readonly threadId?: string;
          readonly clientUserMessageId?: string;
          readonly input?: readonly { readonly text?: string }[];
        };
      };
      buffer = buffer.slice(at + 1);
      if (message.id === undefined) continue;
      const reply = (answer: object): void => {
        process.stdout.write(`${JSON.stringify({ id: message.id, jsonrpc: "2.0", ...answer })}\n`);
      };
      if (message.method !== "thread/queue/add") {
        reply({ result: {} });
        continue;
      }
      const { threadId = "", clientUserMessageId = "", input = [] } = message.params ?? {};
      void handOver(threadId, input[0]?.text ?? "", clientUserMessageId).then((said) =>
        reply(
          said.ok
            ? { result: { queuedSubmission: { clientUserMessageId, id: randomUUID(), input } } }
            : { error: { code: -32600, message: said.error ?? "refused" } }
        )
      );
    }
  });
  process.stdin.on("end", () => process.exit(0));
  return promise;
}

const argv = process.argv.slice(2);
if (argv[0] === "queue") await queue(argv.slice(1));
if (argv[0] === "app-server") await appServer();

const options = new Map<string, string>();
for (let index = 0; index < argv.length; index += 2) {
  const name = argv[index];
  const value = argv[index + 1];
  if (name === undefined || !name.startsWith("--") || value === undefined) {
    throw new Error(`codex: expected --name value pairs, got ${argv.join(" ")}`);
  }
  options.set(name.slice(2), value);
}
const required = (name: string): string => {
  const value = options.get(name);
  if (value === undefined) throw new Error(`codex: --${name} is required`);
  return value;
};
const pluginRoot = resolve(required("plugin"));
const cwd = resolve(required("cwd"));
const serverStderr = required("stderr");
const hookLog = required("hook-log");
const withhold = options.get("withhold-queue-answers") === "true";

const marketplace = basename(dirname(dirname(pluginRoot)));
const pluginName = basename(dirname(pluginRoot));
const pluginData = join(codexHome, "plugins", "data", `${pluginName}-${marketplace}`);
mkdirSync(pluginData, { recursive: true, mode: 0o700 });

const manifest = JSON.parse(
  readFileSync(join(pluginRoot, ".codex-plugin", "plugin.json"), "utf8")
) as {
  readonly mcpServers?: Record<
    string,
    {
      readonly command: string;
      readonly args?: readonly string[];
      readonly cwd?: string;
      readonly env_vars?: readonly string[];
    }
  >;
};
const declared = manifest.mcpServers?.["envoy"];
if (declared === undefined) {
  throw new Error(`codex: ${pluginRoot}'s manifest declares no envoy server`);
}

const serverEnv: Record<string, string> = {};
for (const name of [...CODEX_DEFAULT_ENV, ...(declared.env_vars ?? [])]) {
  const value = process.env[name];
  if (value !== undefined) serverEnv[name] = value;
}
const serverCommand = Bun.which(declared.command, { PATH: serverEnv["PATH"] ?? "" });
if (serverCommand === null) throw new Error(`codex: ${declared.command} is not on PATH`);

const child: Subprocess<"pipe", "pipe", "pipe"> = Bun.spawn(
  [serverCommand, ...(declared.args ?? [])],
  {
    cwd: resolve(pluginRoot, declared.cwd ?? "."),
    env: serverEnv,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  }
);

const answers = new Map<number, unknown>();
const waiters = new Map<number, () => void>();
let serverErr = "";

void (async () => {
  let buffered = "";
  for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
    buffered += chunk;
    for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
      const message = JSON.parse(buffered.slice(0, newline)) as { readonly id?: unknown };
      buffered = buffered.slice(newline + 1);
      if (typeof message.id !== "number") continue;
      answers.set(message.id, message);
      waiters.get(message.id)?.();
    }
  }
})();

void (async () => {
  for await (const chunk of child.stderr.pipeThrough(new TextDecoderStream())) {
    serverErr += chunk;
    await Bun.write(serverStderr, serverErr);
  }
})();

let nextRequestID = 0;

async function request(method: string, params: unknown): Promise<unknown> {
  nextRequestID += 1;
  const id = nextRequestID;
  const settled = Promise.withResolvers<void>();
  waiters.set(id, settled.resolve);
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  child.stdin.flush();
  const deadline = setTimeout(() => {
    settled.reject(new Error(`the MCP server did not answer ${method} within 60s: ${serverErr}`));
  }, 60_000);
  try {
    await settled.promise;
  } finally {
    clearTimeout(deadline);
    waiters.delete(id);
  }
  return answers.get(id);
}

const hooksFile = join(pluginRoot, "hooks", "hooks.json");
const hooks = existsSync(hooksFile)
  ? (
      JSON.parse(readFileSync(hooksFile, "utf8")) as {
        readonly hooks?: Record<string, readonly { readonly hooks?: readonly Hook[] }[]>;
      }
    ).hooks
  : undefined;

async function runHooks(event: string, input: Record<string, unknown>): Promise<void> {
  for (const group of hooks?.[event] ?? []) {
    for (const hook of group.hooks ?? []) {
      if (hook.type !== "command" || hook.command === undefined) continue;
      const ran = Bun.spawn(["sh", "-c", hook.command], {
        cwd,
        env: { ...process.env, PLUGIN_ROOT: pluginRoot, PLUGIN_DATA: pluginData },
        stdin: new Blob([JSON.stringify({ ...input, hook_event_name: event })]),
        stdout: "pipe",
        stderr: "pipe",
      });
      const timer = setTimeout(() => ran.kill("SIGKILL"), (hook.timeout ?? 60) * 1000);
      const [stdout, stderr, code] = await Promise.all([
        new Response(ran.stdout).text(),
        new Response(ran.stderr).text(),
        ran.exited,
      ]);
      clearTimeout(timer);
      appendFileSync(
        hookLog,
        `${JSON.stringify({ event, command: hook.command, code, stdout, stderr })}\n`
      );
    }
  }
}

let session = "";
let transcript = "";
let ordinal = 0;

function line(type: string, payload: Record<string, unknown>): void {
  appendFileSync(
    transcript,
    `${JSON.stringify({ timestamp: new Date().toISOString(), ordinal: ordinal++, type, payload })}\n`
  );
}

function openTranscript(id: string): void {
  const now = new Date();
  const stamp = now.toISOString().slice(0, 19).replaceAll(":", "-");
  const directory = join(
    codexHome,
    "sessions",
    stamp.slice(0, 4),
    stamp.slice(5, 7),
    stamp.slice(8, 10)
  );
  mkdirSync(directory, { recursive: true });
  session = id;
  transcript = join(directory, `rollout-${stamp}-${id}.jsonl`);
  ordinal = 0;
  line("session_meta", {
    session_id: id,
    id,
    timestamp: now.toISOString(),
    cwd,
    originator: "codex-tui",
    cli_version: "ncs-standin",
    source: "cli",
    thread_source: "user",
    model_provider: "standin",
  });
}

function turn(text: string, clientId: string): void {
  const turnId = randomUUID();
  const at = Date.now();
  line("turn_context", { turn_id: turnId, cwd, model: "standin-model" });
  line("event_msg", { type: "task_started", turn_id: turnId, started_at: Math.floor(at / 1000) });
  line("event_msg", {
    type: "item_completed",
    thread_id: session,
    turn_id: turnId,
    item: {
      type: "UserMessage",
      id: randomUUID(),
      client_id: clientId,
      content: [{ type: "text", text, text_elements: [] }],
    },
    started_at_ms: at,
    completed_at_ms: at,
  });
  line("event_msg", { type: "task_complete", turn_id: turnId, last_agent_message: null });
}

const delivered: string[] = [];

async function takeQueued(): Promise<void> {
  mkdirSync(queueDirectory, { recursive: true, mode: 0o700 });
  const taken = new Set<string>();
  for (;;) {
    for (const name of readdirSync(queueDirectory).sort()) {
      if (!name.endsWith(".json") || taken.has(name)) continue;
      taken.add(name);
      const asked = JSON.parse(readFileSync(join(queueDirectory, name), "utf8")) as {
        readonly thread: string;
        readonly message: string;
        readonly clientId: string;
      };
      const answerFile = join(queueDirectory, name.replace(/\.json$/, ".answer"));
      if (asked.thread !== session) {
        writeWhole(
          answerFile,
          JSON.stringify({ ok: false, error: `no thread ${asked.thread} is loaded` })
        );
        continue;
      }
      delivered.push(asked.message);
      if (withhold) continue;
      writeWhole(answerFile, JSON.stringify({ ok: true }));
      turn(asked.message, asked.clientId);
    }
    await Bun.sleep(QUEUE_POLL_MS);
  }
}

async function run(command: Command): Promise<Record<string, unknown>> {
  switch (command.op) {
    case "start":
    case "new": {
      if (command.session === undefined) throw new Error(`${command.op} needs a session id`);
      openTranscript(command.session);
      await runHooks("SessionStart", {
        session_id: command.session,
        transcript_path: transcript,
        cwd,
        source: command.op === "start" ? "startup" : "clear",
        model: "standin-model",
      });
      return { session, transcript };
    }
    case "deliveries":
      return { deliveries: [...delivered] };
    default:
      throw new Error(`unknown op ${command.op}`);
  }
}

function answer(reply: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(reply)}\n`);
}

rmSync(queueDirectory, { recursive: true, force: true });
mkdirSync(queueDirectory, { recursive: true, mode: 0o700 });
writeWhole(takerFile, JSON.stringify({ pid: process.pid, started: startOf(process.pid) }));
void takeQueued();
await request("initialize", {
  protocolVersion: "2025-06-18",
  capabilities: { elicitation: {} },
  clientInfo: { name: "codex-mcp-client", title: "Codex", version: "0.154.0" },
});
child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`);
child.stdin.flush();
await request("tools/list", {});
answer({ ready: true, pid: process.pid, serverPid: child.pid });

for await (const text of console) {
  const trimmed = text.trim();
  if (trimmed === "") continue;
  const command = JSON.parse(trimmed) as Command;
  const id = command.id ?? "";
  try {
    answer({ id, ok: true, ...(await run(command)) });
  } catch (error) {
    answer({ id, ok: false, error: error instanceof Error ? error.message : String(error) });
  }
}
if (session !== "") await runHooks("SessionEnd", { session_id: session, cwd });
child.stdin.end();
await Promise.race([child.exited, Bun.sleep(10_000)]);
process.exit(0);
