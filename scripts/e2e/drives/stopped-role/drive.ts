#!/usr/bin/env bun
// The stopped-role drive (INFRA-6163, for INFRA-204 / INFRA-6630). Not for merge.
//
// It shows what Dispatch stores and shows for a targeted message to a Legion role that no live
// session holds, on the stack that scripts/e2e/agent-system.ts starts with --services-only:
//
//   bun scripts/e2e/agent-system.ts --binaries DIR --services-only -- \
//     bash scripts/e2e/drives/stopped-role/drive.sh [OUT]
//
// drive.sh runs `bun drive.ts OUT` (OUT defaults to /work/out/case). Cases, each on its own issue
// and role (legion-acme-<issue key>-planner):
//   failed     the message is kept, nobody claims the role, the listener's one-hour keep ends.
//   delivered  the message is kept, a new session claims the role, the listener forwards the
//              kept copy, the session does not reply.
// The failed case is created first so its hour runs while the delivered case runs.
//
// The drive does not judge. It prints `EXPECTED <case>/<step> <what>: <expected> | OBSERVED
// <observed>` lines, with the treatment's values (PR #6814) and the control's where known, and
// writes every reading to OUT/<case>/ and OUT/summary.json. A read that fails prints UNKNOWN.
//
// Setup it does on the running stack:
//   1. Dispatch's identity at the listener. The harness starts the listener without
//      ENVOY_DISPATCH_PRINCIPAL/ENVOY_OIDC_* and Dispatch without ENVOY_ACCOUNT_TOKEN_FILE, so the
//      listener refuses Dispatch's role publish and nothing is kept. The drive starts
//      dev-oidc-issuer, stops the harness's listener and Dispatch (found through /proc by their
//      environment), and starts them again with their own environment plus that identity, as
//      scripts/e2e/lib/dispatch-identity.sh does. It skips this when both already have it.
//   2. ACME answers: PUT /v1/legion/projects/acme {"answering":true,...} at the listener, so a
//      role message to an unheld ACME role is kept rather than refused.
//
// Settings (all optional):
//   STOPPED_ROLE_CASES      cases to run, comma-separated (default failed,delivered)
//   STOPPED_ROLE_ISSUER     path of dev-oidc-issuer (default: beside the listener binary, or PATH)
//   STOPPED_ROLE_FAILED_MARGIN_S  seconds to wait past the hour in the failed case (default 1200)
//   CHROME_BIN              Chromium to use for the page (default: searched)
import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import {
  appendFileSync,
  closeSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  statSync,
  writeFileSync,
} from "node:fs";
import net from "node:net";
import { homedir, tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";

const UNKNOWN = "UNKNOWN";
const out = process.argv[2] || "/work/out/case";
mkdirSync(out, { recursive: true });
const logFile = join(out, "drive.log");

// --- clock, log, summary -----------------------------------------------------------------------

/** The time now, read from `date -u` (a clock read, never typed). */
function utc(): string {
  const read = spawnSync("date", ["-u", "+%Y-%m-%dT%H:%M:%S.%3NZ"], { encoding: "utf8" });
  const text = (read.stdout ?? "").trim();
  return read.status === 0 && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d/.test(text) ? text : new Date().toISOString();
}

/** The time now to the second, RFC 3339 with Z, as the listener's Legion records want it. */
function utcSeconds(): string {
  const read = spawnSync("date", ["-u", "+%Y-%m-%dT%H:%M:%SZ"], { encoding: "utf8" });
  const text = (read.stdout ?? "").trim();
  return read.status === 0 && /Z$/.test(text) ? text : new Date().toISOString().replace(/\.\d+Z$/, "Z");
}

function log(line: string): void {
  const stamped = `${utc()} ${line}`;
  console.log(stamped);
  try {
    appendFileSync(logFile, `${stamped}\n`);
  } catch {
    // the console still has it
  }
}

const started = utc();
const runId = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
const summary: Record<string, any> = {
  drive: "stopped-role",
  started_at: started,
  finished_at: UNKNOWN,
  run: runId,
  out,
  system: UNKNOWN,
  schema: UNKNOWN,
  setup: {},
  cases: {},
  lines: [],
};

function saveSummary(): void {
  try {
    writeFileSync(join(out, "summary.json"), `${JSON.stringify(summary, null, 2)}\n`);
  } catch (error) {
    console.error(`could not write summary.json: ${error}`);
  }
}

/** How a value reads in an EXPECTED line: UNKNOWN for a failed read, JSON otherwise. */
function show(value: unknown): string {
  if (value === undefined || value === UNKNOWN) return UNKNOWN;
  if (typeof value === "string") return JSON.stringify(value);
  return JSON.stringify(value) ?? UNKNOWN;
}

function expectLine(
  where: string,
  step: string,
  what: string,
  expected: string,
  observed: unknown,
  at: string
): void {
  log(`EXPECTED ${where}/${step} ${what}: ${expected} | OBSERVED ${show(observed)}`);
  summary.lines.push({ case: where, step, what, expected, observed: observed === undefined ? UNKNOWN : observed, at });
  saveSummary();
}

function observedLine(where: string, step: string, what: string, observed: unknown, at: string): void {
  log(`OBSERVED ${where}/${step} ${what}: ${show(observed)}`);
  summary.lines.push({ case: where, step, what, expected: null, observed: observed === undefined ? UNKNOWN : observed, at });
  saveSummary();
}

function writeJson(file: string, value: unknown): void {
  try {
    writeFileSync(file, `${JSON.stringify(value, null, 2)}\n`);
  } catch (error) {
    log(`could not write ${file}: ${error}`);
  }
}

const sleep = (ms: number) => Bun.sleep(ms);

// --- the stack ---------------------------------------------------------------------------------

let system: any;
try {
  system = JSON.parse(readFileSync(process.env.AGENT_SYSTEM ?? "", "utf8"));
} catch (error) {
  log(`cannot read AGENT_SYSTEM (${process.env.AGENT_SYSTEM ?? "unset"}): ${error}`);
  summary.error = `AGENT_SYSTEM unreadable: ${error}`;
  summary.finished_at = utc();
  saveSummary();
  process.exit(2);
}
const listenerUrl = String(system.listener?.url ?? "").replace(/\/+$/, "");
const dispatchUrl = String(system.dispatch?.url ?? "").replace(/\/+$/, "");
const natsUrl = String(system.nats?.url ?? "");
const dbUrl = String(system.postgres?.databases?.dispatch ?? "");
const person = String(system.person || "ada@example.com");
const project = String(system.project || "ACME");
const listenerLog = String(system.listener?.log ?? "");
const dispatchLog = String(system.dispatch?.log ?? "");
let listenerToken = "";
try {
  listenerToken = readFileSync(String(system.listener?.token_file ?? ""), "utf8").trim();
} catch (error) {
  log(`cannot read the listener's token file: ${error}`);
}
summary.system = {
  commit: system.commit ?? UNKNOWN,
  project,
  person,
  listener: listenerUrl || UNKNOWN,
  dispatch: dispatchUrl || UNKNOWN,
  nats: natsUrl || UNKNOWN,
  listener_log: listenerLog || UNKNOWN,
  dispatch_log: dispatchLog || UNKNOWN,
};
saveSummary();
log(`stopped-role drive ${runId}: listener ${listenerUrl}, Dispatch ${dispatchUrl}, NATS ${natsUrl}, project ${project}, person ${person}, out ${out}`);

const cases = (process.env.STOPPED_ROLE_CASES ?? "failed,delivered")
  .split(",")
  .map((each) => each.trim())
  .filter((each) => each === "failed" || each === "delivered");
const failedMarginS = Number(process.env.STOPPED_ROLE_FAILED_MARGIN_S ?? "1200") || 1200;

// --- processes this drive owns -----------------------------------------------------------------

const owned: { name: string; child: ChildProcess }[] = [];

function running(child: ChildProcess): boolean {
  return child.exitCode === null && child.signalCode === null;
}

function launch(name: string, argv: string[], env: Record<string, string>, cwd: string | undefined, logPath: string): ChildProcess {
  const fd = openSync(logPath, "a");
  const child = spawn(argv[0], argv.slice(1), { cwd, env, stdio: ["ignore", fd, fd] });
  closeSync(fd);
  owned.push({ name, child });
  child.on("error", (error) => log(`${name} did not start: ${error}`));
  child.on("exit", (code, signal) => log(`${name} (pid ${child.pid}) exited: code ${code}, signal ${signal}`));
  return child;
}

async function stopChild(name: string, child: ChildProcess): Promise<void> {
  if (!running(child)) return;
  const exited = new Promise((resolve) => child.once("exit", resolve));
  if (!running(child)) return;
  child.kill("SIGTERM");
  if ((await Promise.race([exited, sleep(20_000).then(() => "late")])) === "late") {
    log(`${name} did not stop within 20 s of SIGTERM; sending SIGKILL`);
    child.kill("SIGKILL");
    await Promise.race([exited, sleep(10_000)]);
  }
}

let ending = false;
async function stopOwned(): Promise<void> {
  for (const { name, child } of [...owned].reverse()) await stopChild(name, child).catch(() => {});
}

process.on("exit", () => {
  for (const { child } of owned) if (running(child)) child.kill("SIGTERM");
});
for (const signal of ["SIGTERM", "SIGINT"] as const) {
  process.on(signal, async () => {
    if (ending) return;
    ending = true;
    log(`${signal}: stopping what the drive started`);
    summary.interrupted_at = utc();
    summary.finished_at = summary.interrupted_at;
    saveSummary();
    await closeBrowser();
    await stopOwned();
    process.exit(143);
  });
}

// --- HTTP --------------------------------------------------------------------------------------

type Answer = { status: number; text: string; json: any; error?: string };

async function http(method: string, url: string, headers: Record<string, string> = {}, body?: unknown, timeoutMs = 30_000): Promise<Answer> {
  try {
    const response = await fetch(url, {
      method,
      headers: body === undefined ? headers : { ...headers, "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: AbortSignal.timeout(timeoutMs),
    });
    const text = await response.text();
    let json: any;
    try {
      json = text === "" ? undefined : JSON.parse(text);
    } catch {
      json = undefined;
    }
    return { status: response.status, text, json };
  } catch (error) {
    return { status: 0, text: "", json: undefined, error: String(error) };
  }
}

const asPerson = (method: string, path: string, body?: unknown) =>
  http(method, `${dispatchUrl}${path}`, { "X-Dispatch-User": person }, body);
const atListener = (method: string, path: string, body?: unknown) =>
  http(method, `${listenerUrl}${path}`, { Authorization: `Bearer ${listenerToken}` }, body);

function answerOf(answer: Answer): any {
  return { status: answer.status, body: answer.json ?? answer.text, ...(answer.error ? { error: answer.error } : {}) };
}

// --- PostgreSQL ----------------------------------------------------------------------------------

async function sql(statement: string): Promise<{ ok: boolean; out: string; err: string }> {
  try {
    const child = Bun.spawn(["psql", dbUrl, "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", statement], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const timer = setTimeout(() => child.kill(), 60_000);
    const [stdout, stderr] = await Promise.all([new Response(child.stdout).text(), new Response(child.stderr).text()]);
    const code = await child.exited;
    clearTimeout(timer);
    return { ok: code === 0, out: stdout.trim(), err: stderr.trim() };
  } catch (error) {
    return { ok: false, out: "", err: String(error) };
  }
}

/** A statement that answers one JSON value, parsed; UNKNOWN when psql or the parse fails. */
async function sqlJson(statement: string): Promise<any> {
  const read = await sql(statement);
  if (!read.ok) {
    log(`psql failed (${read.err.split("\n")[0]}) on: ${statement.replace(/\s+/g, " ").slice(0, 240)}`);
    return UNKNOWN;
  }
  try {
    return JSON.parse(read.out);
  } catch {
    log(`psql answered no JSON (${read.out.slice(0, 120)}) on: ${statement.replace(/\s+/g, " ").slice(0, 240)}`);
    return UNKNOWN;
  }
}

const uuidPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const schema: { deferredBy: any; forwards: any; expiries: any; messageTable: any; commentTable: any } = {
  deferredBy: UNKNOWN,
  forwards: UNKNOWN,
  expiries: UNKNOWN,
  messageTable: UNKNOWN,
  commentTable: UNKNOWN,
};

// A message's attempts are in message_deliveries on builds before #11493 and in comment_deliveries
// (comment_id = the message's id) on builds after it, which store a message as a comment. The
// drive reads both, so it runs unchanged on either build.
async function readSchema(): Promise<void> {
  schema.messageTable = await sqlJson("select to_json(to_regclass('message_deliveries') is not null)");
  schema.commentTable = await sqlJson("select to_json(to_regclass('comment_deliveries') is not null)");
  schema.deferredBy = await sqlJson(
    "select to_json(count(*) > 0) from information_schema.columns where table_name in ('message_deliveries', 'comment_deliveries') and column_name = 'deferred_by'"
  );
  schema.forwards = await sqlJson("select to_json(to_regclass('kept_delivery_forwards') is not null)");
  schema.expiries = await sqlJson("select to_json(to_regclass('kept_delivery_expiries') is not null)");
  summary.schema = {
    at: utc(),
    message_deliveries_table: schema.messageTable,
    comment_deliveries_table: schema.commentTable,
    deliveries_deferred_by: schema.deferredBy,
    kept_delivery_forwards: schema.forwards,
    kept_delivery_expiries: schema.expiries,
  };
  saveSummary();
  log(`schema: message_deliveries ${show(schema.messageTable)}, comment_deliveries ${show(schema.commentTable)}, deferred_by column ${show(schema.deferredBy)}, kept_delivery_forwards ${show(schema.forwards)}, kept_delivery_expiries ${show(schema.expiries)}`);
}

async function attemptRows(id: string): Promise<any> {
  const parts: string[] = [];
  if (schema.messageTable === true) {
    parts.push(`select to_jsonb(d) || jsonb_build_object('stored_in', 'message_deliveries') as r from message_deliveries d where d.message_id::text = '${id}'`);
  }
  if (schema.commentTable === true) {
    parts.push(`select to_jsonb(d) || jsonb_build_object('stored_in', 'comment_deliveries') as r from comment_deliveries d where d.comment_id::text = '${id}'`);
  }
  if (parts.length === 0) return UNKNOWN;
  return sqlJson(`select coalesce(json_agg(r order by (r->>'attempt')::int), '[]'::json) from (${parts.join(" union all ")}) t`);
}

async function forwardRows(id: string): Promise<any> {
  if (schema.forwards !== true) return schema.forwards === false ? "table absent" : UNKNOWN;
  return sqlJson(`select coalesce(json_agg(row_to_json(k)), '[]'::json) from kept_delivery_forwards k where k.post_id::text = '${id}'`);
}

async function expiryRows(id: string): Promise<any> {
  if (schema.expiries !== true) return schema.expiries === false ? "table absent" : UNKNOWN;
  return sqlJson(`select coalesce(json_agg(row_to_json(k)), '[]'::json) from kept_delivery_expiries k where k.post_id::text = '${id}'`);
}

/** Everything the database and Dispatch's API say about one message now. */
async function reading(id: string): Promise<any> {
  const at = utc();
  const rows = await attemptRows(id);
  const full = rows;
  const receipt = `type in ('message.delivery', 'comment.delivery') and (payload->>'message_id' = '${id}' or payload->>'comment_id' = '${id}')`;
  const events = await sqlJson(`select to_json(count(*)) from events where ${receipt}`);
  const eventRows = await sqlJson(`select coalesce(json_agg(row_to_json(e)), '[]'::json) from events e where ${receipt}`);
  const forwards = await forwardRows(id);
  const expiries = await expiryRows(id);
  const api = answerOf(await asPerson("GET", `/api/v1/messages/${id}`));
  return { at, rows, full_rows: full, delivery_events: events, delivery_event_rows: eventRows, kept_delivery_forwards: forwards, kept_delivery_expiries: expiries, api_message: api };
}

function lastRow(rows: any): any {
  return Array.isArray(rows) && rows.length > 0 ? rows[rows.length - 1] : UNKNOWN;
}

function field(row: any, name: string): any {
  if (row === UNKNOWN || row === undefined || row === null || typeof row !== "object") return UNKNOWN;
  if (!(name in row)) return name === "deferred_by" && schema.deferredBy === false ? "column absent" : UNKNOWN;
  return row[name];
}

// --- NATS (a minimal client: no auth in --services-only) -----------------------------------------

type NatsMsg = { subject: string; sid: number; reply: string; headers: Record<string, string>; status: string; data: Buffer };

function parseHeaders(text: string): { headers: Record<string, string>; status: string } {
  const lines = text.split("\r\n");
  const first = lines.shift() ?? "";
  const status = first.replace(/^NATS\/1\.0/, "").trim();
  const headers: Record<string, string> = {};
  for (const line of lines) {
    const colon = line.indexOf(":");
    if (colon > 0) headers[line.slice(0, colon).trim().toLowerCase()] = line.slice(colon + 1).trim();
  }
  return { headers, status };
}

class Nats {
  private socket!: net.Socket;
  private buffer: Buffer = Buffer.alloc(0);
  private nextSid = 1;
  private handlers = new Map<number, (message: NatsMsg) => void>();
  private pongs: (() => void)[] = [];
  private readonly inbox = `_INBOX.srd${process.pid}${Math.random().toString(36).slice(2, 8)}`;
  private waiting = new Map<string, (message: NatsMsg) => void>();
  private nextReply = 1;
  private onInfo: (() => void) | undefined;
  closed = false;

  static async connect(url: string): Promise<Nats> {
    const nats = new Nats();
    await nats.open(url);
    return nats;
  }

  private open(url: string): Promise<void> {
    const address = new URL(url);
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("NATS sent no INFO within 15 s")), 15_000);
      this.onInfo = () => {
        clearTimeout(timer);
        const options = { verbose: false, pedantic: false, headers: true, no_responders: true, protocol: 1, name: "stopped-role-drive", lang: "bun", version: "0.0.0" };
        this.write(`CONNECT ${JSON.stringify(options)}\r\n`);
        this.subscribe(`${this.inbox}.*`, () => {});
        this.flush().then(resolve, reject);
      };
      this.socket = net.createConnection({ host: address.hostname, port: Number(address.port || 4222) });
      this.socket.on("data", (chunk: Buffer) => this.onData(chunk));
      this.socket.on("error", (error) => {
        log(`NATS socket error: ${error}`);
        reject(error);
      });
      this.socket.on("close", () => {
        this.closed = true;
      });
    });
  }

  private onData(chunk: Buffer): void {
    this.buffer = this.buffer.length === 0 ? chunk : Buffer.concat([this.buffer, chunk]);
    for (;;) {
      const end = this.buffer.indexOf("\r\n");
      if (end < 0) return;
      const line = this.buffer.subarray(0, end).toString("utf8");
      const parts = line.split(" ").filter((part) => part !== "");
      const op = (parts[0] ?? "").toUpperCase();
      if (op === "MSG" || op === "HMSG") {
        const subject = parts[1];
        const sid = Number(parts[2]);
        let reply = "";
        let headerBytes = 0;
        let totalBytes = 0;
        if (op === "MSG") {
          if (parts.length === 5) {
            reply = parts[3];
            totalBytes = Number(parts[4]);
          } else totalBytes = Number(parts[3]);
        } else if (parts.length === 6) {
          reply = parts[3];
          headerBytes = Number(parts[4]);
          totalBytes = Number(parts[5]);
        } else {
          headerBytes = Number(parts[3]);
          totalBytes = Number(parts[4]);
        }
        const need = end + 2 + totalBytes + 2;
        if (this.buffer.length < need) return;
        const payload = this.buffer.subarray(end + 2, end + 2 + totalBytes);
        this.buffer = this.buffer.subarray(need);
        const parsed = headerBytes > 0 ? parseHeaders(payload.subarray(0, headerBytes).toString("utf8")) : { headers: {}, status: "" };
        const message = { subject, sid, reply, headers: parsed.headers, status: parsed.status, data: Buffer.from(payload.subarray(headerBytes)) };
        try {
          this.route(message);
        } catch (error) {
          log(`NATS handler failed on ${subject}: ${error}`);
        }
        continue;
      }
      this.buffer = this.buffer.subarray(end + 2);
      if (op === "PING") this.write("PONG\r\n");
      else if (op === "PONG") this.pongs.shift()?.();
      else if (op === "INFO") {
        const onInfo = this.onInfo;
        this.onInfo = undefined;
        onInfo?.();
      } else if (op === "-ERR") log(`NATS: ${line}`);
    }
  }

  private route(message: NatsMsg): void {
    if (message.subject.startsWith(`${this.inbox}.`)) {
      const waiter = this.waiting.get(message.subject);
      if (waiter) {
        this.waiting.delete(message.subject);
        waiter(message);
      }
      return;
    }
    this.handlers.get(message.sid)?.(message);
  }

  private write(data: string | Buffer): void {
    if (!this.closed) this.socket.write(data);
  }

  flush(timeoutMs = 10_000): Promise<void> {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("NATS sent no PONG")), timeoutMs);
      this.pongs.push(() => {
        clearTimeout(timer);
        resolve();
      });
      this.write("PING\r\n");
    });
  }

  subscribe(subject: string, handler: (message: NatsMsg) => void): number {
    const sid = this.nextSid++;
    this.handlers.set(sid, handler);
    this.write(`SUB ${subject} ${sid}\r\n`);
    return sid;
  }

  publish(subject: string, data: string | Buffer = "", reply = ""): void {
    const body = typeof data === "string" ? Buffer.from(data) : data;
    this.write(Buffer.concat([Buffer.from(`PUB ${subject}${reply ? ` ${reply}` : ""} ${body.length}\r\n`), body, Buffer.from("\r\n")]));
  }

  request(subject: string, data: string, timeoutMs = 10_000): Promise<NatsMsg> {
    const reply = `${this.inbox}.${this.nextReply++}`;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.waiting.delete(reply);
        reject(new Error(`no answer on ${subject} within ${timeoutMs} ms`));
      }, timeoutMs);
      this.waiting.set(reply, (message) => {
        clearTimeout(timer);
        if (message.status.startsWith("503")) reject(new Error(`no responders on ${subject}`));
        else resolve(message);
      });
      this.publish(subject, data, reply);
    });
  }

  close(): void {
    try {
      this.socket.end();
    } catch {
      // already closed
    }
    this.closed = true;
  }
}

