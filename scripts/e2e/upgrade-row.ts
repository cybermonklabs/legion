#!/usr/bin/env bun
// The helper of scripts/e2e/upgrade-row.sh. Subcommands:
//   provider  the Anthropic Messages stand-in every Claude Code pane calls (ANTHROPIC_BASE_URL);
//             it logs each request whole enough to count a Send's turns and tell its own turn from
//             a card, and holds a request whose newest user text names a token given a delay
//             (POST /__ur/delay)
//   monitor   a /proc recorder of the run's legion, claude and bun processes, every 50 ms
//   send      one person's Send through Dispatch, retried only while Dispatch does not know the
//             session yet
//   watch-a   tails the head daemon's log and sends the stop-grace Send the moment the daemon
//             logs the stale-plugin relaunch of the claim
//   watch-b   finds the pane's session, holds the daemon stopped while that pane takes the Send it
//             is to take before the daemon refuses its registration, and, given --plugin-next,
//             replaces the plugin directory the moment the daemon logs the relaunch the refusal
//             raised
//   stage-b   whether a refused registration was staged: the pane's Claude Code wrote the Send's
//             row before the daemon refused that pane's registration (UNSTAGED where it did not),
//             with the refusal's reason
//   swap-on-refusal  replaces the plugin directory the moment the daemon logs its first refusal of
//             the claim's registration
//   append-row  appends a user row that no Legion line names to the session's transcript
//   read      the per-Send and per-case table: model requests, transcript rows, what Dispatch
//             shows, and each gate's verdict; it exits 1 where a gate fails
import { createHash, randomUUID } from "node:crypto";
import {
  appendFileSync,
  closeSync,
  existsSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  readSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { basename, join } from "node:path";
// By path: the root package does not depend on @legion/contracts, so bun resolves no value from it.
import { MOVED_ACCEPTED_SEND_REPLY } from "../../packages/contracts/src/agent-stream";
import {
  abortedCase,
  firstSight,
  readAbort,
  readSettled,
  unstagedByAbort,
} from "./lib/upgrade-row-case";
import {
  type AttemptRead,
  type CardRead,
  ONCE_SENDS,
  ONE_RUN_SENDS,
  onceVerdict,
  oneRunVerdict,
  type ProcSample,
  R2_RESTARTS,
  RECEIPT_SENDS,
  type ReceiptFacts,
  readQueued,
  readRestart,
  receiptVerdict,
  restartTiming,
  SEND_CASES,
  SEND_GATES,
  sendCaseVerdict,
  sendVerdict,
  UNTOLD_SENDS,
  untoldVerdict,
} from "./upgrade-row-r2";

const TOKEN = /UR[A-Z][A-Z0-9]*-[0-9a-f]{10}/g;
const MODEL = "claude-sonnet-4-5";
const ARGV_BOUND_MS = 5_000;
function sleep(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

// field reads one member of a parsed JSON value, undefined where the value has no such member.
function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null && name in value
    ? Reflect.get(value, name)
    : undefined;
}

function flag(args: string[], name: string, fallback?: string): string {
  const at = args.indexOf(name);
  if (at >= 0 && at + 1 < args.length) return args[at + 1] as string;
  if (fallback !== undefined) return fallback;
  throw new Error(`${name} is required`);
}

function appender(path: string) {
  return (event: object) => {
    const value = { at: Date.now(), ...event };
    appendFileSync(path, `${JSON.stringify(value)}\n`);
    return value;
  };
}

function textsOf(content: unknown): string[] {
  if (typeof content === "string") return [content];
  if (!Array.isArray(content)) return [];
  return content
    .filter((block) => field(block, "type") === "text")
    .map((block) => String(field(block, "text") ?? ""));
}

function tokensIn(text: string): string[] {
  return [...new Set(text.match(TOKEN) ?? [])];
}

// ---- provider ------------------------------------------------------------------------------
function readRequest(body: unknown) {
  const listed = field(body, "messages");
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  const users = messages.filter((message) => field(message, "role") === "user");
  const last = field(users.at(-1), "content");
  const lastUser = textsOf(last).join("\n");
  const toolResult =
    Array.isArray(last) && last.some((block) => field(block, "type") === "tool_result");
  const history: Record<string, number> = {};
  for (const message of users) {
    for (const token of tokensIn(textsOf(field(message, "content")).join("\n")))
      history[token] = (history[token] ?? 0) + 1;
  }
  const tools = field(body, "tools");
  return {
    main: Array.isArray(tools) && tools.length > 0,
    messages: messages.length,
    lastUser,
    lastUserTokens: tokensIn(lastUser),
    // Each text block of the newest user message that names a run's token, whole, so the table can
    // tell the person's own turn (the block is the Send's body) from a card or notice that carries it.
    lastUserBlocks: textsOf(last).filter((text) => tokensIn(text).length > 0),
    toolResult,
    history,
  };
}

function sse(events: [string, object][]): Response {
  const text = events
    .map(([type, value]) => `event: ${type}\ndata: ${JSON.stringify({ type, ...value })}\n\n`)
    .join("");
  return new Response(text, { headers: { "content-type": "text/event-stream" } });
}

async function provider(args: string[]) {
  const write = appender(flag(args, "--log"));
  const delays = new Map<string, number>();
  // The held requests of each token, released at once when the token's delay is set to 0.
  const held = new Map<string, Set<() => void>>();
  let seq = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/__ur/delay" && request.method === "POST") {
        const asked: unknown = await request.json();
        const token = String(field(asked, "token"));
        const ms = Number(field(asked, "ms"));
        if (ms > 0) delays.set(token, ms);
        else {
          delays.delete(token);
          for (const release of held.get(token) ?? []) release();
          held.delete(token);
        }
        write({ kind: "delay", token, ms });
        return Response.json({ ok: true });
      }
      if (request.method === "HEAD") return new Response(null, { status: 200 });
      if (request.method === "GET") {
        return Response.json({
          data: [
            { id: MODEL, type: "model", display_name: MODEL, created_at: "2025-09-29T00:00:00Z" },
          ],
          has_more: false,
          first_id: MODEL,
          last_id: MODEL,
        });
      }
      let body: unknown = {};
      try {
        body = await request.json();
      } catch {
        body = {};
      }
      const model = field(body, "model");
      const stream = field(body, "stream") === true;
      if (url.pathname.endsWith("/count_tokens")) return Response.json({ input_tokens: 10 });
      if (!url.pathname.endsWith("/messages")) {
        write({ kind: "unknown", method: request.method, path: url.pathname });
        return new Response("not found", { status: 404 });
      }
      const n = ++seq;
      const facts = readRequest(body);
      const delay = Math.max(0, ...facts.lastUserTokens.map((token) => delays.get(token) ?? 0));
      write({
        kind: "request",
        seq: n,
        path: url.pathname,
        model,
        stream,
        main: facts.main,
        messages: facts.messages,
        toolResult: facts.toolResult,
        lastUser: facts.lastUser.slice(0, 600),
        lastUserTokens: facts.lastUserTokens,
        lastUserBlocks: facts.lastUserBlocks,
        history: facts.history,
        delayMs: delay,
      });
      if (delay > 0) {
        const gone = Promise.withResolvers<boolean>();
        request.signal.addEventListener("abort", () => gone.resolve(true));
        const released = Promise.withResolvers<boolean>();
        const release = () => released.resolve(false);
        for (const token of facts.lastUserTokens) {
          if (!held.has(token)) held.set(token, new Set());
          held.get(token)?.add(release);
        }
        const aborted = await Promise.race([
          sleep(delay).then(() => false),
          gone.promise,
          released.promise,
        ]);
        for (const token of facts.lastUserTokens) held.get(token)?.delete(release);
        if (aborted || request.signal.aborted) {
          write({ kind: "aborted", seq: n });
          return new Response("client gone", { status: 499 });
        }
      }
      const id = `msg_ur_${n}`;
      const text = `OK ${facts.lastUserTokens.join(" ") || "no-token"}`;
      const usage = { input_tokens: 10, output_tokens: 5 };
      write({ kind: "answered", seq: n });
      if (!stream) {
        return Response.json({
          id,
          type: "message",
          role: "assistant",
          model,
          content: [{ type: "text", text }],
          stop_reason: "end_turn",
          stop_sequence: null,
          usage,
        });
      }
      return sse([
        [
          "message_start",
          {
            message: {
              id,
              type: "message",
              role: "assistant",
              model,
              content: [],
              stop_reason: null,
              stop_sequence: null,
              usage: { input_tokens: 10, output_tokens: 0 },
            },
          },
        ],
        ["content_block_start", { index: 0, content_block: { type: "text", text: "" } }],
        ["content_block_delta", { index: 0, delta: { type: "text_delta", text } }],
        ["content_block_stop", { index: 0 }],
        [
          "message_delta",
          { delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 5 } },
        ],
        ["message_stop", {}],
      ]);
    },
  });
  writeFileSync(flag(args, "--port-file"), String(server.port));
}

