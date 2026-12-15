#!/usr/bin/env bun
// The throwaway helper of scripts/e2e/upgrade-row.sh (LINUX-2471, Row Upgrade of
// c-legacy-pending-compatibility). Subcommands:
//   provider  the Anthropic Messages stand-in every Claude Code pane calls (ANTHROPIC_BASE_URL);
//             it logs each request whole enough to count a Send's turns, and holds a request
//             whose newest user text names a token given a delay (POST /__ur/delay)
//   monitor   a /proc recorder of the run's legion, claude and bun processes, every 50 ms
//   send      one person's Send through Dispatch, retried only while Dispatch does not know the
//             session yet
//   watch-a   tails the head daemon's log and sends the stop-grace Send the moment the daemon
//             logs the stale-plugin relaunch of the claim
//   watch-b   finds the 7.3.0 pane's session, holds the head daemon stopped while that pane takes
//             the Send it is to take before its registration is refused, and replaces the plugin
//             directory the moment the daemon logs the relaunch the refusal raised
//   watch-c   waits for the claim's relaunch after the operator's retry, sending the stop-grace
//             Send on its first sign
//   stage-b   whether case B staged its sequence: the 7.3.0 pane's Claude Code wrote S3's row
//             before the daemon refused that pane's registration (UNSTAGED where it did not)
//   read      the per-Send table: model requests, transcript rows and what Dispatch shows
import { createHash } from "node:crypto";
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
import { join } from "node:path";

const TOKEN = /UR[A-Z][A-Z0-9]*-[0-9a-f]{10}/g;
const MODEL = "claude-sonnet-4-5";
const ARGV_SESSION_BOUND_MS = 5_000;
function sleep(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

// field reads one member of a parsed JSON value, undefined where the value has no such member.
function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null && name in value ? Reflect.get(value, name) : undefined;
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
  const toolResult = Array.isArray(last) && last.some((block) => field(block, "type") === "tool_result");
  const history: Record<string, number> = {};
  for (const message of users) {
    for (const token of tokensIn(textsOf(field(message, "content")).join("\n"))) history[token] = (history[token] ?? 0) + 1;
  }
  const tools = field(body, "tools");
  return {
    main: Array.isArray(tools) && tools.length > 0,
    messages: messages.length,
    lastUser,
    lastUserTokens: tokensIn(lastUser),
    toolResult,
    history,
  };
}

function sse(events: [string, object][]): Response {
  const text = events.map(([type, value]) => `event: ${type}\ndata: ${JSON.stringify({ type, ...value })}\n\n`).join("");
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
        return Response.json({ data: [{ id: MODEL, type: "model", display_name: MODEL, created_at: "2025-09-29T00:00:00Z" }], has_more: false, first_id: MODEL, last_id: MODEL });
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
        kind: "request", seq: n, path: url.pathname, model, stream, main: facts.main,
        messages: facts.messages, toolResult: facts.toolResult, lastUser: facts.lastUser.slice(0, 600),
        lastUserTokens: facts.lastUserTokens, history: facts.history, delayMs: delay,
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
        const aborted = await Promise.race([sleep(delay).then(() => false), gone.promise, released.promise]);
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
        return Response.json({ id, type: "message", role: "assistant", model, content: [{ type: "text", text }], stop_reason: "end_turn", stop_sequence: null, usage });
      }
      return sse([
        ["message_start", { message: { id, type: "message", role: "assistant", model, content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 10, output_tokens: 0 } } }],
        ["content_block_start", { index: 0, content_block: { type: "text", text: "" } }],
        ["content_block_delta", { index: 0, delta: { type: "text_delta", text } }],
        ["content_block_stop", { index: 0 }],
        ["message_delta", { delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 5 } }],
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
    return new Map(entries.map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)]));
  } catch {
    return undefined;
  }
}
function argv(pid: number): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter((word, at, all) => word !== "" || at < all.length - 1);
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
  return readdirSync("/proc").filter((name) => /^\d+$/.test(name)).map(Number);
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
    const digest = createHash("sha256").update(readFileSync(`/proc/${pid}/exe`)).digest("hex");
    hashes.set(key, digest);
    return digest;
  } catch (error) {
    return `unread: ${String(error)}`;
  }
}

