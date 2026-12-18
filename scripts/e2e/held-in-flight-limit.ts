#!/usr/bin/env bun
// The helper of scripts/e2e/held-in-flight-limit.sh. Subcommands:
//   provider     the Anthropic Messages stand-in every Claude Code pane calls (ANTHROPIC_BASE_URL);
//                it logs each conversation request's newest user text and the run's tokens in it
//   monitor      a /proc recorder of the run's legion, claude and plugin processes, every 50 ms
//   send         one person's Send through Dispatch
//   frames       the agent frames, each a POST /v1/messages/send to the session through the listener
//   consumer     reads the session's consumers on the stream (read), waits until the frames are
//                outstanding (wait-held), and lists the messages above each consumer's ack floor
//                (outstanding)
//   live         Chromium on Dispatch's live view of the session: it logs every change of the
//                session line and takes the screenshots and reloads its control file asks for
//   settled      exits 0 once the bridge's count the live view's log holds has stopped changing,
//                and with --line once the session line shows it
//   read         the report: each assertion with the values it was judged on
import { createHash, randomBytes } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import type { BrowserType } from "@playwright/test";
import { type ConsumerInfo, connect, type JetStreamManager } from "nats";

const TOKEN = /HL[A-Z][A-Z0-9]*-[0-9a-f]{10}/g;
const FRAME_PREFIX = "HLF";
const MODEL = "claude-sonnet-4-5";
// The stream every session consumer reads (bus.StreamName, packages/envoy/internal/bus).
const STREAM = "ENVOY_NOTIFICATIONS";
// A session consumer is s-<session id> under the fixed naming mode and carries the session id in
// this metadata key under the fresh one (packages/envoy/consumernames/family.go).
const FIXED_PREFIX = "s-";
const SESSION_METADATA = "envoy.session_id";