// ---- /proc ---------------------------------------------------------------------------------
type Proc = { pid: number; start: string; ppid: number };
function stat(pid: number): Proc | undefined {
  try {
    const text = readFileSync(`/proc/${pid}/stat`, "utf8");
    const rest = text.slice(text.lastIndexOf(") ") + 2).split(" ");
    return { pid, ppid: Number(rest[1]), start: rest[19] as string };
  } catch {
    return undefined;
  }
}
function environ(pid: number): Map<string, string> | undefined {
  try {
    const entries = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0").filter(Boolean);
    return new Map(
      entries.map((entry) => [
        entry.slice(0, entry.indexOf("=")),
        entry.slice(entry.indexOf("=") + 1),
      ])
    );
  } catch {
    return undefined;
  }
}
function argv(pid: number): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8")
      .split("\0")
      .filter((word, at, all) => word !== "" || at < all.length - 1);
  } catch {
    return [];
  }
}
function exeOf(pid: number): string {
  try {
    return readlinkSync(`/proc/${pid}/exe`);
  } catch {
    return "";
  }
}
function pids(): number[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .map(Number);
}
function after(words: string[], name: string): string | undefined {
  const at = words.indexOf(name);
  return at >= 0 ? words[at + 1] : undefined;
}
const hashes = new Map<string, string>();
function exeHash(pid: number): string {
  try {
    const info = statSync(`/proc/${pid}/exe`);
    const key = `${info.dev}:${info.ino}`;
    const known = hashes.get(key);
    if (known) return known;
    const digest = createHash("sha256")
      .update(readFileSync(`/proc/${pid}/exe`))
      .digest("hex");
    hashes.set(key, digest);
    return digest;
  } catch (error) {
    return `unread: ${String(error)}`;
  }
}

// summary is what the record keeps of one process of the run: the program, the subcommand or the
// session it runs, and the plugin directory a Claude Code pane's MCP server came from.
function summary(
  pid: number,
  exe: string,
  words: string[],
  env: ReadonlyMap<string, string>,
  legions: Set<string>,
  claude: string
) {
  const common = {
    issue: env.get("LEGION_ISSUE"),
    generation: env.get("LEGION_GENERATION"),
    role: env.get("LEGION_ROLE"),
  };
  if (legions.has(exe.replace(/ \(deleted\)$/, ""))) {
    return {
      program: "legion",
      subcommand: words.slice(1, 3).join(" "),
      sha256: exeHash(pid),
      ...common,
    };
  }
  if (exe.replace(/ \(deleted\)$/, "") === claude) {
    return {
      program: "claude",
      session: after(words, "--session-id") ?? after(words, "--resume"),
      resume: words.includes("--resume"),
      pluginDirs: words.flatMap((word, at) => (word === "--plugin-dir" ? [words[at + 1]] : [])),
      ...common,
      anthropicBaseUrl: env.get("ANTHROPIC_BASE_URL"),
      dispatchUrl: env.has("DISPATCH_URL"),
      dispatchTokenFile: env.has("DISPATCH_TOKEN_FILE"),
    };
  }
  const channel = words.find((word) => word.endsWith("dist/envoy-channel.js"));
  if (channel) {
    let manifest: unknown;
    try {
      const root = channel.slice(0, -"/dist/envoy-channel.js".length);
      const pkg = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
      manifest = { version: pkg.version, daemonApiVersion: pkg.legion?.daemonApiVersion };
    } catch (error) {
      manifest = { unread: String(error) };
    }
    return { program: "plugin", channel, manifestAtStart: manifest, ...common };
  }
  return undefined;
}

async function monitor(args: string[]) {
  const write = appender(flag(args, "--out"));
  const mark = flag(args, "--mark");
  const legions = new Set(flag(args, "--legion").split(","));
  const claude = flag(args, "--claude");
  const wrapper = flag(args, "--plugin-wrapper");
  const live = new Map<string, Proc & { lastSeen: number }>();
  const ignored = new Set<string>();
  // A process is read again at the next pass, unrecorded, while it does not yet read as what it
  // runs (firstSight): mid-exec its environment and its argv read empty, so the run's mark cannot
  // be read yet, and between its fork and its exec it shows its parent's binary and argv (a bridge
  // the worker-shim starts reads as the shim); Claude Code also until its argv names its session.
  // Held ARGV_BOUND_MS without a break, it is judged as it reads: one whose environment still reads
  // empty or cannot be read, such as a zombie or a kernel thread, holds no mark and is passed over,
  // and Claude Code is recorded with the reason. Two clocks count those 5 s. A hold's (`held`)
  // starts at the hold, and anew at a later hold once the process has read as what it runs or a
  // hold has run its bound, since the plugin's wrapper runs unrecorded for up to 10 s before it
  // execs bun, and a pass that meets that exec holds it.
  // Claude Code's wait for a session in its argv (`unnamed`) starts at the first pass that reads it
  // marked with no session, and no hold restarts it. The environment is read first, so a pass can
  // find it empty and the argv, read after it, whole.
  const held = new Map<string, number>();
  const unnamed = new Map<string, number>();
  const within = (since: Map<string, number>, key: string) => {
    const from = since.get(key) ?? Date.now();
    since.set(key, from);
    return Date.now() - from < ARGV_BOUND_MS;
  };
  for (;;) {
    const seen = new Set<string>();
    for (const pid of pids()) {
      const proc = stat(pid);
      if (!proc) continue;
      const key = `${pid}:${proc.start}`;
      if (ignored.has(key)) continue;
      seen.add(key);
      const known = live.get(key);
      if (known) {
        known.lastSeen = Date.now();
        continue;
      }
      const env = environ(pid);
      const words = argv(pid);
      const exe = exeOf(pid);
      const parent = { exe: exeOf(proc.ppid), argv: argv(proc.ppid) };
      const own = { env, exe, argv: words };
      const sight = firstSight(own, parent, mark, () => !within(held, key));
      if (sight.verdict === "hold") continue;
      held.delete(key);
      if (sight.verdict === "ignore") {
        ignored.add(key);
        continue;
      }
      // The plugin's stderr wrapper carries the MCP server's argv until it execs bun, and so does
      // the tee it forks until that tee's own exec: such a process is read again at the next pass
      // and recorded as what it runs then, so the plugin's record names bun and its tee none.
      if (words.some((word) => basename(word) === wrapper)) continue;
      const facts = summary(pid, exe, words, sight.env, legions, claude);
      if (!facts) {
        ignored.add(key);
        continue;
      }
      if (facts.program === "claude" && "session" in facts && facts.session === undefined) {
        if (within(unnamed, key)) continue;
        Object.assign(facts, {
          argvUnread: `no --session-id or --resume in its argv within ${ARGV_BOUND_MS} ms`,
        });
      }
      unnamed.delete(key);
      live.set(key, { ...proc, lastSeen: Date.now() });
      write({ kind: "start", pid, start: proc.start, ppid: proc.ppid, exe, ...facts });
    }
    for (const [key, proc] of live) {
      if (seen.has(key)) continue;
      live.delete(key);
      write({ kind: "exit", pid: proc.pid, start: proc.start, lastSeen: proc.lastSeen });
    }
    for (const since of [held, unnamed])
      for (const key of since.keys()) if (!seen.has(key)) since.delete(key);
    await sleep(50);
  }
}

// ---- Dispatch ------------------------------------------------------------------------------
type SendSpec = { label: string; case: string; token: string; text: string; session: string };
type Sent = SendSpec & Record<string, unknown>;

// A Send is retried only on an answer that says Dispatch could not take it yet (no such session,
// no listener) or no answer at all because nothing listened. A request that timed out may have
// been stored, so it is never sent again: a second stored message would be a second Send.
async function postSend(
  dispatch: string,
  user: string,
  spec: SendSpec,
  deadlineMs: number
): Promise<Sent> {
  const firstTryAt = Date.now();
  let attempts = 0;
  let last: unknown;
  for (;;) {
    attempts++;
    try {
      const response = await fetch(
        `${dispatch}/api/v1/agents/${encodeURIComponent(spec.session)}/messages`,
        {
          method: "POST",
          headers: { "content-type": "application/json", "X-Dispatch-User": user },
          body: JSON.stringify({ body: spec.text, delivery: "steer" }),
          signal: AbortSignal.timeout(20_000),
        }
      );
      const raw = await response.text();
      let body: unknown = raw;
      try {
        body = JSON.parse(raw);
      } catch {}
      last = { status: response.status, body };
      if (response.status === 201 || response.status === 200) {
        const id = field(body, "id") ?? field(field(body, "message"), "id");
        return {
          ...spec,
          firstTryAt,
          acceptedAt: Date.now(),
          attempts,
          status: response.status,
          id,
        };
      }
      if (![404, 409, 425, 502, 503].includes(response.status))
        return { ...spec, firstTryAt, refusedAt: Date.now(), attempts, last };
    } catch (error) {
      const why = String(error);
      last = { error: why };
      if (/timed out|timeout|abort/i.test(why))
        return { ...spec, firstTryAt, unknownAt: Date.now(), attempts, last };
    }
    if (Date.now() - firstTryAt > deadlineMs)
      return { ...spec, firstTryAt, failedAt: Date.now(), attempts, last };
    await sleep(50);
  }
}