let nats: Nats | undefined;

async function ensureNats(): Promise<Nats | undefined> {
  if (nats && !nats.closed) return nats;
  try {
    nats = await Nats.connect(natsUrl);
    return nats;
  } catch (error) {
    log(`cannot connect to NATS at ${natsUrl}: ${error}`);
    nats = undefined;
    return undefined;
  }
}

const notificationStream = "ENVOY_NOTIFICATIONS";

/** The last message the listener's notification stream holds on `subject`, decoded. */
async function lastOn(subject: string): Promise<any> {
  const client = await ensureNats();
  if (!client) return UNKNOWN;
  try {
    const answer = JSON.parse(
      (await client.request(`$JS.API.STREAM.MSG.GET.${notificationStream}`, JSON.stringify({ last_by_subj: subject }), 15_000)).data.toString("utf8")
    );
    if (answer.message) {
      const text = Buffer.from(answer.message.data ?? "", "base64").toString("utf8");
      let body: unknown = text;
      try {
        body = JSON.parse(text);
      } catch {
        // not JSON: keep the text
      }
      const headers = answer.message.hdrs ? parseHeaders(Buffer.from(answer.message.hdrs, "base64").toString("utf8")).headers : {};
      return { found: true, subject: answer.message.subject, seq: answer.message.seq, time: answer.message.time, headers, body };
    }
    if (answer.error?.code === 404) return { found: false, subject, error: answer.error };
    log(`the stream answered ${JSON.stringify(answer).slice(0, 300)} for ${subject}`);
    return UNKNOWN;
  } catch (error) {
    log(`cannot read ${subject} from ${notificationStream}: ${error}`);
    return UNKNOWN;
  }
}