// summary is what the record keeps of one process of the run: the program, the subcommand or the
// session it runs, and the plugin directory a Claude Code pane's MCP server came from.
function summary(pid: number, exe: string, words: string[], env: Map<string, string>, legions: Set<string>, claude: string) {
  const common = { issue: env.get("LEGION_ISSUE"), generation: env.get("LEGION_GENERATION"), role: env.get("LEGION_ROLE") };
  if (legions.has(exe.replace(/ \(deleted\)$/, ""))) {
    return { program: "legion", subcommand: words.slice(1, 3).join(" "), sha256: exeHash(pid), ...common };
  }
  if (exe.replace(/ \(deleted\)$/, "") === claude) {
    return {
      program: "claude", session: after(words, "--session-id") ?? after(words, "--resume"), resume: words.includes("--resume"),
      pluginDirs: words.flatMap((word, at) => (word === "--plugin-dir" ? [words[at + 1]] : [])), ...common,
      anthropicBaseUrl: env.get("ANTHROPIC_BASE_URL"), dispatchUrl: env.has("DISPATCH_URL"), dispatchTokenFile: env.has("DISPATCH_TOKEN_FILE"),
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
  const live = new Map<string, Proc & { lastSeen: number }>();
  const ignored = new Set<string>();
  // A process caught between its fork and the end of its exec shows Claude Code's binary with an
  // argv that is still empty, so a Claude Code process is recorded only once its argv names its
  // session, or with the reason once ARGV_SESSION_BOUND_MS has passed without one.
  const firstSeen = new Map<string, number>();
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
      if (!env || env.get("LEGION_E2E_RUN") !== mark) {
        ignored.add(key);
        continue;
      }
      const exe = exeOf(pid);
      const words = argv(pid);
      const facts = summary(pid, exe, words, env, legions, claude);
      if (!facts) {
        ignored.add(key);
        continue;
      }
      if (facts.program === "claude" && "session" in facts && facts.session === undefined) {
        const since = firstSeen.get(key) ?? Date.now();
        firstSeen.set(key, since);
        if (Date.now() - since < ARGV_SESSION_BOUND_MS) continue;
        Object.assign(facts, { argvUnread: `no --session-id or --resume in its argv within ${ARGV_SESSION_BOUND_MS} ms` });
      }
      firstSeen.delete(key);
      live.set(key, { ...proc, lastSeen: Date.now() });
      write({ kind: "start", pid, start: proc.start, ppid: proc.ppid, exe, ...facts });
    }
    for (const [key, proc] of live) {
      if (seen.has(key)) continue;
      live.delete(key);
      write({ kind: "exit", pid: proc.pid, start: proc.start, lastSeen: proc.lastSeen });
    }
    await sleep(50);
  }
}

// ---- Dispatch ------------------------------------------------------------------------------
type SendSpec = { label: string; case: string; token: string; text: string; session: string };
type Sent = SendSpec & Record<string, unknown>;