async function send(args: string[]) {
  const spec = JSON.parse(flag(args, "--spec")) as SendSpec;
  const sent = await postSend(
    flag(args, "--dispatch"),
    flag(args, "--user"),
    spec,
    Number(flag(args, "--deadline-ms", "60000"))
  );
  writeFileSync(flag(args, "--out"), `${JSON.stringify(sent, null, 2)}\n`);
  console.log(
    JSON.stringify({ label: sent.label, id: sent.id, status: sent.status, attempts: sent.attempts })
  );
  process.exit(sent.id ? 0 : 1);
}

// ---- the daemon's log ----------------------------------------------------------------------
function tail(path: string, from: number) {
  let offset = from;
  let partial = "";
  return () => {
    if (!existsSync(path)) return [] as Record<string, unknown>[];
    const size = statSync(path).size;
    if (size <= offset) return [];
    const fd = openSync(path, "r");
    const buffer = Buffer.alloc(size - offset);
    readSync(fd, buffer, 0, buffer.length, offset);
    closeSync(fd);
    offset = size;
    const text = partial + buffer.toString("utf8");
    const lines = text.split("\n");
    partial = lines.pop() ?? "";
    return lines.flatMap((line) => {
      try {
        return [JSON.parse(line) as Record<string, unknown>];
      } catch {
        return [];
      }
    });
  };
}
const RELAUNCH = "relaunching it onto the current plugin";
const pluginLine = (line: Record<string, unknown>) =>
  typeof line.msg === "string" &&
  /plugin contract|stale|registration|relaunch|shutdown|stop/i.test(line.msg);

async function watchA(args: string[]) {
  const write = appender(flag(args, "--out"));
  const claim = flag(args, "--claim");
  const read = tail(flag(args, "--log"), Number(flag(args, "--from", "0")));
  const spec = JSON.parse(flag(args, "--spec")) as SendSpec;
  const deadline = Date.now() + Number(flag(args, "--deadline-ms", "900000"));
  while (Date.now() < deadline) {
    for (const line of read()) {
      if (line.claim !== claim) continue;
      if (pluginLine(line)) write({ kind: "daemon-line", line });
      if (typeof line.msg === "string" && line.msg.includes(RELAUNCH)) {
        write({ kind: "relaunch-seen", line });
        const sent = await postSend(flag(args, "--dispatch"), flag(args, "--user"), spec, 30_000);
        write({ kind: "sent", sent });
        writeFileSync(flag(args, "--sent"), `${JSON.stringify(sent, null, 2)}\n`);
        process.exit(sent.id ? 0 : 1);
      }
    }
    await sleep(10);
  }
  write({ kind: "deadline", what: "the daemon logged no stale-plugin relaunch of the claim" });
  process.exit(2);
}

function claudeSessionOf(
  issue: string,
  mark: string,
  claude: string,
  notBefore: Set<string>
): string | undefined {
  for (const pid of pids()) {
    if (exeOf(pid) !== claude) continue;
    const proc = stat(pid);
    if (!proc || notBefore.has(`${pid}:${proc.start}`)) continue;
    const env = environ(pid);
    if (!env || env.get("LEGION_E2E_RUN") !== mark || env.get("LEGION_ISSUE") !== issue) continue;
    const session = after(argv(pid), "--session-id") ?? after(argv(pid), "--resume");
    if (session) return session;
  }
  return undefined;
}

// transcriptOf is the Claude Code transcript of session under the configuration directory config,
// `<config>/projects/<cwd>/<session>.jsonl`, once Claude Code has written it.
function transcriptOf(config: string, session: string): string | undefined {
  const projects = join(config, "projects");
  if (!existsSync(projects)) return undefined;
  for (const dir of readdirSync(projects)) {
    const file = join(projects, dir, `${session}.jsonl`);
    if (existsSync(file)) return file;
  }
  return undefined;
}

async function watchB(args: string[]) {
  const write = appender(flag(args, "--out"));
  const claim = flag(args, "--claim");
  const read = tail(flag(args, "--log"), Number(flag(args, "--from", "0")));
  const spec = JSON.parse(flag(args, "--spec")) as SendSpec;
  const mark = flag(args, "--mark");
  const claude = flag(args, "--claude");
  const issue = flag(args, "--issue");
  const live = flag(args, "--plugin-live");
  // Without --plugin-next the directory keeps its plugin, and the watch ends at the first relaunch
  // the refusal raises.
  const next = flag(args, "--plugin-next", "");
  const kept = flag(args, "--plugin-kept", "");
  const envoy = flag(args, "--envoy");
  const envoyHeader = readFileSync(flag(args, "--envoy-auth-header"), "utf8").trim();
  const deadline = Date.now() + Number(flag(args, "--deadline-ms", "900000"));
  const daemonPid = Number(flag(args, "--daemon-pid"));
  const daemonStart = flag(args, "--daemon-start");
  const config = flag(args, "--claude-config");
  const providerLog = flag(args, "--provider-log");
  const holdMs = Number(flag(args, "--hold-ms", "30000"));
  let session: string | undefined;
  let sent: Sent | undefined;
  let relaunched = false;
  // A pane's boot registers once the bridge's seeding `/rename` has written the transcript, and the
  // bridge hands Claude Code the deliveries it queued only once that seed has ended, so unheld the
  // refusal can land after Claude Code dequeues the Send and before it writes the Send's row. The
  // daemon is held stopped from the session's first sight at the listener until the pane has
  // written the Send's row and sent its model request; the registration waits unanswered meanwhile
  // and is refused the moment the daemon runs again.
  let held = false;
  const signalDaemon = (signal: NodeJS.Signals) => {
    if (stat(daemonPid)?.start !== daemonStart) return false;
    process.kill(daemonPid, signal);
    return true;
  };
  const release = () => {
    if (!held) return;
    held = false;
    signalDaemon("SIGCONT");
    write({ kind: "daemon-released", pid: daemonPid });
  };
  process.on("exit", release);
  const sending = (async () => {
    while (!session && Date.now() < deadline) {
      session = claudeSessionOf(issue, mark, claude, new Set());
      if (!session) await sleep(20);
    }
    if (!session) return;
    write({ kind: "session-found", session });
    while (Date.now() < deadline) {
      try {
        const response = await fetch(
          `${envoy}/v1/registry/${encodeURIComponent(session)}?include=unresponsive`,
          {
            headers: { Authorization: envoyHeader.replace(/^Authorization:\s*/i, "") },
            signal: AbortSignal.timeout(2_000),
          }
        );
        if (response.status === 200) {
          const body: unknown = await response.json();
          if (field(body, "state") === "live") break;
        }
      } catch {}
      await sleep(25);
    }
    write({ kind: "session-live", session });
    held = signalDaemon("SIGSTOP");
    write({
      kind: held ? "daemon-held" : "daemon-not-held: not the process started",
      pid: daemonPid,
      start: daemonStart,
    });
    try {
      const requests = tail(providerLog, statSync(providerLog).size);
      sent = await postSend(
        flag(args, "--dispatch"),
        flag(args, "--user"),
        { ...spec, session },
        30_000
      );
      write({ kind: "sent", sent });
      writeFileSync(flag(args, "--sent"), `${JSON.stringify(sent, null, 2)}\n`);
      let rows: (() => Record<string, unknown>[]) | undefined;
      let row: Record<string, unknown> | undefined;
      let request: Record<string, unknown> | undefined;
      const bound = Date.now() + holdMs;
      while (held && sent.id && !(row && request) && Date.now() < bound) {
        if (!rows) {
          const file = transcriptOf(config, session);
          if (file) rows = tail(file, 0);
        }
        row ??= rows?.().find(
          (line) =>
            line.type === "user" &&
            !line.isMeta &&
            textsOf(field(line.message, "content")).join("\n").includes(spec.token)
        );
        request ??= requests().find(
          (line) =>
            line.kind === "request" &&
            line.main &&
            Array.isArray(line.lastUserTokens) &&
            line.lastUserTokens.includes(spec.token)
        );
        await sleep(10);
      }
      write({
        kind: row && request ? "taken-while-held" : "hold-ended-untaken",
        row: row && { uuid: row.uuid, timestamp: row.timestamp },
        request: request && { seq: request.seq, at: request.at },
      });
    } finally {
      release();
    }
  })();
  while (Date.now() < deadline && !relaunched) {
    for (const line of read()) {
      if (line.claim !== claim) continue;
      if (pluginLine(line)) write({ kind: "daemon-line", line });
      if (!relaunched && typeof line.msg === "string" && line.msg.includes(RELAUNCH)) {
        relaunched = true;
        if (next) {
          renameSync(live, kept);
          renameSync(next, live);
          write({ kind: "plugin-swapped", from: kept, to: live, trigger: line });
        } else {
          write({ kind: "relaunch-seen", plugin: live, trigger: line });
        }
      }
    }
    await sleep(5);
  }
  await sending;
  if (!relaunched)
    write({ kind: "deadline", what: "the daemon logged no relaunch of the refused registration" });
  process.exit(relaunched && sent?.id ? 0 : 1);
}