/** The stream's subjects under notifications.envoy.kept.> and how many messages each holds. */
async function keptSubjects(): Promise<any> {
  const client = await ensureNats();
  if (!client) return UNKNOWN;
  try {
    const answer = JSON.parse(
      (await client.request(`$JS.API.STREAM.INFO.${notificationStream}`, JSON.stringify({ subjects_filter: "notifications.envoy.kept.>" }), 15_000)).data.toString("utf8")
    );
    if (answer.error) return { error: answer.error };
    return answer.state?.subjects ?? {};
  } catch (error) {
    log(`cannot read the state of ${notificationStream}: ${error}`);
    return UNKNOWN;
  }
}

function found(notice: any): any {
  return notice === UNKNOWN ? UNKNOWN : notice.found === true;
}

// --- files of the services ---------------------------------------------------------------------

function linesOf(file: string, keep: (line: string) => boolean): string[] | typeof UNKNOWN {
  try {
    return readFileSync(file, "utf8").split("\n").filter(keep);
  } catch {
    return UNKNOWN;
  }
}

function saveLines(file: string, lines: string[] | typeof UNKNOWN): void {
  try {
    writeFileSync(file, lines === UNKNOWN ? `${UNKNOWN}: the log could not be read\n` : `${lines.join("\n")}\n`);
  } catch (error) {
    log(`could not write ${file}: ${error}`);
  }
}