// A Send is retried only on an answer that says Dispatch could not take it yet (no such session,
// no listener) or no answer at all because nothing listened. A request that timed out may have
// been stored, so it is never sent again: a second stored message would be a second Send.
async function postSend(dispatch: string, user: string, spec: SendSpec, deadlineMs: number): Promise<Sent> {
  const firstTryAt = Date.now();
  let attempts = 0;
  let last: unknown;
  for (;;) {
    attempts++;
    try {
      const response = await fetch(`${dispatch}/api/v1/agents/${encodeURIComponent(spec.session)}/messages`, {
        method: "POST",
        headers: { "content-type": "application/json", "X-Dispatch-User": user },
        body: JSON.stringify({ body: spec.text, delivery: "steer" }),
        signal: AbortSignal.timeout(20_000),
      });
      const raw = await response.text();
      let body: unknown = raw;
      try {
        body = JSON.parse(raw);
      } catch {}
      last = { status: response.status, body };
      if (response.status === 201 || response.status === 200) {
        const id = field(body, "id") ?? field(field(body, "message"), "id");
        return { ...spec, firstTryAt, acceptedAt: Date.now(), attempts, status: response.status, id };
      }
      if (![404, 409, 425, 502, 503].includes(response.status)) return { ...spec, firstTryAt, refusedAt: Date.now(), attempts, last };
    } catch (error) {
      const why = String(error);
      last = { error: why };
      if (/timed out|timeout|abort/i.test(why)) return { ...spec, firstTryAt, unknownAt: Date.now(), attempts, last };
    }
    if (Date.now() - firstTryAt > deadlineMs) return { ...spec, firstTryAt, failedAt: Date.now(), attempts, last };
    await sleep(50);
  }
}

async function send(args: string[]) {
  const spec = JSON.parse(flag(args, "--spec")) as SendSpec;
  const sent = await postSend(flag(args, "--dispatch"), flag(args, "--user"), spec, Number(flag(args, "--deadline-ms", "60000")));
  writeFileSync(flag(args, "--out"), `${JSON.stringify(sent, null, 2)}\n`);
  console.log(JSON.stringify({ label: sent.label, id: sent.id, status: sent.status, attempts: sent.attempts }));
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
const WAITS = "its relaunch waits for the agent's turn to end";
const pluginLine = (line: Record<string, unknown>) =>
  typeof line.msg === "string" && /plugin contract|stale|registration|relaunch|shutdown|stop/i.test(line.msg);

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

function claudeSessionOf(issue: string, mark: string, claude: string, notBefore: Set<string>): string | undefined {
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
  const next = flag(args, "--plugin-next");
  const kept = flag(args, "--plugin-kept");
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
  let swapped = false;
  // The 7.3.0 boot registers once the bridge's seeding `/rename` has written the transcript, and the
  // bridge hands Claude Code the deliveries it queued only once that seed has ended, so unheld the
  // refusal lands 25-55 ms after Claude Code dequeues S3 and before it writes S3's row (both runs
  // at 796931bb). The head daemon is held stopped from the session's first sight at the listener
  // until the pane has written S3's row and sent its model request; the registration waits
  // unanswered meanwhile and is refused the moment the daemon runs again.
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
        const response = await fetch(`${envoy}/v1/registry/${encodeURIComponent(session)}?include=unresponsive`, {
          headers: { Authorization: envoyHeader.replace(/^Authorization:\s*/i, "") },
          signal: AbortSignal.timeout(2_000),
        });
        if (response.status === 200) {
          const body: unknown = await response.json();
          if (field(body, "state") === "live") break;
        }
      } catch {}
      await sleep(25);
    }
    write({ kind: "session-live", session });
    held = signalDaemon("SIGSTOP");
    write({ kind: held ? "daemon-held" : "daemon-not-held: not the process started", pid: daemonPid, start: daemonStart });
    try {
      const requests = tail(providerLog, statSync(providerLog).size);
      sent = await postSend(flag(args, "--dispatch"), flag(args, "--user"), { ...spec, session }, 30_000);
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
        row ??= rows?.().find((line) => line.type === "user" && !line.isMeta && textsOf(field(line.message, "content")).join("\n").includes(spec.token));
        request ??= requests().find((line) => line.kind === "request" && line.main && Array.isArray(line.lastUserTokens) && line.lastUserTokens.includes(spec.token));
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
  while (Date.now() < deadline && !swapped) {
    for (const line of read()) {
      if (line.claim !== claim) continue;
      if (pluginLine(line)) write({ kind: "daemon-line", line });
      if (!swapped && typeof line.msg === "string" && line.msg.includes(RELAUNCH)) {
        renameSync(live, kept);
        renameSync(next, live);
        swapped = true;
        write({ kind: "plugin-swapped", from: kept, to: live, trigger: line });
      }
    }
    await sleep(5);
  }
  await sending;
  if (!swapped) write({ kind: "deadline", what: "the daemon logged no relaunch of the refused registration" });
  process.exit(swapped && sent?.id ? 0 : 1);
}