// Send labels name what a Send stages beyond the ordinary gates: a Send the first-start rule or the
// plugin's words check must answer cannot-tell (FM, the false match; X and Y, Sends of one text
// against fewer rows; Z, Sends whose words a folded row holds; PC, a Send the earlier release moved
// whose words a row holds). Every other Send is judged by the ordinary gates, PT among them: the
// earlier release's acceptance carries no write receipt, so its run as the person's own turn is
// the whole of what it must show.
function expectationOf(label: string): "cannot-tell" | "turn" {
  if (/^(FM|X|Y|Z)\d/.test(label) || label === "PC") return "cannot-tell";
  return "turn";
}

// append-row appends to the session's Claude Code transcript a user row of --text that no Legion
// line names, as text typed into the pane writes one: Claude Code runs under `-p` in stream-json,
// so nothing can type into its pane, and the bridge reads the file alone. The row copies the fields
// of the transcript's last user row, is parented on its last row, and is stamped now.
async function appendRow(args: string[]) {
  const file = transcriptOf(flag(args, "--claude-config"), flag(args, "--session"));
  if (!file) {
    console.error(
      `no transcript of session ${flag(args, "--session")} under ${flag(args, "--claude-config")}`
    );
    process.exit(1);
  }
  const raw = readFileSync(file, "utf8");
  const rows = raw
    .split("\n")
    .filter(Boolean)
    .flatMap((line) => {
      try {
        return [JSON.parse(line) as Record<string, unknown>];
      } catch {
        return [];
      }
    })
    .reverse();
  const template = rows.find(
    (row) => row.type === "user" && row.isMeta !== true && typeof row.uuid === "string"
  );
  const parent = rows.find((row) => typeof row.uuid === "string");
  if (!template || !parent) {
    console.error(`the transcript ${file} holds no user row to copy`);
    process.exit(1);
  }
  const kept = ["isSidechain", "userType", "cwd", "sessionId", "version", "gitBranch"].filter(
    (name) => name in template
  );
  const row = {
    ...Object.fromEntries(kept.map((name) => [name, template[name]])),
    parentUuid: parent.uuid,
    type: "user",
    message: { role: "user", content: flag(args, "--text") },
    uuid: randomUUID(),
    timestamp: new Date().toISOString(),
  };
  appendFileSync(file, `${raw === "" || raw.endsWith("\n") ? "" : "\n"}${JSON.stringify(row)}\n`);
  console.log(JSON.stringify({ file, uuid: row.uuid, timestamp: row.timestamp }));
}

// swap-on-refusal replaces the plugin directory the moment the daemon logs its first refusal of the
// claim's registration, so the launch that refusal raises loads the plugin put in its place.
async function swapOnRefusal(args: string[]) {
  const write = appender(flag(args, "--out"));
  const claim = flag(args, "--claim");
  const read = tail(flag(args, "--log"), Number(flag(args, "--from", "0")));
  const live = flag(args, "--plugin-live");
  const deadline = Date.now() + Number(flag(args, "--deadline-ms", "900000"));
  while (Date.now() < deadline) {
    for (const line of read()) {
      if (line.claim !== claim) continue;
      if (pluginLine(line)) write({ kind: "daemon-line", line });
      if (line.msg === "api: refused a claim request" && line.request === "register") {
        renameSync(live, flag(args, "--plugin-kept"));
        renameSync(flag(args, "--plugin-next"), live);
        write({ kind: "plugin-swapped", to: live, trigger: line });
        process.exit(0);
      }
    }
    await sleep(5);
  }
  write({ kind: "deadline", what: "the daemon logged no refusal of the claim's registration" });
  process.exit(2);
}

// stage-b writes whether a case staged a Send taken before a refused registration. The Send's row in
// the transcript is the refused pane's take when it is earlier than the daemon's refusal of that
// pane's registration and the relaunch the refusal raises: until then the refused pane's Claude Code
// is the session's only one. The daemon logs the refusal before the relaunch, and an older daemon
// after, so the earlier of the two bounds the take. Every refusal of the claim's registration is
// recorded with its reason, the message the daemon answered. Where the take is not earlier, the case
// is UNSTAGED and this exits 1.
async function stageB(args: string[]) {
  const name = flag(args, "--case");
  const token = flag(args, "--send-token");
  const claim = flag(args, "--claim");
  const session = flag(args, "--session");
  const read = (path: string) =>
    !existsSync(path)
      ? []
      : readFileSync(path, "utf8")
          .split("\n")
          .flatMap((line) => {
            try {
              return [JSON.parse(line) as Record<string, unknown>];
            } catch {
              return [];
            }
          });
  // The daemon's times carry nanoseconds, which Date.parse does not read.
  const ms = (time: unknown) =>
    typeof time === "string" ? Date.parse(time.replace(/(\.\d{3})\d*Z$/, "$1Z")) : Number.NaN;
  const daemon = read(flag(args, "--daemon-log")).filter((line) => line.claim === claim);
  const refusals = daemon.filter(
    (line) => line.msg === "api: refused a claim request" && line.request === "register"
  );
  const refusal = refusals[0];
  const relaunch = daemon.find(
    (line) =>
      typeof line.msg === "string" && line.msg.includes(RELAUNCH) && line.trigger === "registration"
  );
  const rows = read(flag(args, "--transcript")).filter(
    (line) =>
      line.type === "user" &&
      !line.isMeta &&
      textsOf(field(line.message, "content")).join("\n").includes(token)
  );
  const events = read(flag(args, "--provider-log"));
  const ends = new Map(
    events
      .filter((line) => line.kind === "answered" || line.kind === "aborted")
      .map((line) => [line.seq, line.kind])
  );
  const refusedAt = refusal
    ? Math.min(ms(refusal.time), relaunch ? ms(relaunch.time) : Number.POSITIVE_INFINITY)
    : undefined;
  const requests = events
    .filter(
      (line) =>
        line.kind === "request" &&
        line.main &&
        Array.isArray(line.lastUserTokens) &&
        line.lastUserTokens.includes(token)
    )
    .map((line) => ({
      seq: line.seq,
      at: line.at,
      end: ends.get(line.seq) ?? "none",
      beforeRefusal: refusedAt === undefined ? undefined : Number(line.at) < refusedAt,
    }));
  const records = read(flag(args, "--processes"));
  const exits = new Map(
    records
      .filter((line) => line.kind === "exit")
      .map((line) => [`${line.pid}:${line.start}`, line.lastSeen])
  );
  const claudes = records
    .filter(
      (line) => line.kind === "start" && line.program === "claude" && line.session === session
    )
    .map((line) => ({
      pid: line.pid,
      start: line.start,
      resume: line.resume,
      firstSeenAt: line.at,
      lastSeenAt: exits.get(`${line.pid}:${line.start}`),
    }));
  const first = rows[0];
  const lead = first && refusedAt !== undefined ? refusedAt - ms(first.timestamp) : undefined;
  const staged = lead !== undefined && lead > 0;
  const verdict = staged
    ? "staged"
    : `UNSTAGED: ${!refusal ? "the daemon logged no refusal of the registration" : !first ? "the transcript holds no row of the Send" : `the Send's first row (${String(first.timestamp)}) is not earlier than the refusal (${String(refusal.time)}) and its relaunch (${String(relaunch?.time)})`}`;
  // The refused pane's Claude Code is started with --session-id, a relaunched one with --resume.
  const oldPane = claudes.find((started) => started.resume === false);
  const result = {
    case: name,
    token,
    verdict,
    rowBeforeRefusalMs: lead,
    refusalAt: refusal?.time,
    refusalReason: refusal?.reason ?? null,
    refusals: refusals.map((line) => ({ time: line.time, reason: line.reason })),
    relaunchAt: relaunch?.time,
    oldPaneClaude: oldPane,
    sendRows: rows.map((line) => ({ uuid: line.uuid, timestamp: line.timestamp })),
    sendRequests: requests,
    claudeProcesses: claudes,
    hold: read(flag(args, "--watch")).filter((line) => line.kind !== "daemon-line"),
  };
  writeFileSync(flag(args, "--out"), `${JSON.stringify(result, null, 2)}\n`);
  const pane = !oldPane
    ? "the monitor recorded no Claude Code of the session started with --session-id"
    : `the refused pane's Claude Code ${String(oldPane.pid)} was last seen ${oldPane.lastSeenAt === undefined ? "at the end of the record" : `at ${new Date(Number(oldPane.lastSeenAt)).toISOString()}`}`;
  const said = staged
    ? `: the Send's row ${String(first?.uuid)} at ${String(first?.timestamp)}, ${lead} ms before the refusal (${String(refusal?.time)}) or its relaunch (${String(relaunch?.time)}), whichever came first; ${refusals.length} refusal(s), the first answering ${JSON.stringify(refusal?.reason ?? null)}; ${pane}`
    : "";
  console.log(`case-${name} staging: ${verdict}${said}`);
  process.exit(staged ? 0 : 1);
}