// --- Dispatch's identity at the listener -------------------------------------------------------

type Found = { pid: number; argv: string[]; env: Record<string, string>; cwd: string | undefined };

function argvOf(pid: number): string[] | undefined {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter((part, index, all) => part !== "" || index < all.length - 1);
  } catch {
    return undefined;
  }
}

function envOf(pid: number): Record<string, string> | undefined {
  try {
    const env: Record<string, string> = {};
    for (const pair of readFileSync(`/proc/${pid}/environ`, "utf8").split("\0")) {
      const equals = pair.indexOf("=");
      if (equals > 0) env[pair.slice(0, equals)] = pair.slice(equals + 1);
    }
    return env;
  } catch {
    return undefined;
  }
}

/** The process whose program is named `program` and whose environment has `key`=`value`. */
function findProcess(program: string, key: string, value: string): { match?: Found; candidates: number; unreadable: number } {
  let candidates = 0;
  let unreadable = 0;
  const mine = new Set(owned.map(({ child }) => child.pid));
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue;
    const pid = Number(entry);
    if (pid === process.pid || mine.has(pid)) continue;
    const argv = argvOf(pid);
    if (!argv || argv.length === 0 || basename(argv[0]) !== program) continue;
    candidates++;
    const env = envOf(pid);
    if (!env) {
      unreadable++;
      continue;
    }
    if (env[key] !== value) continue;
    let cwd: string | undefined;
    try {
      cwd = readlinkSync(`/proc/${pid}/cwd`);
    } catch {
      cwd = undefined;
    }
    return { match: { pid, argv, env, cwd }, candidates, unreadable };
  }
  return { candidates, unreadable };
}

function gone(pid: number): boolean {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const state = stat.slice(stat.lastIndexOf(")") + 2, stat.lastIndexOf(")") + 3);
    return state === "Z" || state === "X";
  } catch {
    return true;
  }
}

async function stopPid(pid: number): Promise<boolean> {
  try {
    process.kill(pid, "SIGTERM");
  } catch {
    return gone(pid);
  }
  for (const [signal, ms] of [["", 20_000], ["SIGKILL", 10_000]] as const) {
    if (signal) {
      try {
        process.kill(pid, signal);
      } catch {
        // gone
      }
    }
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (gone(pid)) return true;
      await sleep(250);
    }
  }
  return gone(pid);
}

async function healthy(url: string, child: ChildProcess, seconds: number): Promise<boolean> {
  const end = Date.now() + seconds * 1000;
  while (Date.now() < end) {
    if (!running(child)) return false;
    const answer = await http("GET", url, {}, undefined, 3_000);
    if (answer.status >= 200 && answer.status < 300) return true;
    await sleep(1_000);
  }
  return false;
}

function findIssuer(dirs: string[]): string | undefined {
  const named = process.env.STOPPED_ROLE_ISSUER;
  if (named && existsSync(named)) return named;
  for (const dir of dirs) {
    const path = join(dir, "dev-oidc-issuer");
    if (existsSync(path)) return path;
  }
  return Bun.which("dev-oidc-issuer") ?? undefined;
}

const identityAudience = "envoy-listener-e2e";
const identityPrincipal = "system:serviceaccount:e2e:dispatch";

async function startIssuer(issuer: string): Promise<{ url: string; tokenFile: string } | undefined> {
  const tokenFile = join(mkdtempSync(join(tmpdir(), "srd-identity-")), "dispatch-listener-token");
  const issuerLog = join(out, "dev-oidc-issuer.log");
  const child = spawn(issuer, ["--token", `${identityAudience}=${identityPrincipal}=${tokenFile}`], {
    env: process.env as Record<string, string>,
    stdio: ["ignore", "pipe", "pipe"],
  });
  owned.push({ name: "dev-oidc-issuer", child });
  child.on("error", (error) => log(`dev-oidc-issuer did not start: ${error}`));
  child.on("exit", (code, signal) => log(`dev-oidc-issuer (pid ${child.pid}) exited: code ${code}, signal ${signal}`));
  let url = "";
  let issuerText = "";
  const take = (chunk: Buffer) => {
    const text = chunk.toString("utf8");
    issuerText = (issuerText + text).slice(-65_536);
    try {
      appendFileSync(issuerLog, text);
    } catch {
      // the log is a convenience
    }
    const match = /issuer listening url=(\S+)\r?\n/.exec(issuerText);
    if (match && !url) url = match[1];
  };
  child.stdout?.on("data", take);
  child.stderr?.on("data", take);
  const end = Date.now() + 60_000;
  while (Date.now() < end) {
    let tokenWritten = false;
    try {
      tokenWritten = statSync(tokenFile).size > 0;
    } catch {
      tokenWritten = false;
    }
    if (url && tokenWritten) return { url, tokenFile };
    if (!running(child)) break;
    await sleep(250);
  }
  log(`dev-oidc-issuer gave no URL and token within 60 s (url ${url || UNKNOWN}); see ${issuerLog}`);
  return undefined;
}

async function relaunch(name: string, old: Found, extra: Record<string, string>, logPath: string, health: string, seconds: number): Promise<boolean> {
  log(`stopping the harness's ${name} (pid ${old.pid})`);
  if (!(await stopPid(old.pid))) {
    log(`the harness's ${name} (pid ${old.pid}) did not stop`);
    return false;
  }
  const child = launch(name, old.argv, { ...old.env, ...extra }, old.cwd, logPath || join(out, `${name}.log`));
  log(`started ${name} again as pid ${child.pid} with ${Object.keys(extra).join(", ")}`);
  if (await healthy(health, child, seconds)) return true;
  log(`${name} with Dispatch's identity did not answer ${health} within ${seconds} s; starting it again as the harness had it`);
  await stopChild(name, child);
  const plain = launch(`${name}-plain`, old.argv, old.env, old.cwd, logPath || join(out, `${name}.log`));
  await healthy(health, plain, seconds);
  return false;
}