// watch-c waits for the first sign of the relaunch the operator's retry asked for: the daemon's
// log line naming it, or the claim's Claude Code process ending. Its Send then goes at once.
async function watchC(args: string[]) {
  const write = appender(flag(args, "--out"));
  const claim = flag(args, "--claim");
  const read = tail(flag(args, "--log"), Number(flag(args, "--from", "0")));
  const spec = JSON.parse(flag(args, "--spec")) as SendSpec;
  const pid = Number(flag(args, "--claude-pid"));
  const start = flag(args, "--claude-start");
  const deadline = Date.now() + Number(flag(args, "--deadline-ms", "300000"));
  while (Date.now() < deadline) {
    let sign: unknown;
    for (const line of read()) {
      if (line.claim !== claim) continue;
      write({ kind: "daemon-line", line });
      if (!sign && typeof line.msg === "string" && /relaunch|resum|retry|stop|shutdown|replac/i.test(line.msg)) sign = { line };
    }
    if (!sign && stat(pid)?.start !== start) sign = { claudeGone: pid };
    if (sign) {
      write({ kind: "relaunch-sign", sign });
      const sent = await postSend(flag(args, "--dispatch"), flag(args, "--user"), spec, 30_000);
      write({ kind: "sent", sent });
      writeFileSync(flag(args, "--sent"), `${JSON.stringify(sent, null, 2)}\n`);
      process.exit(sent.id ? 0 : 1);
    }
    await sleep(10);
  }
  write({ kind: "deadline", what: "no sign of the relaunch" });
  process.exit(2);
}