// ---- the table -----------------------------------------------------------------------------
type ProviderEvent = {
  kind: string;
  seq?: number;
  at: number;
  main?: boolean;
  lastUserTokens?: string[];
  lastUserBlocks?: string[];
  history?: Record<string, number>;
};
type TranscriptRow = {
  type?: string;
  uuid?: string;
  timestamp?: string;
  isMeta?: boolean;
  message?: { content?: unknown };
};
const DELIVERY_FIELDS = [
  "attempt",
  "session_id",
  "state",
  "accepted_as",
  "write_receipt",
  "written_at",
  "held_reason",
  "write_receipt_expired_at",
  "error",
  "reply_id",
  "reply_reason",
  "withdrawn_at",
  "duplicate",
  "created_at",
  "handoff",
  "handed_over_at",
  "taken",
] as const;
type Delivery = Partial<Record<(typeof DELIVERY_FIELDS)[number], unknown>>;
type Row = {
  case: string;
  label: string;
  token: string;
  text: string;
  session: string;
  dispatchId: unknown;
  postedAt: unknown;
  reachedModel: number;
  answered: number;
  aborted: number;
  modelRequests: { seq?: number; at: number; end: string; carriedAs: string }[];
  sideRequests: number;
  maxTimesInOneContext: number;
  transcriptRows: {
    uuid?: string;
    timestamp?: string;
    isMeta?: boolean;
    carriedAs: string;
    text: string;
  }[];
  deliveries: Delivery[];
  latestOutcome?: string;
  replies: { id: unknown; body: string }[];
  verdict: string;
  gate: boolean;
  decidedBy: string;
  // Case P's PT and PC: whether the earlier release moved the Send across the pod replacement.
  staging?: string;
  // S2 in B1 and B2: how long after its first row the kill came, against ROW_SYNC_WAIT_MS.
  timing?: string;
  // A Send no restart decides (SEND_GATES): what its gate read.
  facts?: Record<string, unknown>;
};
type CaseVerdict = { case: string; verdict: string; gate: boolean; detail: unknown };
// The case whose rows record what the pane did, judged by no Send gate: the current plugin behind a
// daemon of another contract, whose registration that daemon refuses.
const RECORDED_CASE = "O";
// carriedAs is how a text block carries a Send: its own turn where the block is the Send's body,
// and a card where it holds the Send's token in anything else, the envelope claude-envoy renders
// for a frame it does not take as the person's own turn, a notice among them.
const carriedAs = (text: string, body: string) => (text.trim() === body.trim() ? "own" : "card");
// rowFamily is a UUID outside its low 31 bits, which every row id of one message shares with the
// message's own UUID (`inboxAttemptUUID` in packages/claude-envoy/src/inbox-uuid.ts).
const rowFamily = (id: unknown) =>
  typeof id === "string" &&
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id)
    ? `${id.slice(0, 28).toLowerCase()}${String(Number.parseInt(id.slice(-8), 16) >>> 31)}`
    : undefined;

// recordedRow says how a claude-envoy turn file (`turns/<session>.json`) ties a row it recorded
// delivered to the Send `id`, as the plugin's `deliveredRowLink` reads it
// (packages/claude-envoy/src/user-turn-state.ts): "identity" for a row id of the Send's family, the
// row id the bridge handed a line of the Send over again under (`row_uuids`), or a row its writer
// marked `exact`; "words" for any other row of the Send, which an earlier release linked by its
// words; undefined where the file holds no row of the Send.
function recordedRow(file: unknown, id: unknown): "identity" | "words" | undefined {
  const listed = field(file, "rows");
  const rows = (Array.isArray(listed) ? listed : []).filter(
    (row) => field(row, "message_id") === id
  );
  if (rows.length === 0) return undefined;
  const pairs = field(file, "row_uuids");
  const rehanded = new Set(
    (Array.isArray(pairs) ? pairs : [])
      .filter((pair) => Array.isArray(pair) && String(pair[0]).startsWith(`${String(id)}#`))
      .map((pair) => (pair as unknown[])[1])
  );
  const family = rowFamily(id);
  return rows.some(
    (row) =>
      field(row, "exact") === true ||
      (family !== undefined && rowFamily(field(row, "row")) === family) ||
      rehanded.has(field(row, "row"))
  )
    ? "identity"
    : "words";
}

// The case whose relaunch stands for a pod replacement, and its Sends the earlier release accepted
// and answered with its moved-Send reply as it closed (run_case_P in upgrade-row.sh).
const POD_CASE = "P";
const MOVED_SENDS = ["PT", "PC"];

function jsonLines(path: string): unknown[] {
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter(Boolean)
    .flatMap((line) => {
      try {
        return [JSON.parse(line) as unknown];
      } catch {
        return [];
      }
    });
}

// One request of Dispatch's log (`dispatch: request`): who asked what, when, and Dispatch's status.
type DispatchCall = {
  time: string;
  at: number;
  method: string;
  path: string;
  agent: string;
  status: number;
};
function dispatchCalls(path: string): DispatchCall[] {
  if (!existsSync(path)) return [];
  const value = (line: string, key: string) => {
    const found = new RegExp(`(?:^| )${key}=("[^"]*"|\\S*)`).exec(line)?.[1] ?? "";
    return found.startsWith('"') ? found.slice(1, -1) : found;
  };
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line.includes('msg="dispatch: request"'))
    .map((line) => {
      const time = value(line, "time");
      return {
        time,
        at: Date.parse(time),
        method: value(line, "method"),
        path: value(line, "path"),
        agent: value(line, "user_agent"),
        status: Number(value(line, "status")),
      };
    });
}

// newPodStart says whether case P's relaunch stood for a pod replacement (pod_wrapper in
// upgrade-row.sh): the first claude-envoy server of a generation after the old pane's started on
// the new pod's plugin data once the old pane's servers were gone, and found no turn file of the
// session there.
function newPodStart(dir: string, session: string, oldGeneration: number): string {
  const start = jsonLines(join(dir, "plugin-starts.jsonl")).find(
    (each) => Number(field(each, "generation")) > oldGeneration
  );
  if (!start) return `UNSTAGED: no claude-envoy server started after generation ${oldGeneration}`;
  const server = `the claude-envoy server ${String(field(start, "pid"))} of generation ${String(field(start, "generation"))}`;
  const turns = field(start, "turns");
  if (field(start, "newPod") !== true)
    return `UNSTAGED: ${server} did not run on the new pod's plugin data`;
  if (field(start, "oldPodGone") !== true)
    return `UNSTAGED: ${server} started while a server of the old pane still ran`;
  if (!Array.isArray(turns)) return `UNSTAGED: ${server} recorded no listing of its turns/`;
  if (turns.includes(`${session}.json`))
    return `UNSTAGED: ${server} found the turn file turns/${session}.json at its start`;
  return `staged: ${server} started on ${String(field(start, "pluginData"))}, whose turns/ held ${JSON.stringify(turns)}`;
}

// movedStaging says whether the earlier release (legacy, its user agent) moved a Send of case P at
// the relaunch: Dispatch's log holds its accept and its reply of the Send, the Send's thread holds
// this session's moved-Send reply, and no later release asked Dispatch about the Send before that
// reply. calls are the claude-envoy requests that name the Send.
function movedStaging(
  calls: DispatchCall[],
  legacy: string,
  replies: unknown,
  session: string
): string {
  const own = calls.filter((call) => call.agent === legacy);
  const accept = own.find(
    (call) =>
      call.method === "POST" && /\/deliveries\/\d+\/accept$/.test(call.path) && call.status === 200
  );
  const reply = own.find(
    (call) => call.method === "POST" && call.path.endsWith("/reply") && call.status === 201
  );
  const moved = (Array.isArray(replies) ? replies : []).some(
    (each) =>
      field(field(each, "author"), "kind") === "session" &&
      field(field(each, "author"), "id") === session &&
      field(each, "body") === MOVED_ACCEPTED_SEND_REPLY
  );
  const later = calls.find((call) => call.agent !== legacy);
  if (!accept) return `UNSTAGED: ${legacy} did not accept it`;
  if (!reply || !moved) return `UNSTAGED: ${legacy} posted no moved-Send reply of it`;
  if (later && later.at < reply.at)
    return `UNSTAGED: ${later.agent} asked Dispatch about it (${later.method} ${later.path} at ${later.time}) before ${legacy}'s moved-Send reply at ${reply.time}`;
  return `staged: ${legacy} accepted it at ${accept.time} and posted its moved-Send reply at ${reply.time}; the first later call: ${later ? `${later.agent} ${later.method} ${later.path} at ${later.time}` : "none"}`;
}

/** What the driver recorded of a case of a Send no restart decides (`facts.json`, upgrade-row.sh's
 *  `fact`): the times it stopped, ended or released something, and what it saw then. */