async function setUpIdentity(): Promise<void> {
  const at = utc();
  const record: Record<string, any> = { at };
  summary.setup.identity = record;
  const dispatchPort = (() => {
    try {
      return new URL(dispatchUrl).port;
    } catch {
      return "";
    }
  })();
  const listener = findProcess("listener", "ENVOY_API_TOKEN", listenerToken);
  const dispatch = findProcess("dispatch", "DISPATCH_PORT", dispatchPort);
  record.listener = listener.match ? { pid: listener.match.pid, program: listener.match.argv[0] } : { found: false, candidates: listener.candidates, unreadable_environ: listener.unreadable };
  record.dispatch = dispatch.match ? { pid: dispatch.match.pid, program: dispatch.match.argv[0] } : { found: false, candidates: dispatch.candidates, unreadable_environ: dispatch.unreadable };
  if (!listener.match || !dispatch.match || !listenerToken) {
    record.state = UNKNOWN;
    record.why = "the listener or Dispatch process (or the listener token) could not be found; nothing restarted";
    expectLine("setup", "identity", "Dispatch's identity at the listener", "in place", UNKNOWN, at);
    return;
  }
  const listenerHas = Boolean(listener.match.env.ENVOY_DISPATCH_PRINCIPAL && listener.match.env.ENVOY_OIDC_ISSUER);
  const dispatchHas = Boolean(dispatch.match.env.ENVOY_ACCOUNT_TOKEN_FILE);
  if (listenerHas && dispatchHas) {
    record.state = "already set";
    record.principal = listener.match.env.ENVOY_DISPATCH_PRINCIPAL;
    expectLine("setup", "identity", "Dispatch's identity at the listener", "in place", "already set by the harness", at);
    return;
  }
  const issuer = findIssuer([dirname(listener.match.argv[0]), dirname(dispatch.match.argv[0])]);
  record.issuer = issuer ?? UNKNOWN;
  if (!issuer) {
    record.state = UNKNOWN;
    record.why = "no dev-oidc-issuer beside the listener, beside Dispatch, in STOPPED_ROLE_ISSUER or on PATH";
    expectLine("setup", "identity", "Dispatch's identity at the listener", "in place", UNKNOWN, at);
    return;
  }
  const minted = await startIssuer(issuer);
  if (!minted) {
    record.state = UNKNOWN;
    record.why = "dev-oidc-issuer did not report its URL and token";
    expectLine("setup", "identity", "Dispatch's identity at the listener", "in place", UNKNOWN, utc());
    return;
  }
  record.issuer_url = minted.url;
  record.principal = identityPrincipal;
  const listenerReady = await relaunch(
    "listener",
    listener.match,
    { ENVOY_OIDC_ISSUER: minted.url, ENVOY_OIDC_AUDIENCE: identityAudience, ENVOY_DISPATCH_PRINCIPAL: identityPrincipal },
    listenerLog,
    `${listenerUrl}/readyz`,
    180
  );
  record.listener_ready = listenerReady;
  const dispatchReady = listenerReady
    ? await relaunch("dispatch", dispatch.match, { ENVOY_ACCOUNT_TOKEN_FILE: minted.tokenFile }, dispatchLog, `${dispatchUrl}/healthz`, 300)
    : false;
  record.dispatch_ready = dispatchReady;
  record.state = listenerReady && dispatchReady ? "restarted with the identity" : "restart failed";
  expectLine("setup", "identity", "Dispatch's identity at the listener", "in place", record.state, utc());
}

// --- ACME answers --------------------------------------------------------------------------------

function projectToken(key: string): string {
  return key.toLowerCase().replace(/[^a-z0-9]/g, "");
}

async function makeProjectAnswer(): Promise<void> {
  const token = projectToken(project);
  const end = Date.now() + 60_000;
  let answer: Answer = { status: 0, text: "", json: undefined, error: "not sent" };
  let body: Record<string, unknown> = {};
  while (Date.now() < end) {
    body = { answering: true, updated_at: utcSeconds() };
    answer = await atListener("PUT", `/v1/legion/projects/${token}`, body);
    if (answer.status >= 200 && answer.status < 300) break;
    if (answer.status !== 503 && answer.status !== 0) break;
    await sleep(2_000);
  }
  const at = utc();
  summary.setup.answering = { at, path: `/v1/legion/projects/${token}`, request: body, answer: answerOf(answer) };
  expectLine("setup", "answering", `PUT /v1/legion/projects/${token}`, "2xx", answer.status || UNKNOWN, at);
}

// --- the page --------------------------------------------------------------------------------------

type Browser = { child: ChildProcess; cdp: Cdp; profile: string };
let browser: Browser | undefined;
let browserMissing = false;

class Cdp {
  private nextId = 0;
  private pending = new Map<number, { resolve: (value: any) => void; reject: (error: Error) => void }>();
  private constructor(private readonly socket: WebSocket) {}

  static open(url: string): Promise<Cdp> {
    return new Promise((resolve, reject) => {
      const socket = new WebSocket(url);
      const cdp = new Cdp(socket);
      const timer = setTimeout(() => reject(new Error("the DevTools socket did not open within 30 s")), 30_000);
      socket.onopen = () => {
        clearTimeout(timer);
        resolve(cdp);
      };
      socket.onerror = () => {
        clearTimeout(timer);
        reject(new Error("the DevTools socket failed"));
      };
      socket.onmessage = (event) => {
        const text = typeof event.data === "string" ? event.data : Buffer.from(event.data as ArrayBuffer).toString("utf8");
        let message: any;
        try {
          message = JSON.parse(text);
        } catch {
          return;
        }
        if (typeof message.id !== "number") return;
        const waiter = cdp.pending.get(message.id);
        if (!waiter) return;
        cdp.pending.delete(message.id);
        if (message.error) waiter.reject(new Error(JSON.stringify(message.error)));
        else waiter.resolve(message.result);
      };
    });
  }

  send(method: string, params: Record<string, unknown> = {}, sessionId?: string, timeoutMs = 30_000): Promise<any> {
    const id = ++this.nextId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`${method} got no answer within ${timeoutMs} ms`));
      }, timeoutMs);
      this.pending.set(id, {
        resolve: (value) => {
          clearTimeout(timer);
          resolve(value);
        },
        reject: (error) => {
          clearTimeout(timer);
          reject(error);
        },
      });
      this.socket.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }

  close(): void {
    try {
      this.socket.close();
    } catch {
      // closed
    }
  }
}

function findChromium(): { path: string; shell: boolean } | undefined {
  const isShell = (path: string) => /headless[_-]shell/.test(basename(path));
  for (const path of [process.env.CHROME_BIN, process.env.CHROMIUM_BIN, process.env.CHROME_PATH]) {
    if (path && existsSync(path)) return { path, shell: isShell(path) };
  }
  for (const name of ["chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome", "headless_shell", "chrome-headless-shell"]) {
    const path = Bun.which(name);
    if (path) return { path, shell: isShell(path) };
  }
  const roots = [process.env.PLAYWRIGHT_BROWSERS_PATH, join(homedir(), ".cache/ms-playwright"), "/ms-playwright"].filter(Boolean) as string[];
  const inside = ["chrome-linux/chrome", "chrome-linux64/chrome", "chrome-linux/headless_shell", "chrome-headless-shell-linux64/chrome-headless-shell"];
  for (const root of roots) {
    let entries: string[] = [];
    try {
      entries = readdirSync(root).filter((entry) => entry.startsWith("chromium")).sort().reverse();
    } catch {
      continue;
    }
    for (const entry of entries) {
      for (const tail of inside) {
        const path = join(root, entry, tail);
        if (existsSync(path)) return { path, shell: isShell(path) };
      }
    }
  }
  return undefined;
}

async function openBrowser(): Promise<Browser | undefined> {
  if (browser && running(browser.child)) return browser;
  if (browserMissing) return undefined;
  const chromium = findChromium();
  if (!chromium) {
    browserMissing = true;
    log("no Chromium found (CHROME_BIN, PATH, Playwright's cache); pages read UNKNOWN");
    return undefined;
  }
  const profile = mkdtempSync(join(tmpdir(), "srd-chromium-"));
  const args = [
    chromium.shell ? "--headless" : "--headless=new",
    "--no-sandbox",
    "--disable-gpu",
    "--disable-dev-shm-usage",
    "--remote-debugging-port=0",
    "--remote-allow-origins=*",
    `--user-data-dir=${profile}`,
    "--no-first-run",
    "--no-default-browser-check",
    "--window-size=1400,1100",
    "about:blank",
  ];
  const child = spawn(chromium.path, args, { stdio: ["ignore", "pipe", "pipe"], env: process.env as Record<string, string> });
  owned.push({ name: "chromium", child });
  child.on("error", (error) => log(`Chromium did not start: ${error}`));
  const chromiumLog = join(out, "chromium.log");
  let wsUrl = "";
  let chromiumText = "";
  const take = (chunk: Buffer) => {
    const text = chunk.toString("utf8");
    chromiumText = (chromiumText + text).slice(-65_536);
    try {
      appendFileSync(chromiumLog, text);
    } catch {
      // the log is a convenience
    }
    const match = /DevTools listening on (ws:\/\/\S+)\r?\n/.exec(chromiumText);
    if (match && !wsUrl) wsUrl = match[1];
  };
  child.stdout?.on("data", take);
  child.stderr?.on("data", take);
  const end = Date.now() + 60_000;
  while (!wsUrl && Date.now() < end && running(child)) await sleep(200);
  if (!wsUrl) {
    log(`Chromium (${chromium.path}) gave no DevTools address within 60 s; see ${chromiumLog}`);
    browserMissing = true;
    await stopChild("chromium", child);
    return undefined;
  }
  try {
    const cdp = await Cdp.open(wsUrl);
    browser = { child, cdp, profile };
    log(`Chromium ${chromium.path} answers at ${wsUrl}`);
    return browser;
  } catch (error) {
    log(`cannot open Chromium's DevTools socket: ${error}`);
    browserMissing = true;
    await stopChild("chromium", child);
    return undefined;
  }
}