// stage-b writes whether case B staged its sequence. S3's row in the transcript is the old pane's
// take when it is earlier than the daemon's refusal of the 7.3.0 registration and the relaunch that
// refusal raises: until then the 7.3.0 pane's Claude Code is the session's only one. (Since #9675
// the refusal is logged before the relaunch; before it, after.) Where it is not, the case is
// UNSTAGED and this exits 1.
async function stageB(args: string[]) {
  const token = flag(args, "--token");
  const claim = flag(args, "--claim");
  const session = flag(args, "--session");
  const read = (path: string) =>
    !existsSync(path)
      ? []
      : readFileSync(path, "utf8").split("\n").flatMap((line) => {
          try {
            return [JSON.parse(line) as Record<string, unknown>];
          } catch {
            return [];
          }
        });
  // The daemon's times carry nanoseconds, which Date.parse does not read.
  const ms = (time: unknown) => (typeof time === "string" ? Date.parse(time.replace(/(\.\d{3})\d*Z$/, "$1Z")) : Number.NaN);
  const daemon = read(flag(args, "--daemon-log")).filter((line) => line.claim === claim);
  const refusal = daemon.find((line) => line.msg === "api: refused a claim request" && line.request === "register");
  const relaunch = daemon.find((line) => typeof line.msg === "string" && line.msg.includes(RELAUNCH) && line.trigger === "registration");
  const rows = read(flag(args, "--transcript")).filter(
    (line) => line.type === "user" && !line.isMeta && textsOf(field(line.message, "content")).join("\n").includes(token),
  );
  const events = read(flag(args, "--provider-log"));
  const ends = new Map(events.filter((line) => line.kind === "answered" || line.kind === "aborted").map((line) => [line.seq, line.kind]));
  const refusedAt = refusal ? Math.min(ms(refusal.time), relaunch ? ms(relaunch.time) : Number.POSITIVE_INFINITY) : undefined;
  const requests = events
    .filter((line) => line.kind === "request" && line.main && Array.isArray(line.lastUserTokens) && line.lastUserTokens.includes(token))
    .map((line) => ({ seq: line.seq, at: line.at, end: ends.get(line.seq) ?? "none", beforeRefusal: refusedAt === undefined ? undefined : Number(line.at) < refusedAt }));
  const records = read(flag(args, "--processes"));
  const exits = new Map(records.filter((line) => line.kind === "exit").map((line) => [`${line.pid}:${line.start}`, line.lastSeen]));
  const claudes = records
    .filter((line) => line.kind === "start" && line.program === "claude" && line.session === session)
    .map((line) => ({ pid: line.pid, start: line.start, resume: line.resume, firstSeenAt: line.at, lastSeenAt: exits.get(`${line.pid}:${line.start}`) }));
  const first = rows[0];
  const lead = first && refusedAt !== undefined ? refusedAt - ms(first.timestamp) : undefined;
  const staged = lead !== undefined && lead > 0;
  const verdict = staged
    ? "staged"
    : `UNSTAGED: ${!refusal ? "the daemon logged no refusal of the 7.3.0 registration" : !first ? "the transcript holds no row of S3" : `S3's first row (${String(first.timestamp)}) is not earlier than the refusal (${String(refusal.time)}) and its relaunch (${String(relaunch?.time)})`}`;
  // The 7.3.0 pane's Claude Code is started with --session-id, the relaunched one with --resume.
  const oldPane = claudes.find((started) => started.resume === false);
  const result = {
    token, verdict, rowBeforeRefusalMs: lead, refusalAt: refusal?.time, relaunchAt: relaunch?.time, oldPaneClaude: oldPane,
    s3Rows: rows.map((line) => ({ uuid: line.uuid, timestamp: line.timestamp })), s3Requests: requests, claudeProcesses: claudes,
    hold: read(flag(args, "--watch")).filter((line) => line.kind !== "daemon-line"),
  };
  writeFileSync(flag(args, "--out"), `${JSON.stringify(result, null, 2)}\n`);
  const pane = !oldPane
    ? "the monitor recorded no Claude Code of the session started with --session-id"
    : `the 7.3.0 pane's Claude Code ${String(oldPane.pid)} was last seen ${oldPane.lastSeenAt === undefined ? "at the end of the record" : `at ${new Date(Number(oldPane.lastSeenAt)).toISOString()}`}`;
  const said = staged
    ? `: S3's row ${String(first?.uuid)} at ${String(first?.timestamp)}, ${lead} ms before the refusal (${String(refusal?.time)}) or its relaunch (${String(relaunch?.time)}), whichever came first; ${pane}`
    : "";
  console.log(`case-B staging: ${verdict}${said}`);
  process.exit(staged ? 0 : 1);
}

// ---- the table -----------------------------------------------------------------------------
type ProviderEvent = { kind: string; seq?: number; at: number; main?: boolean; lastUserTokens?: string[]; history?: Record<string, number> };
type TranscriptRow = { type?: string; uuid?: string; timestamp?: string; isMeta?: boolean; message?: { content?: unknown } };
const DELIVERY_FIELDS = ["attempt", "session_id", "state", "accepted_as", "write_receipt", "written_at", "held_reason", "write_receipt_expired_at",
  "error", "reply_id", "reply_reason", "withdrawn_at", "duplicate", "created_at"] as const;
