#!/usr/bin/env bun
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
const STREAM = "ENVOY_NOTIFICATIONS";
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

type SendSpec = { label: string; token: string; text: string; session: string };
type Sent = SendSpec & Record<string, unknown>;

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

const HELD_LINE = `document.querySelector('[data-testid="session-held"]')?.textContent ?? null`;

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

  const beforeRestore = shot("before-restore");
  const beforeJudged = beforeRestore ? judgeLine(beforeRestore.text, beforeRestore.at) : undefined;
  results.push({
    name: "the session's held line with the bridge's count after the bridge restart, before storage returns",
    verdict: !beforeRestore ? "NOT RUN" : beforeJudged?.ok ? "PASS" : "FAIL",
    observed: beforeRestore
      ? { text: beforeRestore.text, ...beforeJudged, at: new Date(beforeRestore.at).toISOString() }
      : "no screenshot before the restore",
  });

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
  const afterClear = shot("cleared") ?? shot("not-cleared");
  const cardAfterClear = afterClear
    ? {
        shot: afterClear.name,
        at: new Date(afterClear.at).toISOString(),
        line: afterClear.text,
        cards: afterClear.cards,
      }
    : null;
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