async function closeBrowser(): Promise<void> {
  if (!browser) return;
  browser.cdp.close();
  await stopChild("chromium", browser.child).catch(() => {});
  browser = undefined;
}

const stateMarker = /Queued|Kept for|Sent to|Sending to|Failed|Answered by|Asking|Accepted|Already sent|Ended by/;

function cardExpression(body: string): string {
  return `(() => {
    const body = ${JSON.stringify(body)};
    const isRetry = (el) => /^Retry\\b/.test((el.innerText || "").trim()) || /^Retry\\b/.test((el.getAttribute("aria-label") || "").trim());
    const retries = (root) => [...root.querySelectorAll('button, [role="button"]')].filter(isRetry).length;
    const turns = [...document.querySelectorAll('[aria-label="Conversation turns"] > li')];
    let card = turns.find((li) => (li.innerText || "").includes(body));
    let foundBy = card ? "conversation turn" : "";
    if (!card) {
      const all = [...document.querySelectorAll('li, article, [role="listitem"]')].filter((el) => (el.innerText || "").includes(body));
      card = all[all.length - 1];
      foundBy = card ? "element holding the body" : "";
    }
    if (card) card.setAttribute("data-srd-card", "1");
    return {
      url: location.href,
      title: document.title,
      turns: turns.length,
      found: Boolean(card),
      found_by: foundBy,
      card: card ? card.innerText : null,
      card_retry: card ? retries(card) : null,
      page_retry: retries(document),
      page: document.body ? document.body.innerText : null,
    };
  })()`;
}

/** Opens the issue's conversation as the person, waits for the message's card, and saves its text
 *  and a screenshot under `dir` as `<step>.*`. */
async function capturePage(dir: string, step: string, key: string, body: string): Promise<any> {
  const at = utc();
  const url = `${dispatchUrl}/issues/${encodeURIComponent(key)}/conversation?conversation=today`;
  const result: Record<string, any> = { at, url, found: UNKNOWN, card: UNKNOWN, card_retry: UNKNOWN, page_retry: UNKNOWN };
  const open = await openBrowser();
  if (!open) {
    result.error = "no browser";
    return result;
  }
  const { cdp } = open;
  let targetId = "";
  try {
    targetId = (await cdp.send("Target.createTarget", { url: "about:blank" })).targetId;
    const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
    const call = (method: string, params: Record<string, unknown> = {}, timeoutMs = 30_000) => cdp.send(method, params, sessionId, timeoutMs);
    await call("Network.enable");
    await call("Network.setExtraHTTPHeaders", { headers: { "X-Dispatch-User": person } });
    await call("Page.enable");
    await call("Emulation.setDeviceMetricsOverride", { width: 1400, height: 1100, deviceScaleFactor: 1, mobile: false });
    const keys = [`dispatch.conversation.page:${person}`, `dispatch.conversation.page:${person.split("@")[0]}`];
    await call("Page.addScriptToEvaluateOnNewDocument", {
      source: `try { for (const key of ${JSON.stringify(keys)}) localStorage.setItem(key, "today"); } catch (error) {}`,
    });
    await call("Page.navigate", { url }, 60_000);
    const end = Date.now() + 60_000;
    let seen: any;
    while (Date.now() < end) {
      await sleep(1_000);
      try {
        const evaluated = await call("Runtime.evaluate", { expression: cardExpression(body), returnByValue: true });
        seen = evaluated?.result?.value;
      } catch (error) {
        result.evaluate_error = String(error);
      }
      if (seen?.found && stateMarker.test(String(seen.card ?? ""))) break;
    }
    if (seen) {
      result.url = seen.url;
      result.title = seen.title;
      result.turns = seen.turns;
      result.found = seen.found;
      result.found_by = seen.found_by;
      result.card = seen.card ?? UNKNOWN;
      result.card_retry = seen.found ? seen.card_retry : UNKNOWN;
      result.page_retry = seen.page_retry;
      result.state_marker_seen = seen.found ? stateMarker.test(String(seen.card ?? "")) : false;
      writeFileSync(join(dir, `${step}.card.txt`), `${seen.card ?? `${UNKNOWN}: no card holds the message body`}\n`);
      writeFileSync(join(dir, `${step}.page.txt`), `${seen.page ?? UNKNOWN}\n`);
    }
    if (seen?.found) {
      await call("Runtime.evaluate", { expression: `document.querySelector('[data-srd-card="1"]')?.scrollIntoView({block: "center"})` });
      await sleep(700);
    }
    const shot = await call("Page.captureScreenshot", { format: "png" }, 60_000);
    const png = join(dir, `${step}.png`);
    writeFileSync(png, Buffer.from(shot.data, "base64"));
    result.screenshot = png;
  } catch (error) {
    result.error = String(error);
    log(`the page of ${key} (${step}) could not be read: ${error}`);
  } finally {
    if (targetId) await cdp.send("Target.closeTarget", { targetId }).catch(() => {});
  }
  result.read_at = utc();
  return result;
}

function contains(page: any, text: string): any {
  if (page.found !== true || typeof page.card !== "string") return UNKNOWN;
  return page.card.includes(text);
}

// --- texts (the treatment's at 5d341b57; the control's at 68f8fba5) -----------------------------

const queuedText = (role: string) =>
  `Queued for role:${role}. No live session is its holder. The listener defers the message for its next holder, for one hour.`;
const controlKeptText = (role: string) =>
  `Kept for role:${role}: the role's next session gets it if one takes the role within one hour`;
const sentText = (session: string) => `Sent to ${session} (Aside)`;
const failedError = (role: string) =>
  `The listener deferred the message for one hour, and no live session was the holder of role:${role} in that time.`;

// --- one case's message ----------------------------------------------------------------------------

type Case = {
  name: string;
  dir: string;
  record: Record<string, any>;
  key: string;
  role: string;
  body: string;
  marker: string;
  id: string;
  createdMs: number;
};

async function createCase(name: string): Promise<Case | undefined> {
  const dir = join(out, name);
  mkdirSync(dir, { recursive: true });
  const record: Record<string, any> = { issue: UNKNOWN, role: UNKNOWN, message_id: UNKNOWN, readings: {}, pages: {} };
  summary.cases[name] = record;
  const issue = await asPerson("POST", "/api/v2/issues", { project, title: `stopped-role drive ${name} ${runId}` });
  record.issue_answer = answerOf(issue);
  const key = typeof issue.json?.key === "string" ? issue.json.key : "";
  if (!key) {
    log(`${name}: the issue create answered ${issue.status} ${issue.text.slice(0, 300)} ${issue.error ?? ""}`);
    expectLine(name, "create", "issue", "201 with a key", issue.status || UNKNOWN, utc());
    return undefined;
  }
  const role = `legion-${projectToken(project)}-${key.toLowerCase()}-planner`;
  const marker = `srd-${runId}-${name === "delivered" ? "case-d" : "case-f"}`;
  const body = `${marker} a note for the planner role; do not reply.`;
  record.issue = key;
  record.role = role;
  record.body = body;
  const roleRead = await atListener("GET", `/v1/roles/${encodeURIComponent(role)}`);
  record.role_before = { at: utc(), ...answerOf(roleRead) };
  expectLine(name, "create", `GET /v1/roles/${role}`, "404 with answering true", { status: roleRead.status || UNKNOWN, answering: roleRead.json?.answering ?? UNKNOWN }, record.role_before.at);
  const createdMs = Date.now();
  const message = await asPerson("POST", `/api/v1/issues/${encodeURIComponent(key)}/messages`, { body, target: `role:${role}`, delivery: "aside" });
  record.message_answer = { at: utc(), ...answerOf(message) };
  writeJson(join(dir, "create.answer.json"), record.message_answer);
  const id = String(message.json?.id ?? "");
  if (!uuidPattern.test(id)) {
    log(`${name}: the message create answered ${message.status} ${message.text.slice(0, 300)} ${message.error ?? ""}`);
    expectLine(name, "create", "message", "201 with an id", message.status || UNKNOWN, record.message_answer.at);
    return undefined;
  }
  record.message_id = id;
  log(`${name}: issue ${key}, role ${role}, message ${id}`);
  saveSummary();
  const settleEnd = Date.now() + 120_000;
  for (;;) {
    const state = field(lastRow(await attemptRows(id)), "state");
    if ((state !== "pending" && state !== UNKNOWN) || Date.now() > settleEnd) break;
    await sleep(1_000);
  }
  return { name, dir, record, key, role, body, marker, id, createdMs };
}