type Delivery = Partial<Record<(typeof DELIVERY_FIELDS)[number], unknown>>;
type Row = {
  case: string; label: string; token: string; text: string; session: string; dispatchId: unknown; postedAt: unknown;
  reachedModel: number; answered: number; aborted: number; modelRequests: { seq?: number; at: number; end: string }[];
  sideRequests: number; maxTimesInOneContext: number; transcriptRows: { uuid?: string; timestamp?: string; isMeta?: boolean; text: string }[];
  deliveries: Delivery[]; latestOutcome?: string; replies: { id: unknown; body: string }[]; verdict: string;
};

async function readTable(args: string[]) {
  const evidence = flag(args, "--evidence");
  const repo = flag(args, "--repo");
  const dispatch = flag(args, "--dispatch");
  const user = flag(args, "--user");
  let outcome: ((delivery: unknown) => string) | undefined;
  let outcomeError: string | undefined;
  // The dashboard's own rule names each attempt's outcome. It is imported at run time so a module
  // of the web app that cannot load outside its build leaves the table with the raw fields.
  try {
    const rules = await import(join(repo, "packages/dispatch/web/src/features/conversation/delivery.ts"));
    outcome = (delivery) => rules.attemptOutcome(rules.deliveryOutcome(delivery));
  } catch (error) {
    outcomeError = String(error);
  }
  const getJson = async (path: string): Promise<unknown> => {
    const answer = await fetch(`${dispatch}${path}`, { headers: { "X-Dispatch-User": user } });
    return answer.ok ? answer.json() : { status: answer.status };
  };
  const events = readFileSync(join(evidence, "provider.jsonl"), "utf8").split("\n").filter(Boolean).map((line) => JSON.parse(line) as ProviderEvent);
  const ends = new Map<number, string>();
  for (const event of events) if (event.seq !== undefined && (event.kind === "answered" || event.kind === "aborted")) ends.set(event.seq, event.kind);
  const endOf = (request: ProviderEvent) => (request.seq === undefined ? "none" : (ends.get(request.seq) ?? "none"));
  const requests = events.filter((event) => event.kind === "request");
  const rows: Row[] = [];
  for (const caseDir of readdirSync(evidence).filter((name) => name.startsWith("case-")).sort()) {
    const dir = join(evidence, caseDir);
    const sendsDir = join(dir, "sends");
    if (!existsSync(sendsDir)) continue;
    const transcript: TranscriptRow[] = existsSync(join(dir, "transcript.jsonl"))
      ? readFileSync(join(dir, "transcript.jsonl"), "utf8").split("\n").filter(Boolean).flatMap((line) => {
          try {
            return [JSON.parse(line) as TranscriptRow];
          } catch {
            return [];
          }
        })
      : [];
    const sends = readdirSync(sendsDir).filter((name) => name.endsWith(".json")).map((name) => JSON.parse(readFileSync(join(sendsDir, name), "utf8")) as Sent);
    sends.sort((a, b) => Number(a.firstTryAt ?? 0) - Number(b.firstTryAt ?? 0));
    for (const sent of sends) {
      const turns = requests.filter((request) => request.main && request.lastUserTokens?.includes(sent.token));
      const sideRequests = requests.filter((request) => !request.main && request.lastUserTokens?.includes(sent.token)).length;
      const inContext = Math.max(0, ...requests.filter((request) => request.main).map((request) => request.history?.[sent.token] ?? 0));
      const transcriptRows = transcript
        .filter((row) => row.type === "user" && textsOf(row.message?.content).join("\n").includes(sent.token))
        .map((row) => ({ uuid: row.uuid, timestamp: row.timestamp, isMeta: row.isMeta, text: textsOf(row.message?.content).join("\n").slice(0, 300) }));
      const deliveries: Delivery[] = [];
      const replies: Row["replies"] = [];
      let latestOutcome: string | undefined;
      if (sent.id) {
        const stored = await getJson(`/api/v1/messages/${encodeURIComponent(String(sent.id))}`);
        const listed = field(field(stored, "message"), "deliveries");
        const list: unknown[] = Array.isArray(listed) ? listed : [];
        for (const delivery of list) {
          deliveries.push(Object.fromEntries(DELIVERY_FIELDS.map((name) => [name, field(delivery, name)])));
          const replyId = field(delivery, "reply_id");
          if (replyId) {
            const reply = await getJson(`/api/v1/messages/${encodeURIComponent(String(replyId))}`);
            replies.push({ id: replyId, body: String(field(field(reply, "message"), "body") ?? JSON.stringify(reply)) });
          }
        }
        const latest = list.at(-1);
        try {
          latestOutcome = latest === undefined ? "none" : outcome ? outcome(latest) : `unread: ${outcomeError}`;
        } catch (error) {
          latestOutcome = `unread: ${String(error)}`;
        }
      }
      const answered = turns.filter((request) => endOf(request) === "answered").length;
      const aborted = turns.filter((request) => endOf(request) === "aborted").length;
      const reached = turns.length;
      const verdict = !sent.id
        ? "NOT SENT"
        : reached === 0
          ? "LOST: never reached the model (gate fails)"
          : reached > 1 || transcriptRows.length > 1 || inContext > 1
            ? "not lost; OBSERVED its text reaching the model more than once"
            : "not lost; reached the model once";
      rows.push({
        case: sent.case, label: sent.label, token: sent.token, text: sent.text, session: sent.session, dispatchId: sent.id,
        postedAt: sent.acceptedAt ?? sent.firstTryAt, reachedModel: reached, answered, aborted,
        modelRequests: turns.map((request) => ({ seq: request.seq, at: request.at, end: endOf(request) })),
        sideRequests, maxTimesInOneContext: inContext, transcriptRows, deliveries, latestOutcome, replies, verdict,
      });
    }
  }
  writeFileSync(join(evidence, "table.json"), `${JSON.stringify({ outcomeError, rows }, null, 2)}\n`);
  const said = (value: unknown) => (value === undefined || value === null || value === "" ? "" : String(value));
  const md = [
    "| Send | case | reached-model count (answered/aborted) | most times in one model context | transcript user rows | Dispatch: latest attempt outcome; attempts; replies | loss gate; observed |",
    "|---|---|---|---|---|---|---|",
    ...rows.map((row) => {
      const attempts = row.deliveries
        .map((d) => `#${said(d.attempt)} ${said(d.state)}${d.accepted_as ? ` as ${said(d.accepted_as)}` : ""}${d.write_receipt ? ` receipt ${said(d.write_receipt)}` : ""}${d.held_reason ? ` held ${said(d.held_reason)}` : ""}${d.reply_reason ? ` reply_reason ${said(d.reply_reason)}` : ""}`)
        .join("; ");
      const replies = row.replies.map((reply) => JSON.stringify(reply.body.slice(0, 160))).join("; ");
      return `| ${row.label} \`${row.token}\` | ${row.case} | ${row.reachedModel} (${row.answered}/${row.aborted}) | ${row.maxTimesInOneContext} | ${row.transcriptRows.length} (${row.transcriptRows.map((r) => r.uuid).join(", ")}) | ${row.latestOutcome ?? "not sent"}; ${attempts || "no attempt"}${replies ? `; replies ${replies}` : ""} | ${row.verdict} |`;
    }),
  ].join("\n");
  writeFileSync(join(evidence, "table.md"), `${md}\n`);
  console.log(md);
  if (outcomeError) console.log(`delivery.ts could not be read: ${outcomeError}`);
}

const [mode, ...rest] = process.argv.slice(2);
const modes: Record<string, (args: string[]) => Promise<void>> = {
  provider,
  monitor,
  send,
  "watch-a": watchA,
  "watch-b": watchB,
  "watch-c": watchC,
  "stage-b": stageB,
  read: readTable,
};
const run = modes[mode ?? ""];
if (!run) {
  console.error(`usage: upgrade-row.ts <${Object.keys(modes).join("|")}> …`);
  process.exit(2);
}
await run(rest);