function sleep(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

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

function jsonLines(path: string): Record<string, unknown>[] {
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .flatMap((line) => {
      if (line.trim() === "") return [];
      try {
        return [JSON.parse(line) as Record<string, unknown>];
      } catch {
        return [];
      }
    });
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

const isFrame = (token: string) => token.startsWith(FRAME_PREFIX);

// ---- provider ------------------------------------------------------------------------------

// readRequest keeps of one request what the report counts: the newest user text and its tokens,
// and how often each token that is not a frame's appears in the request's user messages. A frame
// token is counted only as how many distinct frames the context holds, since a context of a
// thousand frames logged per token per request would be most of the log.
function readRequest(body: unknown) {
  const listed = field(body, "messages");
  const messages: unknown[] = Array.isArray(listed) ? listed : [];
  const users = messages.filter((message) => field(message, "role") === "user");
  const lastUser = textsOf(field(users.at(-1), "content")).join("\n");
  const history: Record<string, number> = {};
  const frames = new Set<string>();
  for (const message of users) {
    for (const token of tokensIn(textsOf(field(message, "content")).join("\n"))) {
      if (isFrame(token)) frames.add(token);
      else history[token] = (history[token] ?? 0) + 1;
    }
  }
  const tools = field(body, "tools");
  return {
    main: Array.isArray(tools) && tools.length > 0,
    messages: messages.length,
    lastUser,
    lastUserTokens: tokensIn(lastUser),
    history,
    framesInContext: frames.size,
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
  let seq = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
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
      write({
        kind: "request",
        seq: n,
        model,
        stream,
        main: facts.main,
        messages: facts.messages,
        lastUser: facts.lastUser.slice(0, 600),
        lastUserTokens: facts.lastUserTokens,
        history: facts.history,
        framesInContext: facts.framesInContext,
      });
      const id = `msg_hl_${n}`;
      const text = `OK ${facts.lastUserTokens.filter((token) => !isFrame(token)).join(" ") || "frame"}`;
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
// session it runs, and the manifest of the plugin directory a Claude Code pane's MCP server came
// from, read when the process is first seen.
function summary(
  pid: number,
  exe: string,
  words: string[],
  env: Map<string, string>,
  legion: string,
  claude: string
) {
  const common = {
    issue: env.get("LEGION_ISSUE"),
    generation: env.get("LEGION_GENERATION"),
    role: env.get("LEGION_ROLE"),
  };
  const program = exe.replace(/ \(deleted\)$/, "");
  if (program === legion)
    return {
      program: "legion",
      subcommand: words.slice(1, 3).join(" "),
      sha256: exeHash(pid),
      ...common,
    };
  if (program === claude) {
    return {
      program: "claude",
      session: after(words, "--session-id") ?? after(words, "--resume"),
      resume: words.includes("--resume"),
      sha256: exeHash(pid),
      ...common,
    };
  }
  const channel = words.find((word) => word.endsWith("dist/envoy-channel.js"));
  if (channel) {
    let manifest: unknown;
    try {
      const root = channel.slice(0, -"/dist/envoy-channel.js".length);
      const pkg = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
      manifest = {
        name: pkg.name,
        version: pkg.version,
        daemonApiVersion: pkg.legion?.daemonApiVersion,
      };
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
  const legion = flag(args, "--legion");
  const claude = flag(args, "--claude");
  const live = new Map<string, Proc & { lastSeen: number }>();
  const ignored = new Set<string>();
  for (;;) {
    const seen = new Set<string>();
    for (const pid of readdirSync("/proc")
      .filter((name) => /^\d+$/.test(name))
      .map(Number)) {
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
      const facts = summary(pid, exeOf(pid), argv(pid), env, legion, claude);
      if (!facts) {
        ignored.add(key);
        continue;
      }
      live.set(key, { ...proc, lastSeen: Date.now() });
      write({ kind: "start", pid, start: proc.start, ppid: proc.ppid, ...facts });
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
type SendSpec = { label: string; token: string; text: string; session: string };
type Sent = SendSpec & Record<string, unknown>;

// A Send is retried only on an answer that says Dispatch could not take it yet, or on no answer
// because nothing listened. A request that timed out may have been stored, so it is never sent
// again: a second stored message would be a second Send.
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

// ---- agent frames --------------------------------------------------------------------------

// frames sends --count agent messages to the session through the listener, --parallel at a time,
// each with a token of its own, and records each answer. Every one must be stored (200).
async function frames(args: string[]) {
  const envoy = flag(args, "--envoy");
  const authorization = readFileSync(flag(args, "--auth-header"), "utf8")
    .trim()
    .replace(/^Authorization:\s*/i, "");
  const session = flag(args, "--session");
  const count = Number(flag(args, "--count"));
  const parallel = Number(flag(args, "--parallel", "8"));
  const write = appender(flag(args, "--out"));
  const width = String(count).length;
  let next = 0;
  let refused = 0;
  const worker = async () => {
    for (;;) {
      const index = ++next;
      if (index > count) return;
      const token = `${FRAME_PREFIX}${String(index).padStart(width, "0")}-${randomBytes(5).toString("hex")}`;
      const message = `Held-limit agent frame ${index} of ${count}: reply with ${token}.`;
      const sentAt = Date.now();
      let status = 0;
      let id: unknown;
      let error: string | undefined;
      try {
        const response = await fetch(`${envoy}/v1/messages/send`, {
          method: "POST",
          headers: { "content-type": "application/json", authorization },
          body: JSON.stringify({
            target_session: session,
            source: "agent",
            source_session: "held-limit-sender",
            message,
          }),
          signal: AbortSignal.timeout(20_000),
        });
        status = response.status;
        const body: unknown = await response.json().catch(() => undefined);
        id = field(body, "id");
        if (status !== 200) error = JSON.stringify(body);
      } catch (caught) {
        error = String(caught);
      }
      if (status !== 200) refused++;
      write({ index, token, sentAt, status, id, error });
    }
  };
  await Promise.all(Array.from({ length: parallel }, worker));
  console.log(JSON.stringify({ count, refused }));
  process.exit(refused === 0 ? 0 : 1);
}

// ---- the session's consumers ---------------------------------------------------------------
type ConsumerReading = {
  name: string;
  max_ack_pending: number | undefined;
  num_ack_pending: number;
  num_pending: number;
  num_redelivered: number;
  num_waiting: number;
  delivered_stream_seq: number;
  ack_floor_stream_seq: number;
  filter_subjects: string[];
  created: string;
};

function reading(info: ConsumerInfo): ConsumerReading {
  const filters =
    info.config.filter_subjects ?? (info.config.filter_subject ? [info.config.filter_subject] : []);
  return {
    name: info.name,
    max_ack_pending: info.config.max_ack_pending,
    num_ack_pending: info.num_ack_pending,
    num_pending: info.num_pending,
    num_redelivered: info.num_redelivered,
    num_waiting: info.num_waiting,
    delivered_stream_seq: info.delivered.stream_seq,
    ack_floor_stream_seq: info.ack_floor.stream_seq,
    filter_subjects: filters,
    created: info.created,
  };
}

async function sessionConsumers(jsm: JetStreamManager, session: string): Promise<ConsumerInfo[]> {
  const found: ConsumerInfo[] = [];
  for await (const info of jsm.consumers.list(STREAM)) {
    if (
      info.name === `${FIXED_PREFIX}${session}` ||
      info.config.metadata?.[SESSION_METADATA] === session
    )
      found.push(info);
  }
  return found;
}

// subjectMatches is NATS's own rule for a filter: `*` matches one token and `>` the rest.
function subjectMatches(filter: string, subject: string): boolean {
  const want = filter.split(".");
  const have = subject.split(".");
  for (let at = 0; at < want.length; at++) {
    if (want[at] === ">") return have.length > at;
    if (at >= have.length) return false;
    if (want[at] !== "*" && want[at] !== have[at]) return false;
  }
  return want.length === have.length;
}

async function consumer(args: string[]) {
  const [action, ...rest] = args;
  const nc = await connect({ servers: flag(rest, "--nats"), name: "held-in-flight-limit" });
  const jsm = await nc.jetstreamManager();
  const session = flag(rest, "--session");
  const out = flag(rest, "--out");
  const write = appender(out);
  try {
    if (action === "read") {
      const line = write({
        label: flag(rest, "--label"),
        consumers: (await sessionConsumers(jsm, session)).map(reading),
      });
      console.log(JSON.stringify(line));
      return;
    }
    if (action === "wait-held") {
      // Until the stream has delivered the frames and holds every one of them unacked, or holds
      // as many as the consumer's window lets it with the rest waiting, at every reading for
      // --steady-ms: a session that takes the frames acknowledges them within a few seconds of
      // their delivery, and a reading made before then is no hold.
      const count = Number(flag(rest, "--frames"));
      const steady = Number(flag(rest, "--steady-ms", "10000"));
      const deadline = Date.now() + Number(flag(rest, "--deadline-ms"));
      let since: number | undefined;
      for (;;) {
        const listed = (await sessionConsumers(jsm, session)).map(reading);
        const held = listed.reduce((sum, item) => sum + item.num_ack_pending, 0);
        const waiting = listed.reduce((sum, item) => sum + item.num_pending, 0);
        const window = listed.reduce((sum, item) => sum + (item.max_ack_pending ?? 0), 0);
        if (listed.length > 0 && held + waiting >= count && held === Math.min(count, window)) {
          since ??= Date.now();
          if (Date.now() - since >= steady) {
            console.log(JSON.stringify(write({ label: flag(rest, "--label"), consumers: listed })));
            return;
          }
        } else {
          since = undefined;
        }
        if (Date.now() > deadline) {
          console.log(
            JSON.stringify(
              write({ label: `${flag(rest, "--label")} (timed out)`, consumers: listed })
            )
          );
          process.exitCode = 2;
          return;
        }
        await sleep(500);
      }
    }
    if (action === "outstanding") {
      // Every message of the consumer's filters above its ack floor: those delivered and not yet
      // acknowledged up to the delivered sequence, and those still waiting after it.
      const last = (await jsm.streams.info(STREAM)).state.last_seq;
      for (const info of await sessionConsumers(jsm, session)) {
        const read = reading(info);
        for (let seq = read.ack_floor_stream_seq + 1; seq <= last; seq++) {
          let stored: { subject: string; data: Uint8Array; time: Date };
          try {
            stored = await jsm.streams.getMessage(STREAM, { seq });
          } catch {
            continue;
          }
          const subject = stored.subject;
          if (!read.filter_subjects.some((filter) => subjectMatches(filter, subject))) continue;
          const data = new TextDecoder().decode(stored.data);
          let envelope: unknown;
          try {
            envelope = JSON.parse(data);
          } catch {}
          write({
            label: flag(rest, "--label"),
            consumer: read.name,
            seq,
            subject,
            stored: stored.time.toISOString(),
            state: seq <= read.delivered_stream_seq ? "delivered" : "waiting",
            id: field(envelope, "id"),
            source: field(envelope, "source"),
            tokens: tokensIn(data),
          });
        }
      }
      return;
    }
    throw new Error(`consumer ${action ?? ""}: the actions are read, wait-held and outstanding`);
  } finally {
    await nc.close();
  }
}

// ---- the live view -------------------------------------------------------------------------

const HELD_LINE = `document.querySelector('[data-testid="session-held"]')?.textContent ?? null`;

// cardOf is the page expression that reads the live view's rows of the person's Send whose text
// holds token: the user rows of AgentThread.tsx's UserMessage (agent-message-user, or
// agent-message-other for another author's, or agent-send-held while the page itself holds the
// row), each with its text, its delivery notice lines (agent-delivery-notice) and the names of
// the controls in it. The session's answer quotes the token too, but it is no user row.
function cardOf(token: string): string {
  return `[...document.querySelectorAll('[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]')]
    .filter((row) => (row.textContent ?? "").includes(${JSON.stringify(token)}))
    .map((row) => ({
      testid: row.getAttribute("data-testid"),
      messageId: row.getAttribute("data-message-id"),
      text: row.innerText,
      notices: [...row.querySelectorAll('[data-testid="agent-delivery-notice"]')].map((notice) => notice.textContent ?? ""),
      controls: [...row.querySelectorAll('button,[role="button"],a')].map((control) => (control.getAttribute("aria-label") || control.textContent || "").trim()),
    }))`;
}

// live opens the session's live view and logs the session line each time it changes, as
// {kind: "line", text} with text null while the page shows none. It reads commands from --control,
// one a line: `token <token>` names the person's Send whose card each later shot reads,
// `shoot <name>` takes <out>/<name>.png, writes the page's text to <out>/<name>.txt and logs the
// session line and the Send's card as they are then, `reload` reloads the page, `quit` ends it.
async function live(args: string[]) {
  const dispatch = flag(args, "--dispatch");
  const session = flag(args, "--session");
  const out = flag(args, "--out");
  const control = flag(args, "--control");
  const chromium = flag(args, "--chromium", "");
  mkdirSync(out, { recursive: true });
  const write = appender(join(out, "live.jsonl"));
  const require = createRequire(new URL("../../packages/dispatch/package.json", import.meta.url));
  const { chromium: browserType }: { chromium: BrowserType } = require("@playwright/test");
  const browser = await browserType.launch(chromium ? { executablePath: chromium } : {});
  const context = await browser.newContext({
    extraHTTPHeaders: { "X-Dispatch-User": flag(args, "--user") },
    viewport: { width: 1280, height: 1000 },
  });
  const page = await context.newPage();
  page.on("pageerror", (error) => write({ kind: "pageerror", error: String(error) }));
  const url = `${dispatch}/agents/${encodeURIComponent(session)}/live`;
  await page.goto(url, { waitUntil: "domcontentloaded" });
  await page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
  write({ kind: "ready", url });
  let shown: string | null | undefined;
  let token = "";
  let offset = 0;
  // The session's held count and reason as Dispatch stores them from the bridge's reports (the
  // agent list's held_count and held_reason), logged as {kind: "held"} each time they change: the
  // count the session line must show. Every read is also logged as {kind: "read"} with the time it
  // started, so the judge can tell the first read after a reading from a later one. Each change of
  // the line reads it at once, and each shot reads it just before and just after reading the line.
  let stored = "";
  let storedReadAt = 0;
  const readStored = async () => {
    const startedAt = Date.now();
    storedReadAt = startedAt;
    try {
      const answer = await fetch(`${dispatch}/api/v1/agents`, {
        headers: { "X-Dispatch-User": flag(args, "--user") },
        signal: AbortSignal.timeout(5_000),
      });
      const body: unknown = await answer.json();
      const listed = Array.isArray(body) ? body : field(body, "agents");
      const agent = (Array.isArray(listed) ? listed : []).find(
        (item) => field(item, "session_id") === session
      );
      const held = {
        count: field(agent, "held_count") ?? null,
        reason: field(agent, "held_reason") ?? null,
      };
      write({ kind: "read", startedAt, ...held });
      if (JSON.stringify(held) !== stored) {
        stored = JSON.stringify(held);
        write({ kind: "held", ...held });
      }
    } catch {}
  };
  for (;;) {
    let changed = false;
    try {
      const text = (await page.evaluate(HELD_LINE)) as string | null;
      if (text !== shown) {
        shown = text;
        changed = true;
        write({ kind: "line", text });
      }
    } catch {}
    if (changed || Date.now() - storedReadAt >= 1000) await readStored();
    const commands = existsSync(control) ? readFileSync(control, "utf8") : "";
    const fresh = commands.slice(offset);
    const complete = fresh.slice(0, fresh.lastIndexOf("\n") + 1);
    offset += complete.length;
    for (const command of complete.split("\n").filter(Boolean)) {
      const [verb, name] = command.split(" ");
      if (verb === "token" && name) {
        token = name;
        write({ kind: "token", token });
      } else if (verb === "shoot" && name) {
        const path = join(out, `${name}.png`);
        await page.screenshot({ path });
        const pageText = (await page.evaluate("document.body.innerText")) as string;
        writeFileSync(join(out, `${name}.txt`), pageText);
        await readStored();
        const text = (await page.evaluate(HELD_LINE)) as string | null;
        await readStored();
        const cards = token ? await page.evaluate(cardOf(token)) : null;
        write({ kind: "shot", name, path, text, token: token || null, cards });
      } else if (verb === "reload") {
        write({ kind: "reload" });
        await page.reload({ waitUntil: "domcontentloaded" });
        await page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
        shown = undefined;
        write({ kind: "reloaded" });
      } else if (verb === "quit") {
        await context.close();
        await browser.close();
        write({ kind: "quit" });
        process.exit(0);
      } else {
        write({ kind: "unknown-command", command });
      }
    }
    await sleep(200);
  }
}

// The live view's session line for a held count and reason (`sessionHeldLine` in
// packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx); the count is the
// bridge's, as Dispatch stores it from the bridge's report.
function sessionLine(n: number, reason: string): string | null {
  const messages = `${n} ${n === 1 ? "message" : "messages"} held`;
  switch (reason) {
    case "record_unsaved":
      return `${messages}: the session's record cannot be saved`;
    case "undecided_input":
      return `${messages}: the session has not confirmed whether it arrived`;
    case "behind_undecided":
      return `${messages}, starting with one the session has not confirmed`;
    case "output_unsaved":
      return "Output held: the session record cannot be saved yet";
    case "output_and_messages":
      return `Output held: the session record cannot be saved yet. ${messages}.`;
  }
  return null;
}

// settled reads --live, the live view's log, and exits 0 where the bridge's count it holds last
// changed at or after --since, is positive with a reason, and a read that started --steady-ms or
// more after that change still found it; with --line, also where the session line the page logged
// last is that count's line. A bridge that takes its frames back after a restart reports the count
// once per frame, many times between two of the live view's reads, so a line read while the count
// climbs can show a count no read recorded.
async function settled(args: string[]) {
  const live = jsonLines(flag(args, "--live"));
  const since = Number(flag(args, "--since"));
  const steady = Number(flag(args, "--steady-ms"));
  const last = (kind: string) => live.filter((event) => event.kind === kind).at(-1);
  const held = last("held") as
    | { at: number; count: number | null; reason: string | null }
    | undefined;
  const read = last("read") as { startedAt: number } | undefined;
  const line = last("line") as { text: string | null } | undefined;
  const ok =
    held !== undefined &&
    held.at >= since &&
    typeof held.count === "number" &&
    held.count > 0 &&
    held.reason !== null &&
    read !== undefined &&
    read.startedAt >= held.at + steady &&
    (!args.includes("--line") || line?.text === sessionLine(held.count, held.reason));
  process.exitCode = ok ? 0 : 1;
}

// ---- the report ----------------------------------------------------------------------------
type Mark = { at: number; name: string; detail?: unknown };
type Row = {
  index: number;
  kind: "user" | "queued";
  uuid?: string;
  timestamp?: string;
  text: string;
};

function transcriptRows(path: string): Row[] {
  const rows: Row[] = [];
  jsonLines(path).forEach((row, index) => {
    const message = field(row, "message");
    const attachment = field(row, "attachment");
    const uuid = row.uuid as string | undefined;
    const timestamp = row.timestamp as string | undefined;
    const ids = {
      ...(uuid === undefined ? {} : { uuid }),
      ...(timestamp === undefined ? {} : { timestamp }),
    };
    if (row.type === "user" && row.isMeta !== true && field(message, "role") === "user") {
      rows.push({
        index,
        kind: "user",
        ...ids,
        text: textsOf(field(message, "content")).join("\n"),
      });
    } else if (row.type === "attachment" && field(attachment, "type") === "queued_command") {
      const prompt = field(attachment, "prompt");
      rows.push({
        index,
        kind: "queued",
        ...ids,
        text: typeof prompt === "string" ? prompt : textsOf(prompt).join("\n"),
      });
    }
  });
  return rows;
}

const seconds = (ms: number) => Math.round(ms / 100) / 10;

async function readReport(args: string[]) {
  const evidence = flag(args, "--evidence");
  const dispatch = flag(args, "--dispatch", "");
  const user = flag(args, "--user", "");
  const expected = Number(flag(args, "--expect"));
  const count = Number(flag(args, "--frames"));
  const at = (path: string) => join(evidence, path);
  const marks = jsonLines(at("marks.jsonl")) as unknown as Mark[];
  const live = jsonLines(at("browser/live.jsonl"));
  const lines = live.filter((event) => event.kind === "line") as {
    at: number;
    text: string | null;
  }[];
  const send = existsSync(at("sends/S1.json"))
    ? (JSON.parse(readFileSync(at("sends/S1.json"), "utf8")) as Sent)
    : undefined;
  const waitStart = typeof send?.acceptedAt === "number" ? send.acceptedAt : undefined;
  const results: { name: string; verdict: "PASS" | "FAIL" | "NOT RUN"; observed: unknown }[] = [];
  const storedHeld = live.filter((event) => event.kind === "held") as {
    at: number;
    count: number | null;
    reason: string | null;
  }[];
  const reads = live.filter((event) => event.kind === "read") as {
    startedAt: number;
    count: number | null;
    reason: string | null;
  }[];
  // The page reads the agent list on its own poll (every 15 s), so the line it shows at a moment
  // is the session line of a record Dispatch stored up to one poll before; the records in force
  // in the 20 s before the reading are the ones it may show. Dispatch's session_held.updated
  // event also refreshes the page as soon as Dispatch stores a count, which can be before the
  // driver's next read logs it. So a line the page drew at drawnAt may also show the count of the
  // read that the change of the line makes at once: the first read that started at or after
  // drawnAt, within changeRead of it. live starts that read right after it logs the line, with
  // only that log write between them, and starts every other read after a screenshot or its
  // 200 ms sleep, each longer than changeRead. So no count that only a later read found is
  // admitted, and none a failed change read would have found, since a failed read logs nothing.
  // Even so, no log tells a count Dispatch stored between the page's drawing and the change read
  // from one it stored before the drawing, since the driver reads the line once a turn of its
  // loop. A shot needs no later read: its own read just after reading the line comes before the
  // shot's record.
  const pageLag = 20_000;
  const changeRead = 10;
  const recordsAt = (moment: number, drawnAt?: number) => {
    const inForce = storedHeld.filter((item) => item.at <= moment - pageLag).at(-1);
    const first =
      drawnAt === undefined ? undefined : reads.find((read) => read.startedAt >= drawnAt);
    const next =
      first && drawnAt !== undefined && first.startedAt <= drawnAt + changeRead
        ? { at: first.startedAt, count: first.count, reason: first.reason }
        : undefined;
    return [
      ...(inForce ? [inForce] : []),
      ...storedHeld.filter((item) => item.at > moment - pageLag && item.at <= moment),
      ...(next ? [next] : []),
    ];
  };
  // judgeLine: the line read at moment, drawn at drawnAt where it is a line the page changed to,
  // is the session line of the bridge's count and reason Dispatch stored then, with a positive
  // count.
  const judgeLine = (text: string | null, moment: number, drawnAt?: number) => {
    const records = recordsAt(moment, drawnAt);
    const matched = records.find(
      (item) =>
        typeof item.count === "number" &&
        item.count > 0 &&
        item.reason !== null &&
        sessionLine(item.count, item.reason) === text
    );
    return {
      ok: text !== null && matched !== undefined,
      bridgeCount: records.at(-1)?.count ?? null,
      bridgeReason: records.at(-1)?.reason ?? null,
      expectedText:
        records.at(-1)?.count && records.at(-1)?.reason
          ? sessionLine(Number(records.at(-1)?.count), String(records.at(-1)?.reason))
          : null,
      recordsJudged: records.map((item) => ({
        at: new Date(item.at).toISOString(),
        count: item.count,
        reason: item.reason,
      })),
    };
  };
  type Card = {
    testid: string;
    messageId: string;
    text: string;
    notices: string[];
    controls: string[];
  };
  const shots = live.filter((event) => event.kind === "shot") as {
    at: number;
    name: string;
    text: string | null;
    cards: Card[] | null;
  }[];
  const shot = (name: string) => shots.find((item) => item.name === name);

  // (1) at its first sight, within 30 s of the wait start, the session line with the bridge's count.
  if (waitStart === undefined) {
    results.push({
      name: "the session's held line with the bridge's count at its first sight, within 30 s of the wait start",
      verdict: "NOT RUN",
      observed: "the Send was not stored",
    });
  } else {
    const before = lines.filter((line) => line.at <= waitStart).at(-1);
    const first = before?.text ? before : lines.find((line) => line.at > waitStart && line.text);
    const elapsed = first ? Math.max(0, first.at - waitStart) : undefined;
    const judged = first
      ? judgeLine(first.text, Math.max(first.at, waitStart), first.at)
      : undefined;
    results.push({
      name: "the session's held line with the bridge's count at its first sight, within 30 s of the wait start",
      verdict: elapsed !== undefined && elapsed <= 30_000 && judged?.ok ? "PASS" : "FAIL",
      observed: {
        seconds: elapsed === undefined ? null : seconds(elapsed),
        text: first?.text ?? null,
        ...judged,
        textsWithin30s: lines
          .filter((line) => line.at > waitStart && line.at <= waitStart + 30_000)
          .map((line) => ({
            secondsAfterTheWaitStart: seconds(line.at - waitStart),
            text: line.text,
          })),
        shownBeforeTheWaitStart: before?.text
          ? {
              since: new Date(before.at).toISOString(),
              secondsBefore: seconds(waitStart - before.at),
            }
          : null,
        waitStart: new Date(waitStart).toISOString(),
        textAtTheHeldScreenshot: shot("held")?.text ?? null,
      },
    });
  }

  // (2) the same after a reload.
  const reloaded = live.find((event) => event.kind === "reloaded") as { at: number } | undefined;
  if (!reloaded) {
    results.push({
      name: "the session's held line with the bridge's count after a reload",
      verdict: "NOT RUN",
      observed: "no reload",
    });
  } else {
    const shown = lines.find((line) => line.at >= reloaded.at && line.text);
    const judged = shown ? judgeLine(shown.text, shown.at, shown.at) : undefined;
    results.push({
      name: "the session's held line with the bridge's count after a reload",
      verdict: shown && shown.at - reloaded.at <= 30_000 && judged?.ok ? "PASS" : "FAIL",
      observed: {
        text: shown?.text ?? null,
        ...judged,
        secondsAfterReload: shown ? seconds(shown.at - reloaded.at) : null,
        textAtTheReloadedScreenshot: shot("reloaded")?.text ?? null,
      },
    });
  }

  // (2b) the same after the bridge restart, before storage returns.
  const beforeRestore = shot("before-restore");
  const beforeJudged = beforeRestore ? judgeLine(beforeRestore.text, beforeRestore.at) : undefined;
  results.push({
    name: "the session's held line with the bridge's count after the bridge restart, before storage returns",
    verdict: !beforeRestore ? "NOT RUN" : beforeJudged?.ok ? "PASS" : "FAIL",
    observed: beforeRestore
      ? { text: beforeRestore.text, ...beforeJudged, at: new Date(beforeRestore.at).toISOString() }
      : "no screenshot before the restore",
  });

  // (2c) the Send's own card shows no Retry and no "Delivered" while the frames are held.
  const heldShots = ["held", "reloaded", "before-restore"].map((name) => ({
    name,
    taken: shot(name),
  }));
  const cardFindings = heldShots.map(({ name, taken }) => {
    const cards = taken?.cards ?? [];
    return {
      shot: name,
      taken: taken !== undefined,
      cards: cards.length,
      retryControls: cards.flatMap((card) =>
        card.controls.filter((control) => /\bretry\b/i.test(control))
      ),
      delivered: cards.some((card) => /\bDelivered\b/.test(card.text)),
      texts: cards.map((card) => card.text),
      notices: cards.map((card) => card.notices),
      controls: cards.map((card) => card.controls),
    };
  });
  results.push({
    name: "the Send's card shows no Retry and no Delivered while held",
    verdict: cardFindings.every((finding) => finding.taken)
      ? cardFindings.every(
          (finding) => finding.cards > 0 && finding.retryControls.length === 0 && !finding.delivered
        )
        ? "PASS"
        : "FAIL"
      : "NOT RUN",
    observed: cardFindings,
  });

  // (3) the line clears within 30 s once storage returns, and does not show again.
  const restored = marks.find((mark) => mark.name === "restore")?.at;
  if (restored === undefined) {
    results.push({
      name: "the line clears within 30 s once storage returns",
      verdict: "NOT RUN",
      observed: "storage was not restored",
    });
  } else {
    const showing = lines.filter((line) => line.at <= restored).at(-1);
    const cleared = lines.find((line) => line.at > restored && line.text === null);
    const again = cleared ? lines.find((line) => line.at > cleared.at && line.text) : undefined;
    results.push({
      name: "the line clears within 30 s once storage returns",
      verdict: cleared && cleared.at - restored <= 30_000 && !again ? "PASS" : "FAIL",
      observed: {
        secondsAfterRestore: cleared ? seconds(cleared.at - restored) : null,
        textAtRestore: showing?.text ?? null,
        textsAfterTheRestore: lines
          .filter((line) => line.at > restored)
          .slice(0, 200)
          .map((line) => ({
            secondsAfterTheRestore: seconds(line.at - restored),
            text: line.text,
          })),
        bridgeCountsAfterTheRestore: storedHeld
          .filter((item) => item.at > restored)
          .slice(0, 200)
          .map((item) => ({
            secondsAfterTheRestore: seconds(item.at - restored),
            count: item.count,
            reason: item.reason,
          })),
        shownAgainAfterTheClear: again
          ? { at: new Date(again.at).toISOString(), text: again.text }
          : null,
      },
    });
  }

  // (4) the Send arrives once, as the person's own turn, and after the frames.
  const sentFrames = jsonLines(at("frames.jsonl")) as {
    index: number;
    token: string;
    status: number;
  }[];
  const rows = transcriptRows(at("transcript.jsonl"));
  const requests = jsonLines(at("provider.jsonl")).filter(
    (event) => event.kind === "request" && event.main
  ) as {
    seq: number;
    lastUserTokens: string[];
    history: Record<string, number>;
  }[];
  const ends = new Map<number, string>();
  for (const event of jsonLines(at("provider.jsonl")))
    if (event.kind === "answered") ends.set(event.seq as number, "answered");
  const frameTokens = new Set(sentFrames.map((frame) => frame.token));
  const firstRow = new Map<string, number>();
  const rowCount = new Map<string, number>();
  for (const row of rows) {
    for (const token of tokensIn(row.text)) {
      rowCount.set(token, (rowCount.get(token) ?? 0) + 1);
      if (!firstRow.has(token)) firstRow.set(token, row.index);
    }
  }
  const firstRequest = new Map<string, number>();
  const requestCount = new Map<string, number>();
  for (const request of requests) {
    for (const token of request.lastUserTokens) {
      requestCount.set(token, (requestCount.get(token) ?? 0) + 1);
      if (!firstRequest.has(token)) firstRequest.set(token, request.seq);
    }
  }
  const framesReached = [...frameTokens].filter((token) => (rowCount.get(token) ?? 0) > 0).length;
  const framesTwice = [...frameTokens].filter(
    (token) => (rowCount.get(token) ?? 0) > 1 || (requestCount.get(token) ?? 0) > 1
  );
  const lastFrameRow = Math.max(-1, ...[...frameTokens].map((token) => firstRow.get(token) ?? -1));
  const lastFrameRequest = Math.max(
    -1,
    ...[...frameTokens].map((token) => firstRequest.get(token) ?? -1)
  );
  if (!send?.token) {
    results.push({
      name: "the Send arrives once, as the person's own turn, after the frames",
      verdict: "NOT RUN",
      observed: "no Send",
    });
  } else {
    const token = send.token;
    const sendRows = rows.filter((row) => row.text.includes(token));
    const sendRequests = requests.filter((request) => request.lastUserTokens.includes(token));
    const inOneContext = Math.max(0, ...requests.map((request) => request.history[token] ?? 0));
    const sendRow = sendRows[0]?.index;
    // The person's own turn is the body Dispatch stored; a card of the Send opens with the card's
    // TOON head (`CARD_HEAD`, packages/envoy-client/src/inbound-card.ts).
    const cardRows = sendRows.filter((row) => row.text.split("\n", 1)[0] === "envoy:");
    const sendRequest = sendRequests[0]?.seq;
    const afterFrames =
      sendRow !== undefined &&
      sendRequest !== undefined &&
      framesReached === frameTokens.size &&
      sendRow > lastFrameRow &&
      sendRequest > lastFrameRequest;
    results.push({
      name: "the Send arrives once, as the person's own turn, after the frames",
      verdict:
        sendRows.length === 1 &&
        cardRows.length === 0 &&
        sendRequests.length === 1 &&
        inOneContext === 1 &&
        afterFrames
          ? "PASS"
          : "FAIL",
      observed: {
        transcriptRows: sendRows.map((row) => ({
          index: row.index,
          kind: row.kind,
          uuid: row.uuid,
          timestamp: row.timestamp,
          card: cardRows.includes(row),
        })),
        modelRequests: sendRequests.map((request) => ({
          seq: request.seq,
          end: ends.get(request.seq) ?? "none",
        })),
        mostTimesInOneContext: inOneContext,
        framesSent: sentFrames.length,
        framesStored: sentFrames.filter((frame) => frame.status === 200).length,
        framesInTranscript: framesReached,
        framesMoreThanOnce: framesTwice.length,
        framesMoreThanOnceTokens: framesTwice.slice(0, 20),
        lastFrameTranscriptIndex: lastFrameRow,
        sendTranscriptIndex: sendRow ?? null,
        lastFrameFirstRequestSeq: lastFrameRequest,
        sendRequestSeq: sendRequest ?? null,
      },
    });
  }

  // (5) the consumer setting read back, against the listener's own value.
  const readings = jsonLines(at("consumer.jsonl")) as {
    at: number;
    label: string;
    consumers: ConsumerReading[];
  }[];
  const restarts = readings.filter((item) => /^(start|after-)/.test(item.label));
  results.push({
    name: `consumer setting read back is ${expected} at start and after each listener and plugin restart`,
    verdict:
      restarts.length > 0 &&
      restarts.every(
        (item) =>
          item.consumers.length > 0 && item.consumers.every((c) => c.max_ack_pending === expected)
      )
        ? "PASS"
        : "FAIL",
    observed: readings.map((item) => ({
      at: new Date(item.at).toISOString(),
      label: item.label,
      consumers: item.consumers.map((c) => ({
        name: c.name,
        max_ack_pending: c.max_ack_pending,
        num_ack_pending: c.num_ack_pending,
        num_pending: c.num_pending,
        delivered: c.delivered_stream_seq,
        ack_floor: c.ack_floor_stream_seq,
      })),
    })),
  });

  // (6) the outstanding frames when the Send was published.
  const held = readings.find((item) => item.label === "frames-held");
  const atSend = readings.find((item) => item.label === "send-published");
  const outstanding = jsonLines(at("outstanding.jsonl")) as {
    seq: number;
    state: string;
    tokens: string[];
  }[];
  const delivered = outstanding.filter((item) => item.state === "delivered");
  const waiting = outstanding.filter((item) => item.state === "waiting");
  const outstandingFrames = delivered.filter((item) =>
    item.tokens.some((token) => frameTokens.has(token))
  );
  results.push({
    name: `${count} frames outstanding and the Send waiting behind them`,
    verdict:
      atSend &&
      atSend.consumers.reduce((sum, c) => sum + c.num_ack_pending, 0) === count &&
      outstandingFrames.length === count &&
      send?.token !== undefined &&
      waiting.some((item) => item.tokens.includes(send.token))
        ? "PASS"
        : "FAIL",
    observed: {
      numAckPendingWhenHeld: held?.consumers.map((c) => c.num_ack_pending) ?? null,
      numAckPendingWhenTheSendWasPublished: atSend?.consumers.map((c) => c.num_ack_pending) ?? null,
      numPendingWhenTheSendWasPublished: atSend?.consumers.map((c) => c.num_pending) ?? null,
      deliveredUnacked: {
        count: delivered.length,
        frames: outstandingFrames.length,
        firstSeq: delivered[0]?.seq ?? null,
        lastSeq: delivered.at(-1)?.seq ?? null,
      },
      waiting: waiting.map((item) => ({ seq: item.seq, tokens: item.tokens })),
    },
  });

  // The plugin and contract each pane registered at, and the Claude Code that ran.
  const processes = jsonLines(at("processes.jsonl"));
  const plugins = processes
    .filter((event) => event.kind === "start" && event.program === "plugin")
    .map((event) => ({
      generation: event.generation,
      pid: event.pid,
      manifest: event.manifestAtStart,
    }));
  const claudes = processes
    .filter((event) => event.kind === "start" && event.program === "claude")
    .map((event) => ({
      generation: event.generation,
      pid: event.pid,
      session: event.session,
      resume: event.resume,
      sha256: event.sha256,
    }));
  const claims = readdirSync(evidence)
    .filter((name) => /^claim-.*\.json$/.test(name))
    .sort()
    .map((name) => {
      const claim: unknown = JSON.parse(readFileSync(at(name), "utf8") || "{}");
      return {
        record: name,
        generation: field(claim, "generation"),
        pluginContract: field(claim, "pluginContract"),
        session: field(claim, "session"),
        state: field(claim, "state"),
      };
    });
  let deliveries: unknown;
  if (dispatch && send?.id) {
    try {
      const answer = await fetch(
        `${dispatch}/api/v1/messages/${encodeURIComponent(String(send.id))}`,
        { headers: { "X-Dispatch-User": user } }
      );
      deliveries = field(field(await answer.json(), "message"), "deliveries");
    } catch (error) {
      deliveries = { unread: String(error) };
    }
  }
  // The Send's card once the line cleared, or at the end of the wait for it: recorded, not judged.
  const afterClear = shot("cleared") ?? shot("not-cleared");
  const cardAfterClear = afterClear
    ? {
        shot: afterClear.name,
        at: new Date(afterClear.at).toISOString(),
        line: afterClear.text,
        cards: afterClear.cards,
      }
    : null;
  // The drain after the restore: when each frame's and the Send's first transcript row was written.
  const rowTime = (token: string) => {
    const stamp = rows.find((row) => row.text.includes(token))?.timestamp;
    return stamp ? Date.parse(stamp) : undefined;
  };
  const frameTimes = [...frameTokens]
    .map(rowTime)
    .filter((time): time is number => time !== undefined);
  const drained =
    restored === undefined
      ? []
      : frameTimes.filter((time) => time > restored).sort((a, b) => a - b);
  const perMinute = new Map<number, number>();
  for (const time of drained) {
    const minute = Math.floor((time - Number(restored)) / 60_000);
    perMinute.set(minute, (perMinute.get(minute) ?? 0) + 1);
  }
  const sendTime = send?.token ? rowTime(send.token) : undefined;
  const drain =
    restored === undefined
      ? null
      : {
          restoredAt: new Date(restored).toISOString(),
          framesInTheTranscriptBeforeTheRestore: frameTimes.length - drained.length,
          framesHandedOverAfterTheRestore: drained.length,
          framesNotInTheTranscript: frameTokens.size - frameTimes.length,
          framesPerMinute: [...perMinute].map(([minute, framesThatMinute]) => ({
            minute,
            frames: framesThatMinute,
          })),
          averageSecondsPerFrame:
            drained.length > 1
              ? seconds((Number(drained.at(-1)) - restored) / drained.length)
              : null,
          lastFrameAt: drained.length ? new Date(Number(drained.at(-1))).toISOString() : null,
          sendAt: sendTime === undefined ? null : new Date(sendTime).toISOString(),
          secondsFromTheRestoreToTheSend:
            sendTime === undefined ? null : seconds(sendTime - restored),
        };
  const report = {
    run: existsSync(at("run.json")) ? JSON.parse(readFileSync(at("run.json"), "utf8")) : null,
    results,
    drain,
    cardAfterClear,
    plugins,
    claudes,
    claims,
    send: send ? { id: send.id, token: send.token, acceptedAt: send.acceptedAt, deliveries } : null,
    marks: marks.map((mark) => ({ ...mark, at: new Date(mark.at).toISOString() })),
    screenshots: shots.map((item) => ({
      name: item.name,
      at: new Date(item.at).toISOString(),
      line: item.text,
      cards: item.cards,
    })),
  };
  writeFileSync(at("report.json"), `${JSON.stringify(report, null, 2)}\n`);
  const md = [
    "| assertion | verdict | observed |",
    "|---|---|---|",
    ...results.map(
      (result) =>
        `| ${result.name} | ${result.verdict} | \`${JSON.stringify(result.observed).replaceAll("|", "\\|")}\` |`
    ),
    "",
    `The Send's card after the clear (recorded): \`${JSON.stringify(cardAfterClear)}\``,
    "",
    `The drain (recorded): \`${JSON.stringify({ ...drain, framesPerMinute: undefined })}\``,
  ].join("\n");
  writeFileSync(at("report.md"), `${md}\n`);
  for (const result of results)
    console.log(
      `${result.verdict} ${result.name}: ${JSON.stringify(result.observed).slice(0, 1500)}`
    );
  console.log(
    `RECORDED the Send's card after the clear: ${JSON.stringify(cardAfterClear).slice(0, 1500)}`
  );
  console.log(`RECORDED the drain: ${JSON.stringify(drain).slice(0, 3000)}`);
  process.exitCode = results.every((result) => result.verdict === "PASS") ? 0 : 1;
}

const [mode, ...rest] = process.argv.slice(2);
const modes: Record<string, (args: string[]) => Promise<void>> = {
  provider,
  monitor,
  send,
  frames,
  consumer,
  live,
  settled,
  read: readReport,
};
const run = modes[mode ?? ""];
if (!run) {
  console.error(`usage: held-in-flight-limit.ts <${Object.keys(modes).join("|")}> …`);
  process.exit(2);
}
await run(rest);