/** Reads the rows and the page of a case at one step and saves them. */
async function readStep(c: Case, step: string): Promise<{ read: any; page: any }> {
  const read = await reading(c.id);
  c.record.readings[step] = read;
  writeJson(join(c.dir, `${step}.reading.json`), read);
  const page = await capturePage(c.dir, step, c.key, c.body);
  c.record.pages[step] = page;
  writeJson(join(c.dir, `${step}.page.json`), { ...page, card: page.card });
  saveSummary();
  log(`${c.name}/${step}: card ${page.found === true ? JSON.stringify(String(page.card).replace(/\s+/g, " ").slice(0, 400)) : UNKNOWN}`);
  return { read, page };
}

function keptLines(c: Case, step: string, read: any, page: any): void {
  const row = lastRow(read.rows);
  expectLine(c.name, step, "attempts", "1", Array.isArray(read.rows) ? read.rows.length : UNKNOWN, read.at);
  expectLine(c.name, step, "attempt state", "queued", field(row, "state"), read.at);
  expectLine(c.name, step, "attempt session_id", '"" (no session)', field(row, "session_id"), read.at);
  expectLine(c.name, step, "attempt error", "null or empty", field(row, "error"), read.at);
  expectLine(c.name, step, "attempt deferred_by", '"listener" (control: column absent)', field(row, "deferred_by"), read.at);
  observedLine(c.name, step, "delivery receipt events (message.delivery or comment.delivery)", read.delivery_events, read.at);
  expectLine(c.name, step, "card holds the treatment's queued text", `true: ${JSON.stringify(queuedText(c.role))}`, contains(page, queuedText(c.role)), page.at);
  expectLine(c.name, step, "card holds the control's kept text", `false (control: true: ${JSON.stringify(controlKeptText(c.role))})`, contains(page, controlKeptText(c.role)), page.at);
  expectLine(c.name, step, "Retry buttons in the card", "0", page.card_retry, page.at);
}

// --- the delivered case ------------------------------------------------------------------------------