function drivenFacts(dir: string): Record<string, unknown> {
  const path = join(dir, "facts.json");
  const read: unknown = existsSync(path) ? JSON.parse(readFileSync(path, "utf8")) : undefined;
  return typeof read === "object" && read !== null ? Object.fromEntries(Object.entries(read)) : {};
}

async function readTable(args: string[]) {
  const evidence = flag(args, "--evidence");
  const dispatch = flag(args, "--dispatch");
  const user = flag(args, "--user");
  let outcome: ((delivery: unknown) => string) | undefined;
  // The card's rule over a stored attempt: its outcome and the lines it reads as, the session gone
  // as Dispatch's list of sessions says, which is how the card itself learns it.
  let cardRule: ((delivery: Record<string, unknown>, sessionGone: boolean) => CardRead) | undefined;
  let outcomeError: string | undefined;
  // The dashboard's own rule names each attempt's outcome. It is imported at run time so a module
  // of the web app that cannot load outside its build leaves the table with the raw fields.
  try {
    const rules = await import(
      "../../packages/dispatch/web/src/features/conversation/attempt-outcome.ts"
    );
    type Stored = Parameters<typeof rules.deliveryOutcome>[0];
    outcome = (delivery) => rules.attemptOutcome(rules.deliveryOutcome(delivery as Stored));
    cardRule = (delivery, sessionGone) => {
      const read = { ...rules.deliveryOutcome(delivery as Stored), sessionGone };
      const said = rules.attemptOutcome(read);
      return { outcome: said, lines: rules.attemptLines(said, read) };
    };
  } catch (error) {
    outcomeError = String(error);
  }
  const getJson = async (path: string): Promise<unknown> => {
    const answer = await fetch(`${dispatch}${path}`, { headers: { "X-Dispatch-User": user } });
    return answer.ok ? answer.json() : { status: answer.status };
  };
  const events = readFileSync(join(evidence, "provider.jsonl"), "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as ProviderEvent);
  const ends = new Map<number, string>();
  for (const event of events)
    if (event.seq !== undefined && (event.kind === "answered" || event.kind === "aborted"))
      ends.set(event.seq, event.kind);
  const endOf = (request: ProviderEvent) =>
    request.seq === undefined ? "none" : (ends.get(request.seq) ?? "none");
  const requests = events.filter((event) => event.kind === "request");
  const readJson = (path: string): unknown =>
    existsSync(path) ? JSON.parse(readFileSync(path, "utf8")) : undefined;
  const calls = dispatchCalls(join(evidence, "logs", "dispatch.log")).filter((call) =>
    call.agent.startsWith("claude-envoy/")
  );
  const rows: Row[] = [];
  for (const caseDir of readdirSync(evidence)
    .filter((name) => name.startsWith("case-"))
    .sort()) {
    const dir = join(evidence, caseDir);
    const abort = readAbort(dir);
    const settled = readSettled(dir);
    const sendsDir = join(dir, "sends");
    if (!existsSync(sendsDir)) continue;
    const transcript: TranscriptRow[] = existsSync(join(dir, "transcript.jsonl"))
      ? readFileSync(join(dir, "transcript.jsonl"), "utf8")
          .split("\n")
          .filter(Boolean)
          .flatMap((line) => {
            try {
              return [JSON.parse(line) as TranscriptRow];
            } catch {
              return [];
            }
          })
      : [];
    const sends = readdirSync(sendsDir)
      .filter((name) => name.endsWith(".json"))
      .map((name) => JSON.parse(readFileSync(join(sendsDir, name), "utf8")) as Sent);
    sends.sort((a, b) => Number(a.firstTryAt ?? 0) - Number(b.firstTryAt ?? 0));
    // The rows the driver wrote itself (append-row) stand for another input of the same words, so
    // no Send is judged by them: they are left out of its transcript rows and of its count in one
    // model context, which holds them once they are in the conversation.
    const appendedFile = join(dir, "appended-rows.jsonl");
    const appended = new Set(
      (existsSync(appendedFile) ? readFileSync(appendedFile, "utf8") : "")
        .split("\n")
        .filter(Boolean)
        .flatMap((line) => {
          try {
            return [String(field(JSON.parse(line), "uuid"))];
          } catch {
            return [];
          }
        })
    );
    const isAppended = (row: TranscriptRow) => row.uuid !== undefined && appended.has(row.uuid);
    const appendedTexts = transcript
      .filter(isAppended)
      .map((row) => textsOf(row.message?.content).join("\n"));
    // The head bridge's journal of the case, every file of it: what the bridge recorded of each
    // Send, which names the layer that decided a Send an earlier release accepted.
    const journalDir = join(dir, "bridge-journal");
    const journal = (
      existsSync(journalDir)
        ? readdirSync(journalDir).filter((name) => name.endsWith(".jsonl"))
        : []
    ).flatMap((name) =>
      readFileSync(join(journalDir, name), "utf8")
        .split("\n")
        .filter(Boolean)
        .flatMap((line) => {
          try {
            return [JSON.parse(line) as Record<string, unknown>];
          } catch {
            return [];
          }
        })
    );
    // Case P's staging: whether its relaunch stood for a pod replacement, and the user agent of the
    // release that moved its Sends.
    let podStart: string | undefined;
    let legacy = "";
    if (caseDir === `case-${POD_CASE}`) {
      const first = readJson(join(dir, "claim-gen1.json"));
      podStart = newPodStart(
        dir,
        String(field(first, "session")),
        Number(field(first, "generation"))
      );
      legacy = `claude-envoy/${String(field(readJson(join(dir, "case.json")), "legacyPackage"))}`;
    }
    // What a case of a Send no restart decides recorded: the driver's facts, its Dispatch proxy's
    // exchanges, its claude-envoy servers' stderr, its bridge's log and its process samples.
    const sendCase = SEND_CASES[caseDir.slice("case-".length)] !== undefined;
    const linesOf = (path: string) =>
      existsSync(path) ? readFileSync(path, "utf8").split("\n").filter(Boolean) : [];
    const driven = sendCase ? drivenFacts(dir) : {};
    const exchanges = sendCase
      ? jsonLines(join(dir, "dispatch-proxy.jsonl")).filter(
          (each) => field(each, "kind") === "exchange"
        )
      : [];
    const stderr = sendCase
      ? readdirSync(dir)
          .filter((name) => /^plugin-stderr-.*\.log$/.test(name))
          .flatMap((name) => linesOf(join(dir, name)))
      : [];
    const bridgeLog = sendCase ? linesOf(join(dir, "bridge.log")) : [];
    const procs = jsonLines(join(dir, "procs.jsonl")) as ProcSample[];
    for (const sent of sends) {
      const turns = requests.filter(
        (request) => request.main && request.lastUserTokens?.includes(sent.token)
      );
      const sideRequests = requests.filter(
        (request) => !request.main && request.lastUserTokens?.includes(sent.token)
      ).length;
      const inContext = Math.max(
        0,
        ...requests
          .filter((request) => request.main)
          .map(
            (request) =>
              (request.history?.[sent.token] ?? 0) -
              appendedTexts.filter((text) => text.includes(sent.token)).length
          )
      );
      const transcriptRows = transcript
        .filter(
          (row) =>
            row.type === "user" &&
            !isAppended(row) &&
            textsOf(row.message?.content).join("\n").includes(sent.token)
        )
        .map((row) => {
          const blocks = textsOf(row.message?.content).filter((text) => text.includes(sent.token));
          return {
            uuid: row.uuid,
            timestamp: row.timestamp,
            isMeta: row.isMeta,
            carriedAs: [...new Set(blocks.map((text) => carriedAs(text, sent.text)))]
              .sort()
              .join("+"),
            text: blocks.join("\n").slice(0, 300),
          };
        });
      const deliveries: Delivery[] = [];
      const replies: Row["replies"] = [];
      let latestOutcome: string | undefined;
      let staging: string | undefined;
      if (sent.id) {
        const stored = await getJson(`/api/v1/messages/${encodeURIComponent(String(sent.id))}`);
        const listed = field(field(stored, "message"), "deliveries");
        const list: unknown[] = Array.isArray(listed) ? listed : [];
        for (const delivery of list) {
          deliveries.push(
            Object.fromEntries(DELIVERY_FIELDS.map((name) => [name, field(delivery, name)]))
          );
          const replyId = field(delivery, "reply_id");
          if (replyId) {
            // A read of a reply's own id answers its thread, whose message is the Send, so the
            // reply is taken from the Send's thread by its id.
            const listedReplies = field(stored, "replies");
            const inThread = (Array.isArray(listedReplies) ? listedReplies : []).find(
              (each) => field(each, "id") === replyId
            );
            const reply =
              inThread ??
              field(
                await getJson(`/api/v1/messages/${encodeURIComponent(String(replyId))}`),
                "message"
              );
            replies.push({
              id: replyId,
              body:
                field(reply, "id") === replyId
                  ? String(field(reply, "body"))
                  : `unread: no message ${String(replyId)} in the thread`,
            });
          }
        }
        const latest = list.at(-1);
        try {
          latestOutcome =
            latest === undefined ? "none" : outcome ? outcome(latest) : `unread: ${outcomeError}`;
        } catch (error) {
          latestOutcome = `unread: ${String(error)}`;
        }
        if (podStart !== undefined && MOVED_SENDS.includes(sent.label))
          staging = podStart.startsWith("UNSTAGED")
            ? podStart
            : movedStaging(
                calls.filter((call) => call.path.includes(`/messages/${String(sent.id)}`)),
                legacy,
                field(stored, "replies"),
                sent.session
              );
      }
      const answered = turns.filter((request) => endOf(request) === "answered").length;
      const aborted = turns.filter((request) => endOf(request) === "aborted").length;
      const reached = turns.length;
      const modelRequests = turns.map((request) => ({
        seq: request.seq,
        at: request.at,
        end: endOf(request),
        carriedAs: [
          ...new Set(
            (request.lastUserBlocks ?? [])
              .filter((text) => text.includes(sent.token))
              .map((text) => carriedAs(text, sent.text))
          ),
        ]
          .sort()
          .join("+"),
      }));
      const twice = reached > 1 || transcriptRows.length > 1 || inContext > 1;
      const card = [...modelRequests, ...transcriptRows].some((ref) =>
        ref.carriedAs.includes("card")
      );
      const written = deliveries.some((delivery) => delivery.write_receipt === "written");
      const key = `${sent.case}/${sent.label}`;
      const gate = sent.case !== RECORDED_CASE;
      const expected = expectationOf(sent.label);
      const movedOnly =
        latestOutcome === "answered" &&
        replies.length > 0 &&
        replies.every((reply) => reply.body === MOVED_ACCEPTED_SEND_REPLY);
      let verdict: string;
      let timing: string | undefined;
      let sendFacts: Record<string, unknown> | undefined;
      const unsettled = unstagedByAbort(abort, settled, Number(sent.acceptedAt ?? sent.firstTryAt));
      if (!sent.id) verdict = "NOT SENT";
      else if (unsettled !== undefined) verdict = unsettled;
      else if (staging?.startsWith("UNSTAGED")) verdict = staging;
      else if (!gate)
        verdict = `RECORDED: reached the model ${reached} time(s), ${answered} answered; Dispatch ${latestOutcome ?? "no attempt"}`;
      else if (RECEIPT_SENDS[key] || ONCE_SENDS[key] || ONE_RUN_SENDS[key] || UNTOLD_SENDS[key]) {
        const facts: ReceiptFacts = {
          id: String(sent.id),
          deliveries,
          acceptPosts: calls
            .filter(
              (call) =>
                call.method === "POST" &&
                call.path.startsWith(`/api/v1/messages/${String(sent.id)}/deliveries/`) &&
                call.path.endsWith("/accept")
            )
            .map(({ time, at, status }) => ({ time, at, status })),
          receiptPosts: calls
            .filter(
              (call) =>
                call.method === "POST" &&
                call.path.startsWith(`/api/v2/messages/${String(sent.id)}/deliveries/`) &&
                call.path.endsWith("/write-receipts")
            )
            .map(({ time, at, status }) => ({ time, at, status })),
          replyPosts: calls
            .filter(
              (call) =>
                call.method === "POST" && call.path === `/api/v1/messages/${String(sent.id)}/reply`
            )
            .map(({ time, at, status }) => ({ time, at, status })),
          rows: transcriptRows,
          restart: readRestart(dir),
          queued: readQueued(dir),
        };
        if (RECEIPT_SENDS[key]) verdict = receiptVerdict(facts);
        else if (ONE_RUN_SENDS[key]) {
          verdict = oneRunVerdict(facts);
          if (sent.label === "S2") timing = restartTiming(facts);
        } else if (UNTOLD_SENDS[key]) verdict = untoldVerdict(facts);
        else verdict = onceVerdict(facts);
      } else if (SEND_GATES[key] !== undefined) {
        const id = String(sent.id);
        const postsOf = (prefix: string, suffix: string) =>
          calls
            .filter(
              (call) =>
                call.method === "POST" && call.path.startsWith(prefix) && call.path.endsWith(suffix)
            )
            .map(({ time, at, status }) => ({ time, at, status }));
        const attempts = `/api/v2/messages/${id}/deliveries/`;
        const reads: Record<string, AttemptRead> = {};
        for (const name of readdirSync(dir)) {
          const point = /^snapshot-([^-]+)-(.+)\.json$/.exec(name);
          if (point?.[1] === sent.label && point[2] !== undefined)
            reads[point[2]] = readJson(join(dir, name)) as AttemptRead;
        }
        const number = (value: unknown) => (typeof value === "number" ? value : undefined);
        const judged = sendVerdict(key, {
          id,
          deliveries,
          posts: {
            accept: postsOf(`/api/v1/messages/${id}/deliveries/`, "/accept"),
            handoffs: postsOf(attempts, "/handoffs"),
            clears: postsOf(attempts, "/handoff-clears"),
            receipts: postsOf(attempts, "/write-receipts"),
            replies: postsOf(`/api/v1/messages/${id}/reply`, "/reply"),
          },
          proxied: exchanges
            .filter((each) => String(field(each, "path")).includes(`/messages/${id}/`))
            .map((each) => ({
              at: Number(field(each, "at")),
              path: String(field(each, "path")),
              body:
                typeof field(each, "body") === "string" ? String(field(each, "body")) : undefined,
              status: number(field(each, "status")),
              heldAt: number(field(each, "heldAt")),
            })),
          watch: jsonLines(join(dir, "watch", `attempt-${sent.label}.jsonl`)) as AttemptRead[],
          reads,
          driven,
          stderr,
          bridged: bridgeLog.filter((line) => line.includes(id)),
          requests: turns.map((request) => request.at),
          rows: transcriptRows,
          procs,
          windows: readJson(join(evidence, "session-windows.json")),
          card: cardRule ?? outcomeError ?? "attempt-outcome.ts was not read",
        });
        verdict = judged.verdict;
        sendFacts = judged.facts;
      } else if (expected === "cannot-tell")
        verdict =
          reached === 0 && !written && latestOutcome === "not-yet-known"
            ? "PASS"
            : reached === 0 && !card && movedOnly
              ? "LOST: no model request, and no reply but the moved-Send reply"
              : `NOT CANNOT-TELL: reached the model ${reached} time(s), ${written ? "a written receipt" : "no written receipt"}, Dispatch ${latestOutcome ?? "no attempt"}`;
      else if (reached === 0) verdict = "LOST";
      else if (twice && card) verdict = "TWICE, AS A CARD";
      else if (twice) verdict = "TWICE";
      else if (card) verdict = "AS A CARD";
      else verdict = "PASS";
      // A bridge record names a line by its own id and its row UUID, and only some carry the
      // message: every row id of one message equals the message's UUID outside its low 31 bits
      // (`inboxAttemptUUID`), so a record is the Send's where any id it holds is of that family.
      const family = rowFamily(sent.id);
      const kinds = new Set(
        journal
          .filter(
            (record) =>
              family !== undefined &&
              [record.message, record.id, record.uuid, record.legacy_uuid].some(
                (id) => rowFamily(id) === family
              )
          )
          .map((record) => String(record.kind))
      );
      const unread = deliveries.some((delivery) => delivery.reply_reason === "transcript_unread");
      // The head plugin's take of a Send its turn file records delivered (`deliveredRowLink`):
      // only a release with write receipts asks Dispatch to recover an acceptance, which the head
      // plugin does for a frame of a Send an earlier release accepted; the take posts nothing, and
      // the turn file holds a row of the Send, which says whether identity or words alone tie it.
      const recovered = calls.some(
        (call) =>
          call.method === "POST" &&
          call.status === 200 &&
          call.path.includes(`/messages/${String(sent.id)}/deliveries/`) &&
          call.path.endsWith("/recover")
      );
      const ties = ["plugin-data", "pod-plugin-data"].map((data) =>
        recordedRow(
          readJson(join(dir, data, "turns", `${encodeURIComponent(sent.session)}.json`)),
          sent.id
        )
      );
      const tie = ties.includes("identity")
        ? "identity"
        : ties.includes("words")
          ? "words"
          : undefined;
      const deliveredRowTake =
        recovered &&
        tie !== undefined &&
        replies.every((reply) => reply.body === MOVED_ACCEPTED_SEND_REPLY);
      let decidedBy: string;
      if (kinds.has("outnumbered"))
        decidedBy = "the bridge's first-start rule (outnumbered record)";
      else if (kinds.has("take") && !kinds.has("handover"))
        decidedBy = "the bridge's take on a row of the transcript (take record, no handover)";
      else if (kinds.has("handover"))
        decidedBy = "the head bridge, which handed it over (handover record)";
      else if (unread && tie === "words")
        decidedBy =
          "the plugin's cannot-tell answer on a row its turn file links by words alone (transcript_unread, no bridge record)";
      else if (unread) decidedBy = "the plugin's words check (transcript_unread, no bridge record)";
      else if (deliveredRowTake)
        decidedBy = `the head plugin's take on a row its turn file records delivered (a /recover, the row tied by ${tie === "identity" ? "identity" : "words alone"}, no reply, no bridge record)`;
      else if (reached > 0) decidedBy = "the old pane, before the relaunch (no bridge record)";
      else decidedBy = "nothing recorded";
      rows.push({
        case: sent.case,
        label: sent.label,
        token: sent.token,
        text: sent.text,
        session: sent.session,
        dispatchId: sent.id,
        postedAt: sent.acceptedAt ?? sent.firstTryAt,
        reachedModel: reached,
        answered,
        aborted,
        modelRequests,
        sideRequests,
        maxTimesInOneContext: inContext,
        transcriptRows,
        deliveries,
        latestOutcome,
        replies,
        verdict,
        gate,
        decidedBy,
        ...(staging === undefined ? {} : { staging }),
        ...(timing === undefined ? {} : { timing }),
        ...(sendFacts === undefined ? {} : { facts: sendFacts }),
      });
    }
  }
  // Each case's same-session gate: the claim's final session is the one its first generation
  // registered. The recorded case registers no pane, so its staging and its refusals stand in its
  // place, and an unstaged run fails it.
  const cases: CaseVerdict[] = [];
  for (const caseDir of readdirSync(evidence)
    .filter((name) => name.startsWith("case-"))
    .sort()) {
    const name = caseDir.slice("case-".length);
    const abort = readAbort(join(evidence, caseDir));
    if (abort !== undefined) {
      cases.push({ case: name, verdict: abortedCase(abort), gate: false, detail: abort });
      continue;
    }
    // An R2 case (upgrade-row-r2.ts) registers no claim: its restarts, each back live on the same
    // session, stand in the same-session gate's place.
    const restarts = R2_RESTARTS[name];
    if (restarts !== undefined) {
      const record = readRestart(join(evidence, caseDir));
      const live = record?.restarts.filter((each) => each.live).length ?? 0;
      const verdict =
        live >= restarts
          ? "PASS"
          : `UNSTAGED: ${live} of the case's ${restarts} restart(s) came back live`;
      cases.push({ case: name, verdict, gate: verdict === "PASS", detail: record ?? null });
      continue;
    }
    // A case of a Send no restart decides registers no claim either: where it ends its session,
    // the short horizon in force stands in that gate's place.
    if (SEND_CASES[name] !== undefined) {
      const windows = readJson(join(evidence, "session-windows.json"));
      const driven = drivenFacts(join(evidence, caseDir));
      const verdict = sendCaseVerdict(name, windows, driven);
      cases.push({
        case: name,
        verdict,
        gate: verdict === "PASS",
        detail: SEND_CASES[name]?.endsSession
          ? { windows: windows ?? null, killedAt: driven.killedAt, goneAt: driven.goneAt }
          : { endsSession: false },
      });
      continue;
    }
    if (name === RECORDED_CASE) {
      const staging = readJson(join(evidence, caseDir, "staging.json"));
      const verdict = String(field(staging, "verdict") ?? "UNSTAGED: no staging record");
      const reason = field(staging, "refusalReason");
      cases.push({
        case: name,
        gate: verdict === "staged",
        verdict:
          verdict === "staged"
            ? `RECORDED: the registration refused with ${JSON.stringify(reason ?? null)}`
            : verdict,
        detail: {
          refusals: field(staging, "refusals"),
          finalClaim: readJson(join(evidence, caseDir, "claim-final.json")) ?? null,
        },
      });
      continue;
    }
    const first = field(readJson(join(evidence, caseDir, "claim-gen1.json")), "session");
    const last = field(readJson(join(evidence, caseDir, "claim-final.json")), "session");
    const session =
      !first || !last
        ? `UNREAD: the first generation's session ${String(first ?? "unrecorded")}, the final ${String(last ?? "unrecorded")}`
        : first === last
          ? "PASS"
          : `CHANGED: ${String(first)} then ${String(last)}`;
    // R stages a start the head daemon refused at registration before the start on its plugin
    // (swap-on-refusal), and M and N an attempt Dispatch dates more than an hour back
    // (late-frame.json).
    const swapped =
      existsSync(join(evidence, caseDir, "watch", "swap.jsonl")) &&
      readFileSync(join(evidence, caseDir, "watch", "swap.jsonl"), "utf8").includes(
        '"plugin-swapped"'
      );
    const lateFrame = readJson(join(evidence, caseDir, "late-frame.json"));
    const sendsLateFrame = name === "M" || name === "N";
    // P stages a relaunch that stands for a pod replacement, and the earlier release's move of PT
    // and PC at it (each row's staging).
    let pod: Record<string, string> | undefined;
    if (name === POD_CASE) {
      const gen1 = readJson(join(evidence, caseDir, "claim-gen1.json"));
      pod = {
        newPod: newPodStart(
          join(evidence, caseDir),
          String(first),
          Number(field(gen1, "generation"))
        ),
        ...Object.fromEntries(
          MOVED_SENDS.map((label) => [
            label,
            rows.find((row) => row.case === name && row.label === label)?.staging ??
              `UNSTAGED: ${label} was not stored`,
          ])
        ),
      };
    }
    let verdict = session;
    if (name === "R" && !swapped)
      verdict = "UNSTAGED: the head daemon refused no registration before the start on its plugin";
    if (sendsLateFrame && field(lateFrame, "staged") !== true)
      verdict = `UNSTAGED: LF's Dispatch record is not dated an hour back (${JSON.stringify(lateFrame ?? null)})`;
    const unstaged = Object.values(pod ?? {}).find((staging) => !staging.startsWith("staged"));
    if (unstaged !== undefined) verdict = unstaged;
    cases.push({
      case: name,
      verdict,
      gate: verdict === "PASS",
      detail: { first, last, ...(sendsLateFrame ? { lateFrame } : {}), ...(pod ? { pod } : {}) },
    });
  }
  writeFileSync(
    join(evidence, "table.json"),
    `${JSON.stringify({ outcomeError, rows, cases }, null, 2)}\n`
  );
  const said = (value: unknown) =>
    value === undefined || value === null || value === "" ? "" : String(value);
  const md = [
    "| Send | case | reached-model count (answered/aborted), each request as own or card | most times in one model context | transcript user rows, each as own or card | Dispatch: latest attempt outcome; attempts; replies | decided by | verdict |",
    "|---|---|---|---|---|---|---|---|",
    ...rows.map((row) => {
      const attempts = row.deliveries
        .map(
          (d) =>
            `#${said(d.attempt)} ${said(d.state)}${d.accepted_as ? ` as ${said(d.accepted_as)}` : ""}${d.write_receipt ? ` receipt ${said(d.write_receipt)}` : ""}${d.held_reason ? ` held ${said(d.held_reason)}` : ""}${d.reply_reason ? ` reply_reason ${said(d.reply_reason)}` : ""}`
        )
        .join("; ");
      const replies = row.replies
        .map((reply) => JSON.stringify(reply.body.slice(0, 160)))
        .join("; ");
      const requestsSaid = row.modelRequests
        .map((request) => `${String(request.seq)} ${request.carriedAs || "?"} ${request.end}`)
        .join(", ");
      const rowsSaid = row.transcriptRows
        .map((r) => `${String(r.uuid)} ${r.carriedAs || "?"}`)
        .join(", ");
      return `| ${row.label} \`${row.token}\` | ${row.case} | ${row.reachedModel} (${row.answered}/${row.aborted}) ${requestsSaid} | ${row.maxTimesInOneContext} | ${row.transcriptRows.length} (${rowsSaid}) | ${row.latestOutcome ?? "not sent"}; ${attempts || "no attempt"}${replies ? `; replies ${replies}` : ""} | ${row.decidedBy} | ${row.verdict}${row.timing === undefined ? "" : ` (${row.timing})`} |`;
    }),
    "",
    "| case | same session, or the recorded refusal | verdict |",
    "|---|---|---|",
    ...cases.map(
      (item) =>
        `| ${item.case} | \`${JSON.stringify(item.detail).slice(0, 400)}\` | ${item.verdict} |`
    ),
  ].join("\n");
  writeFileSync(join(evidence, "table.md"), `${md}\n`);
  console.log(md);
  if (outcomeError) console.log(`attempt-outcome.ts could not be read: ${outcomeError}`);
  const failed = [
    ...rows.filter((row) => row.gate && row.verdict !== "PASS"),
    ...rows.filter((row) => !row.gate && !row.dispatchId),
    ...cases.filter((item) => !item.gate),
  ];
  process.exit(failed.length > 0 ? 1 : 0);
}

const [mode, ...rest] = process.argv.slice(2);
const modes: Record<string, (args: string[]) => Promise<void>> = {
  provider,
  monitor,
  send,
  "watch-a": watchA,
  "watch-b": watchB,
  "swap-on-refusal": swapOnRefusal,
  "append-row": appendRow,
  "stage-b": stageB,
  read: readTable,
};
const run = modes[mode ?? ""];
if (!run) {
  console.error(`usage: upgrade-row.ts <${Object.keys(modes).join("|")}> …`);
  process.exit(2);
}
await run(rest);