async function delivered(): Promise<void> {
  const c = await createCase("delivered");
  if (!c) return;
  const kept = await readStep(c, "kept");
  keptLines(c, "kept", kept.read, kept.page);
  const eventsBefore = kept.read.delivery_events;

  const session = `srd-holder-${runId}`;
  c.record.session = session;
  const frames: any[] = [];
  const client = await ensureNats();
  if (client) {
    client.subscribe(`notifications.envoy.deliver.${session}`, (message) => {
      const probe = message.headers["envoy-probe"] === "1";
      const frame = {
        at: utc(),
        subject: message.subject,
        probe,
        reply: Boolean(message.reply),
        headers: message.headers,
        text: message.data.toString("utf8"),
      };
      frames.push(frame);
      if (!message.reply) return;
      if (probe) {
        client.publish(message.reply, "done");
        return;
      }
      client.publish(message.reply, "received");
      client.publish(message.reply, "done");
    });
    await client.flush().catch((error) => log(`NATS flush: ${error}`));
  } else log("delivered: no NATS connection; the session receives no frames");

  const registration = await atListener("POST", "/v1/interests/subscribe", {
    session_id: session,
    dir: `/tmp/stopped-role-drive/${session}`,
    topics: [],
    title: session,
    capabilities: ["steer", "aside", "btw"],
    self_subscribed: true,
    delivery: { consumer: true, epoch: `srd-${process.pid}` },
  });
  c.record.registration = { at: utc(), ...answerOf(registration) };
  expectLine("delivered", "claim", "registration delivery.mode", '"consumer"', registration.json?.delivery?.mode ?? (registration.status ? `status ${registration.status}` : UNKNOWN), c.record.registration.at);

  const claimedMs = Date.now();
  const claim = await atListener("POST", "/v1/roles/set", { role: c.role, session_id: session });
  c.record.claim = { at: utc(), ...answerOf(claim) };
  expectLine("delivered", "claim", "POST /v1/roles/set", "2xx", claim.status || UNKNOWN, c.record.claim.at);
  const holder = await atListener("GET", `/v1/roles/${encodeURIComponent(c.role)}`);
  c.record.role_after_claim = { at: utc(), ...answerOf(holder) };
  observedLine("delivered", "claim", `GET /v1/roles/${c.role}`, { status: holder.status || UNKNOWN, body: holder.json ?? holder.text }, c.record.role_after_claim.at);

  // Wait for the forward: the treatment's row in kept_delivery_forwards, or else the listener's
  // word that it forwarded (its notice, the stored copy, a relayed frame, or its log) and 30 s
  // more so a Dispatch that reads notices gets one read; then 5 s. At most 300 s after the claim.
  const pollLog = join(c.dir, "poll.log");
  const deadline = claimedMs + 300_000;
  let evidenceMs = 0;
  let stopReason = "300 s after the claim passed";
  let lastState = "";
  for (;;) {
    const rows = await forwardRows(c.id);
    const state = field(lastRow(await attemptRows(c.id)), "state");
    const notice = await lastOn(`notifications.envoy.kept.forwarded.${c.role}`);
    const stored = await lastOn(`notifications.agent.${session}`);
    const storedHolds = stored !== UNKNOWN && stored.found === true && JSON.stringify(stored.body).includes(c.marker);
    const relayed = frames.filter((frame) => !frame.probe && String(frame.text).includes(c.marker)).length;
    const logged = linesOf(listenerLog, (line) => line.includes(c.role) && /role forwarded|reached the role's holder/.test(line));
    const loggedCount = logged === UNKNOWN ? 0 : logged.length;
    const evidence = found(notice) === true || storedHolds || relayed > 0 || loggedCount > 0;
    const line = `${utc()} state ${show(state)} forwards ${Array.isArray(rows) ? rows.length : show(rows)} notice ${show(found(notice))} stored ${storedHolds} relayed ${relayed} logged ${loggedCount}`;
    try {
      appendFileSync(pollLog, `${line}\n`);
    } catch {
      // the poll log is a convenience
    }
    if (String(state) !== lastState) {
      log(`delivered: attempt state ${show(state)}`);
      lastState = String(state);
    }
    if (Array.isArray(rows) && rows.length > 0) {
      stopReason = "a kept_delivery_forwards row exists";
      break;
    }
    if (evidence && !evidenceMs) {
      evidenceMs = Date.now();
      log(`delivered: the listener shows the forward (notice ${show(found(notice))}, stored copy ${storedHolds}, relayed frames ${relayed}, log lines ${loggedCount})`);
    }
    if (schema.forwards !== true && evidenceMs && Date.now() - evidenceMs >= 30_000) {
      stopReason = "the listener's forward evidence exists and 30 s passed (no kept_delivery_forwards table)";
      break;
    }
    if (Date.now() > deadline) break;
    await sleep(3_000);
  }
  await sleep(5_000);
  c.record.wait = { stopped_at: utc(), reason: stopReason, seconds_after_claim: Math.round((Date.now() - claimedMs) / 1000) };
  log(`delivered: stopped waiting: ${stopReason}`);

  const notice = await lastOn(`notifications.envoy.kept.forwarded.${c.role}`);
  const stored = await lastOn(`notifications.agent.${session}`);
  const subjects = await keptSubjects();
  c.record.notices = { at: utc(), forwarded: notice, stored_copy: stored, kept_subjects: subjects };
  writeJson(join(c.dir, "notices.json"), c.record.notices);
  c.record.frames = frames;
  writeJson(join(c.dir, "frames.json"), frames);
  saveLines(join(c.dir, "listener-role-lines.log"), linesOf(listenerLog, (line) => line.includes(c.role) || line.includes(session)));
  saveLines(join(c.dir, "dispatch-lines.log"), linesOf(dispatchLog, (line) => line.includes(c.id) || line.includes(c.role)));

  const after = await readStep(c, "forwarded");
  const row = lastRow(after.read.rows);
  const at = after.read.at;
  observedLine("delivered", "forwarded", "stop reason", stopReason, c.record.wait.stopped_at);
  expectLine("delivered", "forwarded", "attempts", "1", Array.isArray(after.read.rows) ? after.read.rows.length : UNKNOWN, at);
  expectLine("delivered", "forwarded", "attempt state", '"sent" (control: "queued")', field(row, "state"), at);
  expectLine("delivered", "forwarded", "attempt session_id", `${JSON.stringify(session)} (control: "")`, field(row, "session_id"), at);
  expectLine("delivered", "forwarded", "attempt error", "null or empty", field(row, "error"), at);
  expectLine(
    "delivered",
    "forwarded",
    "delivery receipt events (message.delivery or comment.delivery)",
    typeof eventsBefore === "number" ? `${eventsBefore + 1} (one more than the kept step's ${eventsBefore}; control: ${eventsBefore})` : "one more than the kept step",
    after.read.delivery_events,
    at
  );
  const forwards = after.read.kept_delivery_forwards;
  expectLine(
    "delivered",
    "forwarded",
    "kept_delivery_forwards rows",
    `1 row naming ${JSON.stringify(session)} (control: table absent)`,
    Array.isArray(forwards) ? forwards.map((each: any) => ({ role: each.role, session_id: each.session_id, post_kind: each.post_kind, recorded_at: each.recorded_at })) : forwards,
    at
  );
  expectLine("delivered", "forwarded", "listener's forward notice on NATS", "true (a control listener sends none)", found(notice), c.record.notices.at);
  expectLine(
    "delivered",
    "forwarded",
    "stored copy for the session holds the body",
    "true",
    stored === UNKNOWN ? UNKNOWN : stored.found === true && JSON.stringify(stored.body).includes(c.marker),
    c.record.notices.at
  );
  expectLine("delivered", "forwarded", "frames relayed to the session carrying the body", ">= 1", frames.filter((frame) => !frame.probe && String(frame.text).includes(c.marker)).length, c.record.notices.at);
  expectLine("delivered", "forwarded", "card holds the sent text", `true: ${JSON.stringify(sentText(session))} (control: false)`, contains(after.page, sentText(session)), after.page.at);
  expectLine("delivered", "forwarded", "card holds \"Sent to\"", "true (control: false)", contains(after.page, "Sent to"), after.page.at);
  expectLine("delivered", "forwarded", "card names the holder", "true (control: false)", contains(after.page, session), after.page.at);
  expectLine("delivered", "forwarded", "card holds the control's kept text", `false (control: true)`, contains(after.page, controlKeptText(c.role)), after.page.at);
  expectLine("delivered", "forwarded", "Retry buttons in the card", "0", after.page.card_retry, after.page.at);
}

// --- the failed case ---------------------------------------------------------------------------------

async function failedCreate(): Promise<Case | undefined> {
  const c = await createCase("failed");
  if (!c) return undefined;
  const kept = await readStep(c, "kept");
  keptLines(c, "kept", kept.read, kept.page);
  return c;
}

async function failedFinish(c: Case): Promise<void> {
  const deadline = c.createdMs + (3600 + failedMarginS) * 1000;
  log(`failed: waiting for the listener's one-hour keep of ${c.role} to end, at most ${3600 + failedMarginS} s after the create`);
  let lastState = "";
  let lastNote = Date.now();
  let reason = `${3600 + failedMarginS} s after the create passed`;
  for (;;) {
    const state = field(lastRow(await attemptRows(c.id)), "state");
    if (String(state) !== lastState) {
      log(`failed: attempt state ${show(state)}`);
      lastState = String(state);
    }
    if (state !== UNKNOWN && state !== "queued" && state !== "pending") {
      reason = `the attempt became ${JSON.stringify(state)}`;
      break;
    }
    if (Date.now() > deadline) break;
    if (Date.now() - lastNote > 300_000) {
      log(`failed: still ${show(state)}, ${Math.round((Date.now() - c.createdMs) / 1000)} s after the create`);
      lastNote = Date.now();
    }
    await sleep(20_000);
  }
  c.record.wait = { stopped_at: utc(), reason, seconds_after_create: Math.round((Date.now() - c.createdMs) / 1000) };
  log(`failed: stopped waiting: ${reason}`);
  const expired = await lastOn(`notifications.envoy.kept.expired.${c.role}`);
  const subjects = await keptSubjects();
  c.record.notices = { at: utc(), expired, kept_subjects: subjects };
  writeJson(join(c.dir, "notices.json"), c.record.notices);
  saveLines(join(c.dir, "listener-role-lines.log"), linesOf(listenerLog, (line) => line.includes(c.role)));
  saveLines(join(c.dir, "dispatch-lines.log"), linesOf(dispatchLog, (line) => line.includes(c.id) || line.includes(c.role)));

  const after = await readStep(c, "ended");
  const row = lastRow(after.read.rows);
  const at = after.read.at;
  observedLine("failed", "ended", "wait", c.record.wait, c.record.wait.stopped_at);
  expectLine("failed", "ended", "attempts", "1", Array.isArray(after.read.rows) ? after.read.rows.length : UNKNOWN, at);
  expectLine("failed", "ended", "attempt state", '"failed" (control: observed only)', field(row, "state"), at);
  expectLine("failed", "ended", "attempt error", `${JSON.stringify(failedError(c.role))} (control: observed only)`, field(row, "error"), at);
  expectLine("failed", "ended", "attempt session_id", '""', field(row, "session_id"), at);
  observedLine("failed", "ended", "delivery receipt events (message.delivery or comment.delivery)", after.read.delivery_events, at);
  const expiries = after.read.kept_delivery_expiries;
  expectLine(
    "failed",
    "ended",
    "kept_delivery_expiries rows",
    ">= 1 row for the message (table absent: n/a)",
    Array.isArray(expiries) ? expiries.map((each: any) => ({ role: each.role, post_kind: each.post_kind, recorded_at: each.recorded_at })) : expiries,
    at
  );
  expectLine("failed", "ended", "listener's expiry notice on NATS", "true", found(expired), c.record.notices.at);
  expectLine("failed", "ended", "card holds the error text", "true (control: observed only)", contains(after.page, failedError(c.role)), after.page.at);
  expectLine("failed", "ended", "card holds \"Failed\"", "true (control: observed only)", contains(after.page, "Failed"), after.page.at);
  expectLine("failed", "ended", "Retry buttons in the card", "1 (control: observed only)", after.page.card_retry, after.page.at);
  expectLine("failed", "ended", "Retry buttons on the page", ">= 1 (control: observed only)", after.page.page_retry, after.page.at);
}

// --- the run -------------------------------------------------------------------------------------------

let exitCode = 0;
try {
  writeJson(join(out, "agent-system.json"), system);
  await setUpIdentity();
  await makeProjectAnswer();
  await readSchema();
  if (!(await ensureNats())) log("no NATS connection: notices and frames read UNKNOWN");
  const failedCase = cases.includes("failed") ? await failedCreate() : undefined;
  if (cases.includes("delivered")) await delivered();
  if (failedCase) await failedFinish(failedCase);
  const deliveredRecord = summary.cases.delivered;
  if (deliveredRecord && uuidPattern.test(String(deliveredRecord.message_id))) {
    const final = await reading(deliveredRecord.message_id);
    deliveredRecord.readings.final = final;
    writeJson(join(out, "delivered", "final.reading.json"), final);
    observedLine("delivered", "final", "attempt rows at the end of the run", final.rows, final.at);
  }
} catch (error) {
  log(`the drive stopped on an error: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}`);
  summary.error = String(error);
  exitCode = 1;
}
for (const [name, file] of [["listener", listenerLog], ["dispatch", dispatchLog]] as const) {
  try {
    if (file) copyFileSync(file, join(out, `${name}.log`));
  } catch (error) {
    log(`could not copy the ${name} log: ${error}`);
  }
}
summary.finished_at = utc();
saveSummary();
log(`stopped-role drive ${runId} done; started ${started}, finished ${summary.finished_at}; see ${join(out, "summary.json")}`);
ending = true;
nats?.close();
await closeBrowser();
await stopOwned();
process.exit(exitCode);
