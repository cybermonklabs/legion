import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";

// The reader and judge of the live check of a message too large to relay that
// scripts/e2e/relay-too-large-sessions.sh drives against a real Oh My Pi session and a real Claude
// Code session, and the check of that reading against real captures of every output it reads
// (scripts/e2e/testdata/relay-too-large/).
//
//   bun scripts/e2e/lib/relay-too-large-parser.ts --check-fixtures <dir>
//   bun scripts/e2e/lib/relay-too-large-parser.ts --judge <run-dir>
//
// --check-fixtures reads the fixtures of every row of FIXTURE_ROWS, each of which must be in <dir>
// with its source and, for each of EXPECTED_KEYS, its expected value in <dir>/manifest.json. The
// head's fixtures must read as manifest.json expects and pass every criterion below. The
// baseline's must read as manifest.json expects and fail those criteria for the reasons main's
// code gives them: no notice, its silent-acknowledgement WARN line (one after step 1, then 1 + k),
// and a 200 for the band probe. Then each of MUTATIONS, a copy of the fixtures with one fault,
// must fail with its own diagnostic. Exit 0 when all of that holds, 1 when any of it does not.
//
// --judge reads a run directory the driver wrote, its manifest.json and the raw outputs beside it,
// holds both sessions to every criterion below (judgeRun), writes <run-dir>/verdict.json
// ({pass, failures, summary}) and exits 0 on a pass, 1 on a fail. Exit 2 for a wrong command line.
//
// Each reader below takes one external format, and these are all the formats this file reads:
// the harness's serve banner, a held-port.py port file, natsd's log, a curl -D header block and
// its JSON body, natscli's publish output, `nats consumer info --json`, `nats stream get --json`,
// GET /v1/sessions, natsd's /varz, the three /healthz bodies, both clients' transcripts and
// listener shared's log, each with its fixture. A reader throws a ParseError naming the fault.

/** The first words of the summary of every notice of a message too large to relay. */
export const NOTICE_SUMMARY = "a message too large to deliver:";

/** Listener shared's WARN line for each notice it sends in place of such a message. */
export const NOTICE_WARN =
  "session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message";

/** Main's WARN line for the same message, which it acknowledges with no notice. */
export const LEGACY_WARN =
  "session relay acknowledged a message too large to relay; the session does not receive it";

/** The words the harness's serving line ends with, after its timestamp. */
const SERVING = "] serving; this run publishes nothing and judges nothing until it is stopped";

const MANIFEST = "manifest.json";
const FIXTURE_SCHEMA = "relay-too-large-fixtures/1";
const RUN_SCHEMA = "relay-too-large-capture/1";

export type Label = "pi" | "cc";
const LABELS: readonly Label[] = ["pi", "cc"];

/** A fault in what a reader was given: why it is not the reader's format. */
class ParseError extends Error {}

function fault(message: string): never {
  throw new ParseError(message);
}

function reasonOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function parseJson(text: string, what: string): unknown {
  try {
    return JSON.parse(text);
  } catch (error) {
    throw new ParseError(`${what} is not JSON: ${reasonOf(error)}`);
  }
}

function asObject(value: unknown): Record<string, unknown> | null {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

function objectOf(value: unknown, what: string): Record<string, unknown> {
  const object = asObject(value);
  if (object === null) fault(`${what} is not a JSON object`);
  return object;
}

function textOf(record: Record<string, unknown>, key: string, what: string): string {
  const value = record[key];
  if (typeof value !== "string" || value === "") fault(`${what} has no ${key}`);
  return value;
}

function countOf(record: Record<string, unknown>, key: string, what: string): number {
  const value = record[key];
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    fault(`${what} has no ${key} that is a count`);
  }
  return value;
}

function flagOf(record: Record<string, unknown>, key: string, what: string): boolean {
  const value = record[key];
  if (typeof value !== "boolean") fault(`${what} has no ${key} that is true or false`);
  return value;
}

type Path = readonly (string | number)[];

/** The value at PATH of a parsed JSON document, or undefined where there is none. */
function at(root: unknown, path: Path): unknown {
  let node: unknown = root;
  for (const key of path) {
    if (typeof key === "number") {
      node = Array.isArray(node) ? node[key] : undefined;
    } else {
      node = asObject(node)?.[key];
    }
  }
  return node;
}

/** TEXT's newline-ended lines: a last line with no newline, which its writer may be partway
 *  through, is none of them. */
function endedLines(text: string): string[] {
  const lines = text.split("\n");
  lines.pop();
  return lines;
}

/** The JSON object of each newline-ended line of TEXT, a JSON lines file. */
function jsonRecords(text: string, what: string): Record<string, unknown>[] {
  return endedLines(text).map((line, index) => {
    const where = `line ${index + 1} of ${what}`;
    return objectOf(parseJson(line, where), where);
  });
}

// ---- the serve banner ---------------------------------------------------------------------------

/** What envoy-session-delivery.sh --serve prints of its run between `== serve` and its serving
 *  line, field by field. */
export interface ServeBanner {
  dispatchUrl: string;
  piSession: string;
  piTranscript: string;
  ccSession: string;
  ccConfigDir: string;
  ccTranscript: string;
  evidenceDir: string;
  harnessPid: number;
}

/** The harness's own label of each banner line it prints (its printf text). */
const BANNER = {
  dispatch: "Dispatch             ",
  pi: "Oh My Pi session     ",
  cc: "Claude Code session  ",
  config: "  CLAUDE_CONFIG_DIR  ",
  evidence: "evidence             ",
  pid: "restart Claude Code  kill -USR1 ",
  transcript: "  transcript         ",
} as const;

/** The lines between the one `== serve` line of TEXT and the serving line after it. */
function bannerBlock(text: string): string[] {
  const lines = text.split("\n");
  const starts = lines.filter((line) => line === "== serve").length;
  if (starts !== 1) fault(`the serve output holds ${starts} lines '== serve', not one`);
  const start = lines.indexOf("== serve");
  const end = lines.findIndex((line, index) => index > start && line.includes(SERVING));
  if (end < 0) fault("the serve output has no serving line after its '== serve' line");
  return lines.slice(start + 1, end);
}

/** The rest of the one line of BLOCK that starts with LABEL. */
function bannerField(block: string[], label: string): string {
  const values: string[] = [];
  for (const line of block) {
    if (line.startsWith(label)) values.push(line.slice(label.length));
  }
  const name = label.trim();
  const count = values.length;
  if (count !== 1) fault(`the serve banner holds ${count} lines starting '${name}', not one`);
  if (values[0] === "") fault(`the serve banner's '${name}' line is empty`);
  return values[0];
}

/** The rest of the one LABEL line that comes right after a line that starts with BEFORE. */
function bannerAfter(block: string[], before: string, label: string): string {
  const values: string[] = [];
  for (let index = 1; index < block.length; index++) {
    if (block[index - 1].startsWith(before) && block[index].startsWith(label)) {
      values.push(block[index].slice(label.length));
    }
  }
  if (values.length !== 1 || values[0] === "") {
    const [name, after] = [label.trim(), before.trim()];
    fault(`the serve banner has no single '${name}' line right after its '${after}' line`);
  }
  return values[0];
}

export function parseServeBanner(text: string): ServeBanner {
  const block = bannerBlock(text);
  const dispatchUrl = bannerField(block, BANNER.dispatch);
  const piSession = bannerField(block, BANNER.pi);
  const ccSession = bannerField(block, BANNER.cc);
  const ccConfigDir = bannerField(block, BANNER.config);
  const evidenceDir = bannerField(block, BANNER.evidence);
  const pid = bannerField(block, BANNER.pid);
  const transcripts = block.filter((line) => line.startsWith(BANNER.transcript)).length;
  if (transcripts !== 2) fault(`the serve banner holds ${transcripts} transcript lines, not two`);
  bannerAfter(block, BANNER.cc, BANNER.config);
  const piTranscript = bannerAfter(block, BANNER.pi, BANNER.transcript);
  const ccTranscript = bannerAfter(block, BANNER.config, BANNER.transcript);
  if (!/^[1-9][0-9]*$/.test(pid)) fault(`the serve banner's harness pid '${pid}' is no process id`);
  return {
    dispatchUrl,
    piSession,
    piTranscript,
    ccSession,
    ccConfigDir,
    ccTranscript,
    evidenceDir,
    harnessPid: Number(pid),
  };
}

// ---- port files and natsd's log -----------------------------------------------------------------

/** VALUE as a port in 1..65535 written in decimal digits alone. */
function portOf(value: string, what: string): number {
  if (!/^[1-9][0-9]{0,4}$/.test(value)) {
    fault(`${what} holds '${value}', not one decimal port in 1..65535`);
  }
  const port = Number(value);
  if (port > 65535) fault(`${what} holds ${port}, past 65535`);
  return port;
}

/** A held-port.py port file: one decimal port in 1..65535 on one newline-ended line. */
export function parsePortFile(text: string | undefined): number {
  if (text === undefined) fault("the port file is missing");
  if (text === "") fault("the port file is empty");
  if (!text.endsWith("\n")) fault(`the port file '${text}' does not end its line`);
  const lines = text.slice(0, -1).split("\n");
  if (lines.length !== 1) fault(`the port file holds ${lines.length} lines, not one`);
  return portOf(lines[0], "the port file");
}

export interface NatsdPorts {
  clientPort: number;
  monitorPort: number;
}

/** The lines natsd logs its two ports with, as lib/rig.sh's report_port reads them. */
const NATSD_CLIENT = /Listening for client connections on \S*:([0-9]+)/;
const NATSD_MONITOR = /Starting http monitor on \S*:([0-9]+)/;

function reportedPort(log: string, pattern: RegExp, what: string): number {
  const found = pattern.exec(log);
  if (found === null) fault(`natsd's log reports no ${what} port (${pattern.source})`);
  return portOf(found[1], `natsd's ${what} port line`);
}

export function parseNatsdLog(text: string): NatsdPorts {
  return {
    clientPort: reportedPort(text, NATSD_CLIENT, "client"),
    monitorPort: reportedPort(text, NATSD_MONITOR, "monitor"),
  };
}

// ---- HTTP answers -------------------------------------------------------------------------------

/** A 413's refusal: the physical size the head names (with the message's headers), the relay
 *  frame it names, main's envelope-only size, or other words. */
export type Refusal =
  | { kind: "physical"; bytes: number; maxPayload: number }
  | { kind: "relay"; bytes: number; frame: number; maxPayload: number }
  | { kind: "envelope"; bytes: number; maxPayload: number }
  | { kind: "other"; text: string };

export interface HttpAnswer {
  status: number;
  body: Record<string, unknown>;
  refusal: Refusal | null;
}

const STATUS_LINE = /^HTTP\/[0-9](?:\.[0-9])? ([1-5][0-9]{2})(?: .*)?$/;
const RELAY_REFUSAL =
  /^too large to publish whole: a message of ([0-9]+) bytes, which reaches a session in a relay frame of ([0-9]+) bytes with the relay's headers, against the server's max payload of ([0-9]+) bytes$/;
const PHYSICAL_REFUSAL =
  /^too large to publish whole: a message of ([0-9]+) bytes, its headers included, against the server's max payload of ([0-9]+) bytes$/;
const ENVELOPE_REFUSAL =
  /^too large to publish whole: an envelope of ([0-9]+) bytes against the server's max payload of ([0-9]+) bytes$/;

function refusalOf(body: Record<string, unknown>): Refusal | null {
  if (!("error" in body)) return null;
  const text = body.error;
  if (typeof text !== "string") fault("the body's error is not a string");
  const relay = RELAY_REFUSAL.exec(text);
  if (relay !== null) {
    return {
      kind: "relay",
      bytes: Number(relay[1]),
      frame: Number(relay[2]),
      maxPayload: Number(relay[3]),
    };
  }
  const physical = PHYSICAL_REFUSAL.exec(text);
  if (physical !== null) {
    return { kind: "physical", bytes: Number(physical[1]), maxPayload: Number(physical[2]) };
  }
  const envelope = ENVELOPE_REFUSAL.exec(text);
  if (envelope !== null) {
    return { kind: "envelope", bytes: Number(envelope[1]), maxPayload: Number(envelope[2]) };
  }
  return { kind: "other", text };
}

/** An answer as curl kept it: its -D header block (CRLF lines ending in an empty one) and its
 *  body, a JSON object of the Content-Length the headers name, where they name one. */
export function parseHttpResponse(headersText: string, bodyText: string): HttpAnswer {
  const lines = headersText.split("\r\n");
  if (lines.length < 3 || lines[lines.length - 1] !== "" || lines[lines.length - 2] !== "") {
    fault("the response headers do not end with an empty line");
  }
  const status = STATUS_LINE.exec(lines[0]);
  if (status === null) fault(`the status line '${lines[0]}' is no HTTP status line`);
  let declared: string | null = null;
  for (const line of lines.slice(1, -2)) {
    const colon = line.indexOf(":");
    if (colon < 1) fault(`the header line '${line}' has no name`);
    if (line.slice(0, colon).toLowerCase() === "content-length") {
      declared = line.slice(colon + 1).trim();
    }
  }
  const bytes = Buffer.byteLength(bodyText);
  if (declared !== null && declared !== String(bytes)) {
    fault(`the body is ${bytes} bytes, and its Content-Length says ${declared}`);
  }
  const body = objectOf(parseJson(bodyText, "the body"), "the body");
  return { status: Number(status[1]), body, refusal: refusalOf(body) };
}

/** What the check reads of an answer: its status, its refusal, and the fields of a message the
 *  route took. */
export interface AnswerFacts {
  status: number;
  refusal: Refusal | null;
  eventId: string | null;
  recipient: string | null;
  topic: string | null;
  payloadSummary: string | null;
}

export function answerFacts(answer: HttpAnswer): AnswerFacts {
  const field = (key: string): string | null => {
    const value = answer.body[key];
    return typeof value === "string" ? value : null;
  };
  return {
    status: answer.status,
    refusal: answer.refusal,
    eventId: field("event_id"),
    recipient: field("recipient"),
    topic: field("topic"),
    payloadSummary: field("payload_summary"),
  };
}

// ---- natscli ------------------------------------------------------------------------------------

export interface StoredPublish {
  stream: string;
  seq: number;
}

const STORED = /Stored in Stream: (\S+) Sequence: (\S+)$/;

/** `nats pub --jetstream`'s acknowledgement, which natscli v0.5.2 prints on stderr: the one
 *  `Stored in Stream: <stream> Sequence: <seq>` line of its stdout and stderr. */
export function parseStoredPublish(stdout: string, stderr: string): StoredPublish {
  const found: RegExpExecArray[] = [];
  for (const line of `${stdout}\n${stderr}`.split("\n")) {
    const match = STORED.exec(line.endsWith("\r") ? line.slice(0, -1) : line);
    if (match !== null) found.push(match);
  }
  if (found.length === 0) {
    fault("natscli printed no 'Stored in Stream: <stream> Sequence: <seq>' line");
  }
  if (found.length > 1) fault(`natscli printed ${found.length} 'Stored in Stream' lines, not one`);
  const [, stream, seq] = found[0];
  if (!/^[A-Za-z0-9_-]+$/.test(stream)) fault(`natscli's stream '${stream}' is no stream name`);
  if (!/^[1-9][0-9]*$/.test(seq)) fault(`natscli's sequence '${seq}' is no stream sequence`);
  return { stream, seq: Number(seq) };
}

export interface ConsumerInfo {
  name: string;
  stream: string;
  ackFloorStreamSeq: number;
  deliveredStreamSeq: number;
  numPending: number;
  numAckPending: number;
}

/** `nats consumer info <stream> <consumer> --json`. */
export function parseConsumerInfo(text: string): ConsumerInfo {
  const what = "the consumer info";
  const info = objectOf(parseJson(text, what), what);
  const floor = objectOf(info.ack_floor, `${what}'s ack_floor`);
  const delivered = objectOf(info.delivered, `${what}'s delivered`);
  return {
    name: textOf(info, "name", what),
    stream: textOf(info, "stream_name", what),
    ackFloorStreamSeq: countOf(floor, "stream_seq", `${what}'s ack_floor`),
    deliveredStreamSeq: countOf(delivered, "stream_seq", `${what}'s delivered`),
    numPending: countOf(info, "num_pending", what),
    numAckPending: countOf(info, "num_ack_pending", what),
  };
}

export interface StoredMessage {
  subject: string;
  seq: number;
  dataBytes: number;
  natsMsgId: string | null;
  eventId: string;
  topic: string;
  payloadSummary: string;
}

const BASE64 = /^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$/;

function base64Of(value: unknown, what: string): Buffer {
  if (typeof value !== "string" || !BASE64.test(value)) fault(`${what} is not base64`);
  return Buffer.from(value, "base64");
}

/** The value of the one NAME header of a NATS header block, or null where it holds none. */
function natsHeader(block: string, name: string): string | null {
  const lines = block.split("\r\n");
  if (!lines[0].startsWith("NATS/1.0")) fault("the stored message's hdrs do not start NATS/1.0");
  const values = lines.filter((line) => line.startsWith(`${name}: `));
  if (values.length > 1) fault(`the stored message's hdrs hold ${values.length} ${name} headers`);
  return values.length === 0 ? null : values[0].slice(name.length + 2);
}

/** `nats stream get <stream> --last-for <subject> --json`: the stored envelope, read from its
 *  base64 data, and the Nats-Msg-Id of its base64 headers. */
export function parseStreamGet(text: string): StoredMessage {
  const what = "the stored message";
  const message = objectOf(parseJson(text, what), what);
  const data = base64Of(message.data, `${what}'s data`);
  const hdrs = message.hdrs === undefined ? null : base64Of(message.hdrs, `${what}'s hdrs`);
  const where = `${what}'s data`;
  const envelope = objectOf(parseJson(data.toString("utf8"), where), where);
  return {
    subject: textOf(message, "subject", what),
    seq: countOf(message, "seq", what),
    dataBytes: data.length,
    natsMsgId: hdrs === null ? null : natsHeader(hdrs.toString("utf8"), "Nats-Msg-Id"),
    eventId: textOf(envelope, "event_id", where),
    topic: textOf(envelope, "topic", where),
    payloadSummary: textOf(envelope, "payload_summary", where),
  };
}

// ---- the listener's, Dispatch's and natsd's own answers -----------------------------------------

export interface SessionRow {
  sessionId: string;
  delivery: string | null;
}

/** GET /v1/sessions: each row's session_id and delivery. */
export function parseSessions(text: string): SessionRow[] {
  const rows = parseJson(text, "GET /v1/sessions");
  if (!Array.isArray(rows)) fault("GET /v1/sessions is not a JSON array");
  return rows.map((value: unknown, index) => {
    const what = `GET /v1/sessions row ${index}`;
    const row = objectOf(value, what);
    return {
      sessionId: textOf(row, "session_id", what),
      delivery: typeof row.delivery === "string" ? row.delivery : null,
    };
  });
}

export interface NatsdVarz {
  maxPayload: number;
  port: number;
}

export function parseNatsdVarz(text: string): NatsdVarz {
  const what = "natsd's /varz";
  const varz = objectOf(parseJson(text, what), what);
  return { maxPayload: countOf(varz, "max_payload", what), port: countOf(varz, "port", what) };
}

export type HealthzKind = "listener" | "dispatch" | "natsd";

export type Healthz =
  | { kind: "listener"; status: string }
  | { kind: "dispatch"; ok: boolean; nats: boolean }
  | { kind: "natsd"; status: string };

/** The /healthz body of listener shared, Dispatch or natsd: the fields the harness waits on. */
export function parseHealthz(kind: HealthzKind, text: string): Healthz {
  const what = `the ${kind} /healthz body`;
  const body = objectOf(parseJson(text, what), what);
  switch (kind) {
    case "listener":
      return { kind, status: textOf(body, "status", what) };
    case "natsd":
      return { kind, status: textOf(body, "status", what) };
    case "dispatch":
      return { kind, ok: flagOf(body, "ok", what), nats: flagOf(body, "nats", what) };
  }
}

export function healthzHealthy(health: Healthz): boolean {
  switch (health.kind) {
    case "listener":
      return health.status === "healthy";
    case "natsd":
      return health.status === "ok";
    case "dispatch":
      return health.ok && health.nats;
  }
}

// ---- transcripts and listener shared's log ------------------------------------------------------

/** The texts a transcript is searched for: the injection the notice names, and the first lines of
 *  the later message, the calibration and the probes. */
export interface TranscriptTargets {
  eventId: string;
  topic: string;
  size: number;
  laterText: string;
  calibrationLine: string;
  probeLine: string;
}

/** The line (1-based) of each conversation record of a transcript that holds each target: for
 *  notice, the whole summary of the injection's notice; for noticeLike, the first words of any
 *  notice's summary (NOTICE_SUMMARY). */
export interface TranscriptReading {
  lines: number;
  conversation: number;
  notice: number[];
  noticeLike: number[];
  later: number[];
  calibration: number[];
  probe: number[];
}

/** The text of a content field: a string, or the text of each of its blocks (each `text` block
 *  alone where TYPED), as envoy-session-delivery.sh reads them. */
function contentText(content: unknown, typed: boolean): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const texts: string[] = [];
  for (const block of content) {
    const record = asObject(block);
    const text = record?.text;
    if (typeof text === "string" && (!typed || record?.type === "text")) texts.push(text);
  }
  return texts.join("\n");
}

/** The text of RECORD where it is an entry that shows the session a message: Oh My Pi's
 *  envoy-message cards and user messages; Claude Code's user messages (not meta lines) and the
 *  prompts it queued mid-turn. Every other record (an assistant turn, a custom bookkeeping entry,
 *  last-prompt, a system line) is null. */
function conversationText(kind: Label, record: Record<string, unknown>): string | null {
  const message = asObject(record.message);
  if (kind === "pi") {
    if (record.type === "custom_message" && record.customType === "envoy-message") {
      return contentText(record.content, false);
    }
    if (record.type === "message" && message?.role === "user") {
      return contentText(message.content, false);
    }
    return null;
  }
  const meta = record.isMeta;
  const plain = meta === undefined || meta === null || meta === false;
  if (record.type === "user" && plain && message?.role === "user") {
    return contentText(message.content, true);
  }
  const attachment = asObject(record.attachment);
  if (record.type === "attachment" && attachment?.type === "queued_command") {
    return contentText(attachment.prompt, true);
  }
  return null;
}

/** An Oh My Pi (`pi`) or Claude Code (`cc`) session's JSON lines transcript. */
export function parseTranscript(
  kind: Label,
  text: string,
  targets: TranscriptTargets
): TranscriptReading {
  const records = jsonRecords(text, `the ${kind} transcript`);
  const reading: TranscriptReading = {
    lines: records.length,
    conversation: 0,
    notice: [],
    noticeLike: [],
    later: [],
    calibration: [],
    probe: [],
  };
  // The injection's notice holds the summary the relay writes of it (tooLargeMessage.notice in
  // packages/envoy/cmd/listener/relay_too_large.go). Its event id, its topic and its size are
  // each bounded by the words around them, so a record that holds one of them only inside a longer
  // event id, topic or size holds no such summary.
  const summary = `${NOTICE_SUMMARY} ${targets.eventId} on ${targets.topic}, ${targets.size} bytes`;
  for (const [index, record] of records.entries()) {
    const entry = conversationText(kind, record);
    if (entry === null) continue;
    const line = index + 1;
    reading.conversation += 1;
    if (entry.includes(NOTICE_SUMMARY)) {
      reading.noticeLike.push(line);
      if (entry.includes(summary)) reading.notice.push(line);
    }
    if (entry.includes(targets.laterText)) reading.later.push(line);
    if (entry.includes(targets.calibrationLine)) reading.calibration.push(line);
    if (entry.includes(targets.probeLine)) reading.probe.push(line);
  }
  return reading;
}

/** One relay WARN line of listener shared's log (its topic is main's `subject` field). */
export interface WarnLine {
  line: number;
  sessionId: string;
  streamSeq: number;
  eventId: string;
  topic: string;
}

export interface SharedLogReading {
  lines: number;
  notices: WarnLine[];
  legacy: WarnLine[];
}

/** Listener shared's JSON lines log: its notice WARN lines (NOTICE_WARN) and main's
 *  silent-acknowledgement WARN lines (LEGACY_WARN). */
export function parseSharedListenerLog(text: string): SharedLogReading {
  const records = jsonRecords(text, "listener shared's log");
  const reading: SharedLogReading = { lines: records.length, notices: [], legacy: [] };
  for (const [index, record] of records.entries()) {
    const notice = record.msg === NOTICE_WARN;
    if (!notice && record.msg !== LEGACY_WARN) continue;
    const what = `line ${index + 1} of listener shared's log`;
    if (record.level !== "WARN") {
      fault(`${what} carries a relay's WARN message at level ${String(record.level)}`);
    }
    const warn: WarnLine = {
      line: index + 1,
      sessionId: textOf(record, "session_id", what),
      streamSeq: countOf(record, "stream_seq", what),
      eventId: textOf(record, "event_id", what),
      topic: textOf(record, notice ? "topic" : "subject", what),
    };
    if (notice) {
      reading.notices.push(warn);
    } else {
      reading.legacy.push(warn);
    }
  }
  return reading;
}

// ---- the criteria -------------------------------------------------------------------------------

/** What a session's run is known to hold from its inputs and from reads of the stream, never from
 *  the outputs these criteria judge. */
export interface ClientFacts {
  label: Label;
  sessionId: string;
  subject: string;
  consumer: string;
  stream: string;
  injectEventId: string;
  injectSeq: number;
  injectBytes: number;
  laterText: string;
  laterSeq: number;
  laterEventId: string;
  calibrationLine: string;
  probeLine: string;
}

/** One notice of the injection, then the later message, then the calibration, each once and in a
 *  separate record; nothing of a probe. */
export function transcriptFailures(facts: ClientFacts, reading: TranscriptReading): string[] {
  const failures: string[] = [];
  const who = `${facts.label} transcript`;
  const { notice, noticeLike, later, calibration, probe } = reading;
  if (notice.length !== 1) {
    failures.push(
      `${who} holds ${notice.length} notice records naming ${facts.injectEventId}, not one`
    );
  }
  const stray = noticeLike.length - notice.length;
  if (stray > 0) {
    failures.push(
      `${who} holds ${stray} records reading "${NOTICE_SUMMARY}" that name no ${facts.injectEventId} on ${facts.subject} of ${facts.injectBytes} bytes`
    );
  }
  if (later.length !== 1) {
    failures.push(
      `${who} holds ${later.length} later-message records ("${facts.laterText}"), not one`
    );
  }
  if (notice.length === 1 && later.length === 1 && notice[0] >= later[0]) {
    failures.push(
      `${who}'s notice (line ${notice[0]}) does not come before its later message (line ${later[0]})`
    );
  }
  if (probe.length > 0) {
    failures.push(
      `${who} holds ${probe.length} probe records ("${facts.probeLine}", lines ${probe.join(", ")}): nothing of the probes may reach the session`
    );
  }
  if (calibration.length !== 1) {
    failures.push(
      `${who} holds ${calibration.length} calibration records ("${facts.calibrationLine}"), not one`
    );
  } else if (later.length === 1 && calibration[0] <= later[0]) {
    failures.push(
      `${who}'s calibration (line ${calibration[0]}) does not come after its later message (line ${later[0]})`
    );
  }
  return failures;
}

/** Up to line UPTO of READING: exactly one notice WARN line for each session, naming its
 *  injection's stream sequence, event id and topic, none for another session, and no
 *  silent-acknowledgement WARN line. */
export function sharedLogFailures(
  reading: SharedLogReading,
  clients: ClientFacts[],
  phase: string,
  upTo = Number.POSITIVE_INFINITY
): string[] {
  const failures: string[] = [];
  const log = `listener shared's log ${phase}`;
  const notices = reading.notices.filter((warn) => warn.line <= upTo);
  const legacy = reading.legacy.filter((warn) => warn.line <= upTo);
  const known = new Set(clients.map((facts) => facts.sessionId));
  for (const warn of [...notices, ...legacy]) {
    if (!known.has(warn.sessionId)) {
      failures.push(
        `listener shared's log line ${warn.line} is a relay WARN line for session ${warn.sessionId}, no session of this run`
      );
    }
  }
  for (const facts of clients) {
    const who = `session ${facts.label} (${facts.sessionId})`;
    const own = notices.filter((warn) => warn.sessionId === facts.sessionId);
    if (own.length !== 1) {
      failures.push(`${log} holds ${own.length} notice WARN lines for ${who}, not one`);
    }
    for (const warn of own) {
      const where = `listener shared's log line ${warn.line}, ${facts.label}'s notice WARN line,`;
      if (warn.streamSeq !== facts.injectSeq) {
        failures.push(
          `${where} names stream sequence ${warn.streamSeq}, not the injection's ${facts.injectSeq}`
        );
      }
      if (warn.eventId !== facts.injectEventId) {
        failures.push(
          `${where} names event ${warn.eventId}, not the injection's ${facts.injectEventId}`
        );
      }
      if (warn.topic !== facts.subject) {
        failures.push(`${where} names topic ${warn.topic}, not ${facts.subject}`);
      }
    }
    const silent = legacy.filter((warn) => warn.sessionId === facts.sessionId).length;
    if (silent > 0) {
      failures.push(
        `${log} holds ${silent} silent-acknowledgement WARN lines ("${LEGACY_WARN}") for ${who}, not 0`
      );
    }
  }
  return failures;
}

function consumerIdentityFailures(what: string, info: ConsumerInfo, facts: ClientFacts): string[] {
  const failures: string[] = [];
  if (info.name !== facts.consumer) {
    failures.push(`${what} names consumer ${info.name}, not ${facts.consumer}`);
  }
  if (info.stream !== facts.stream) {
    failures.push(`${what} names stream ${info.stream}, not ${facts.stream}`);
  }
  return failures;
}

/** The session's consumer before the injection: its ack floor short of it. */
function consumerBeforeFailures(what: string, info: ConsumerInfo, facts: ClientFacts): string[] {
  const failures = consumerIdentityFailures(what, info, facts);
  if (info.ackFloorStreamSeq >= facts.injectSeq) {
    failures.push(
      `${what}: its ack floor ${info.ackFloorStreamSeq} is already at the injection's stream sequence ${facts.injectSeq}`
    );
  }
  return failures;
}

/** The session's consumer once it settled: its ack floor at or past the stream sequence of the
 *  injection (after the later message) or of the later message (after the probes). */
function consumerAfterFailures(
  what: string,
  info: ConsumerInfo,
  facts: ClientFacts,
  passes: "injection" | "later message"
): string[] {
  const failures = consumerIdentityFailures(what, info, facts);
  const seq = passes === "injection" ? facts.injectSeq : facts.laterSeq;
  if (info.ackFloorStreamSeq < seq) {
    failures.push(
      `${what}: its ack floor ${info.ackFloorStreamSeq} has not passed the ${passes}'s stream sequence ${seq}`
    );
  }
  return failures;
}

/** natscli's acknowledgement names the stream, and the sequence it holds the injection at. */
function storedPublishFailures(publish: StoredPublish, facts: ClientFacts): string[] {
  const failures: string[] = [];
  const who = `natscli acknowledged the injection of ${facts.label}`;
  if (publish.stream !== facts.stream) {
    failures.push(`${who} in stream ${publish.stream}, not ${facts.stream}`);
  }
  if (publish.seq !== facts.injectSeq) {
    failures.push(`${who} at sequence ${publish.seq}; the stream holds it at ${facts.injectSeq}`);
  }
  return failures;
}

/** The later send is answered 200, for the session, with the message the stream holds. */
function laterSendFailures(answer: AnswerFacts, facts: ClientFacts): string[] {
  const who = `the later send to ${facts.label}`;
  if (answer.status !== 200) return [`${who} was answered ${answer.status}, not 200`];
  const pairs: [string, string | null, string][] = [
    ["event", answer.eventId, facts.laterEventId],
    ["recipient", answer.recipient, facts.sessionId],
    ["topic", answer.topic, facts.subject],
    ["summary", answer.payloadSummary, facts.laterText],
  ];
  const failures: string[] = [];
  for (const [field, seen, want] of pairs) {
    if (seen !== want) failures.push(`${who} answered ${field} ${String(seen)}, not ${want}`);
  }
  return failures;
}

/** The stream's copy of the later message is on the session's subject, at its sequence. */
function laterStoredFailures(stored: StoredMessage, facts: ClientFacts): string[] {
  const who = `the stored later message of ${facts.label}`;
  const pairs: [string, string | number, string | number][] = [
    ["subject", stored.subject, facts.subject],
    ["stream sequence", stored.seq, facts.laterSeq],
    ["event", stored.eventId, facts.laterEventId],
    ["summary", stored.payloadSummary, facts.laterText],
  ];
  const failures: string[] = [];
  for (const [field, seen, want] of pairs) {
    if (seen !== want) failures.push(`${who} has ${field} ${seen}, not ${want}`);
  }
  return failures;
}

/** A probe of step 3, as its inputs and the calibration's stored copy size it. */
export interface ProbeFacts {
  name: string;
  index: number;
  dataBytes: number;
  physicalBytes: number;
  relayFrameBytes: number;
}

/** Where a probe stands in step 3: its first, a middle one, its last, or its only one. */
type Place = "first" | "middle" | "last" | "only";

/** The status and the refusal of an answer, all a probe's criteria read. */
export type Answered = Pick<AnswerFacts, "status" | "refusal">;

/** A probe's answer: a 413 naming no relay frame but for the last probe, whose 413 names the
 *  relay frame; each with the sizes its inputs give and the server's max payload. */
export function probeAnswerFailures(
  probe: ProbeFacts,
  answer: Answered,
  place: Place,
  maxPayload: number
): string[] {
  const what = `${probe.name} (${probe.dataBytes} bytes)`;
  const first = place === "first" || place === "only";
  const last = place === "last" || place === "only";
  const failures: string[] = [];
  if (answer.status !== 413) {
    failures.push(
      `${what} was answered ${answer.status}, not 413: step 3 stops at the first answer that is not 413, and that answer fails the check`
    );
    if (!last) failures.push(`${what} was answered ${answer.status}, and more probes followed it`);
    return failures;
  }
  const refusal = answer.refusal;
  if (refusal === null) return [`${what} was answered 413 with no error in its body`];
  if (refusal.kind === "other") {
    failures.push(
      `${what} was answered 413 with an error that names neither a physical size nor a relay frame: ${refusal.text}`
    );
    return failures;
  }
  if (refusal.maxPayload !== maxPayload) {
    failures.push(
      `${what} was refused against a max payload of ${refusal.maxPayload} bytes, not ${maxPayload}`
    );
  }
  if (refusal.kind === "relay") {
    if (first) {
      failures.push(
        `${what} is the first probe, and its 413 names a relay frame: step 3 starts from a text the route refuses naming none`
      );
    }
    if (!last) {
      failures.push(`${what} was answered 413 naming a relay frame, and more probes followed it`);
    }
    if (refusal.bytes !== probe.dataBytes) {
      failures.push(
        `${what} was refused as a message of ${refusal.bytes} bytes; the probe's envelope is ${probe.dataBytes}`
      );
    }
    if (refusal.frame !== probe.relayFrameBytes) {
      failures.push(
        `${what} was refused for a relay frame of ${refusal.frame} bytes; the envelope and the relay's header bound make ${probe.relayFrameBytes}`
      );
    }
    return failures;
  }
  if (refusal.kind === "envelope") {
    failures.push(
      `${what} was answered 413 for an envelope of ${refusal.bytes} bytes alone, main's size check, not for the message with its headers`
    );
  } else if (refusal.bytes !== probe.physicalBytes) {
    failures.push(
      `${what} was refused as a message of ${refusal.bytes} bytes with its headers; the probe's envelope and headers are ${probe.physicalBytes}`
    );
  }
  if (last) {
    failures.push(
      `${what} is the last probe, and its 413 names no relay frame: step 3 ends at a 413 that names one`
    );
  }
  return failures;
}

/** LAST stands as many steps of STEP bytes below FIRST as their indexes are apart. */
function probeStepFailures(first: ProbeFacts, last: ProbeFacts, step: number): string[] {
  const steps = last.index - first.index;
  const want = first.dataBytes - step * steps;
  if (steps > 0 && last.dataBytes === want) return [];
  return [
    `${last.name} is ${last.dataBytes} bytes, where ${steps} steps of ${step} below ${first.name}'s ${first.dataBytes} make ${want}`,
  ];
}

function placeOf(index: number, count: number): Place {
  if (count === 1) return "only";
  if (index === 0) return "first";
  return index === count - 1 ? "last" : "middle";
}

/** Step 3 of the live check: from a 413 naming no relay frame, 20 bytes shorter at a time, to
 *  the first 413 naming the relay frame, with no answer that is not 413 and nothing after it. */
export function probeLadderFailures(
  label: Label,
  probes: ProbeFacts[],
  answers: (Answered | null)[],
  maxPayload: number,
  step: number
): string[] {
  if (probes.length === 0) return [`${label}: no probe of step 3 was sent`];
  const failures: string[] = [];
  for (const [index, probe] of probes.entries()) {
    if (probe.index !== index) {
      failures.push(
        `${probe.name} is probe ${probe.index}, where the ladder's probe ${index} stands`
      );
    }
    if (index > 0) failures.push(...probeStepFailures(probes[index - 1], probe, step));
    const answer = answers[index];
    if (answer === null || answer === undefined) continue;
    const place = placeOf(index, probes.length);
    failures.push(...probeAnswerFailures(probe, answer, place, maxPayload));
  }
  return failures;
}

/** What the run's discovery is known to be from reads other than the banner, the port files and
 *  natsd's log: the processes holding each socket, the files the run copied, its own inputs. */
export interface IndependentDiscovery {
  piSession: string;
  ccSession: string;
  piTranscript: string;
  ccConfigDir: string;
  ccTranscript: string;
  evidenceDir: string;
  harnessPid: number;
  listenerPort: number;
  dispatchPort: number;
  natsdClientPort: number;
  natsdMonitorPort: number;
  maxPayload: number;
}

/** What discovery read from the banner, the port files, natsd's log, GET /v1/sessions and natsd's
 *  /varz; null for what could not be read. */
export interface Discovered {
  banner: ServeBanner | null;
  listenerPort: number | null;
  dispatchPort: number | null;
  natsd: NatsdPorts | null;
  sessions: SessionRow[] | null;
  varz: NatsdVarz | null;
}

function sessionsFailures(rows: SessionRow[], ids: string[]): string[] {
  const failures: string[] = [];
  for (const id of ids) {
    const own = rows.filter((row) => row.sessionId === id);
    if (own.length !== 1 || own[0].delivery !== "consumer") {
      failures.push(`GET /v1/sessions has no single row of session ${id} with delivery consumer`);
    }
  }
  return failures;
}

/** Every discovered value against the independent record of it. */
export function checkDiscoveryAgreement(found: Discovered, want: IndependentDiscovery): string[] {
  const failures: string[] = [];
  const { banner, listenerPort, dispatchPort, natsd, sessions, varz } = found;
  if (banner !== null) {
    const pairs: [string, string | number, string | number][] = [
      ["Oh My Pi session", banner.piSession, want.piSession],
      ["Claude Code session", banner.ccSession, want.ccSession],
      ["Oh My Pi transcript", banner.piTranscript, want.piTranscript],
      ["CLAUDE_CONFIG_DIR", banner.ccConfigDir, want.ccConfigDir],
      ["Claude Code transcript", banner.ccTranscript, want.ccTranscript],
      ["evidence directory", banner.evidenceDir, want.evidenceDir],
      ["harness pid", banner.harnessPid, want.harnessPid],
    ];
    for (const [what, seen, expected] of pairs) {
      if (seen !== expected) {
        failures.push(`the banner's ${what} is ${seen}, and the independent record is ${expected}`);
      }
    }
    if (dispatchPort !== null && banner.dispatchUrl !== `http://127.0.0.1:${dispatchPort}`) {
      failures.push(
        `the banner's Dispatch URL is ${banner.dispatchUrl}, and the Dispatch port file names ${dispatchPort}`
      );
    }
  }
  const ports: [string, number | null, number][] = [
    ["the listener shared port file names", listenerPort, want.listenerPort],
    ["the Dispatch port file names", dispatchPort, want.dispatchPort],
    ["natsd's log reports client port", natsd?.clientPort ?? null, want.natsdClientPort],
    ["natsd's log reports monitor port", natsd?.monitorPort ?? null, want.natsdMonitorPort],
  ];
  for (const [what, seen, expected] of ports) {
    if (seen !== null && seen !== expected) {
      failures.push(`${what} ${seen}, and the independent record is ${expected}`);
    }
  }
  if (sessions !== null) {
    failures.push(...sessionsFailures(sessions, [want.piSession, want.ccSession]));
  }
  if (varz !== null && varz.maxPayload !== want.maxPayload) {
    failures.push(
      `natsd's /varz names max_payload ${varz.maxPayload}, and the server's bound is ${want.maxPayload}`
    );
  }
  if (varz !== null && natsd !== null && varz.port !== natsd.clientPort) {
    failures.push(
      `natsd's /varz names client port ${varz.port}, and natsd's log reports ${natsd.clientPort}`
    );
  }
  return failures;
}

// ---- reading files ------------------------------------------------------------------------------

/** Reads named files, each parse a failure where it throws and, where an expected value is
 *  recorded under its key, a failure where it reads anything else. */
interface Reader {
  file: (name: string) => string | undefined;
  text: (name: string) => string;
  read: <T>(key: string, parse: () => T, project?: (value: T) => unknown) => T | null;
  parsed: <T>(name: string, parse: (text: string) => T) => T | null;
}

function makeReader(
  file: (name: string) => string | undefined,
  expected: Record<string, unknown>,
  failures: string[]
): Reader {
  function text(name: string): string {
    const value = file(name);
    if (value === undefined) fault(`${name} is missing`);
    return value;
  }
  function read<T>(key: string, parse: () => T, project?: (value: T) => unknown): T | null {
    let value: T;
    try {
      value = parse();
    } catch (error) {
      failures.push(`${key}: ${reasonOf(error)}`);
      return null;
    }
    const want = expected[key];
    const seen = project === undefined ? value : project(value);
    if (want !== undefined && !isDeepStrictEqual(seen, want)) {
      failures.push(
        `${key}: read ${JSON.stringify(seen)}, and manifest.json expects ${JSON.stringify(want)}`
      );
    }
    return value;
  }
  function parsed<T>(name: string, parse: (text: string) => T): T | null {
    return read(name, () => parse(text(name)));
  }
  return { file, text, read, parsed };
}

function httpOf(r: Reader, stem: string): HttpAnswer {
  return parseHttpResponse(r.text(`${stem}.headers`), r.text(`${stem}.body`));
}

function transcriptOf(r: Reader, name: string, facts: ClientFacts): TranscriptReading | null {
  const targets: TranscriptTargets = {
    eventId: facts.injectEventId,
    topic: facts.subject,
    size: facts.injectBytes,
    laterText: facts.laterText,
    calibrationLine: facts.calibrationLine,
    probeLine: facts.probeLine,
  };
  return r.read(name, () => parseTranscript(facts.label, r.text(name), targets));
}

function fileIn(dir: string, name: string): string | undefined {
  const path = join(dir, name);
  return existsSync(path) ? readFileSync(path, "utf8") : undefined;
}

// ---- the committed fixtures ---------------------------------------------------------------------

/** Each output shape the check reads, under the name a missing fixture's diagnostic gives it (the
 *  outputs of the live check's steps, then the last five: the further formats its discovery and
 *  its baseline read), and the fixtures that hold it. */
export const FIXTURE_ROWS: readonly { row: string; files: readonly string[] }[] = [
  {
    row: "nats consumer info --json before and after settlement",
    files: ["consumer-before.json", "consumer-after.json"],
  },
  {
    row: "listener physical-limit 413 and relay-room 413",
    files: ["physical-413.headers", "physical-413.body", "relay-413.headers", "relay-413.body"],
  },
  {
    row: "Oh My Pi and Claude Code notice then later-message transcript records",
    files: ["pi-notice.jsonl", "claude-notice.jsonl"],
  },
  {
    row: "main's no-notice transcript and first admissible non-413 probe answer",
    files: [
      "pi-baseline.jsonl",
      "claude-baseline.jsonl",
      "baseline-admitted.headers",
      "baseline-admitted.body",
    ],
  },
  {
    row: "head and baseline listener shared WARN logs",
    files: ["shared-head.log", "shared-baseline.log"],
  },
  {
    row: "stored-publish acknowledgement from natscli",
    files: ["stored-publish.stdout", "stored-publish.stderr"],
  },
  {
    row: "successful later-message send response",
    files: ["later-send.headers", "later-send.body"],
  },
  {
    row: "harness --serve startup banner, head and baseline",
    files: ["serve-banner-head.txt", "serve-banner-baseline.txt"],
  },
  {
    row: "harness listener port files read through port-file.sh",
    files: [
      "ports/keep-listener-shared-head.port",
      "ports/keep-dispatch-head.port",
      "ports/keep-listener-shared-baseline.port",
      "ports/keep-dispatch-baseline.port",
    ],
  },
  {
    row: "natsd startup log reporting client and monitor ports",
    files: ["natsd-ports-head.log", "natsd-ports-baseline.log"],
  },
  {
    row: "GET /v1/sessions",
    files: ["sessions-head.body", "sessions-baseline.body"],
  },
  {
    row: "natsd /varz",
    files: ["natsd-varz.body"],
  },
  {
    row: "/healthz of listener shared, Dispatch and natsd",
    files: ["listener-healthz.body", "dispatch-healthz.body", "natsd-healthz.body"],
  },
  {
    row: "nats stream get --last-for --json",
    files: ["later-stored.json"],
  },
  {
    row: "main's physical-limit 413",
    files: ["baseline-physical-413.headers", "baseline-physical-413.body"],
  },
];

/** The keys of manifest.json's `expected`: a fixture's name, or the stem of a pair of them. */
export const EXPECTED_KEYS: readonly string[] = [
  "serve-banner-head.txt",
  "serve-banner-baseline.txt",
  "ports/keep-listener-shared-head.port",
  "ports/keep-dispatch-head.port",
  "ports/keep-listener-shared-baseline.port",
  "ports/keep-dispatch-baseline.port",
  "natsd-ports-head.log",
  "natsd-ports-baseline.log",
  "sessions-head.body",
  "sessions-baseline.body",
  "natsd-varz.body",
  "listener-healthz.body",
  "dispatch-healthz.body",
  "natsd-healthz.body",
  "stored-publish",
  "later-send",
  "later-stored.json",
  "consumer-before.json",
  "consumer-after.json",
  "pi-notice.jsonl",
  "claude-notice.jsonl",
  "pi-baseline.jsonl",
  "claude-baseline.jsonl",
  "shared-head.log",
  "shared-baseline.log",
  "physical-413",
  "relay-413",
  "baseline-physical-413",
  "baseline-admitted",
];

/** What the head's rejection of the baseline must name: main's behaviour, each in its words. */
const BASELINE_REASONS: readonly string[] = [
  "pi transcript holds 0 notice records",
  "cc transcript holds 0 notice records",
  "0 notice WARN lines for session pi",
  "0 notice WARN lines for session cc",
  "silent-acknowledgement WARN lines",
  "was answered 200, not 413",
];

interface SideFacts {
  independent: IndependentDiscovery;
  clients: Record<Label, ClientFacts>;
  probes: { first: ProbeFacts; last: ProbeFacts };
  sharedAfterLaterLines: number;
  admittedBandProbes: Record<Label, number>;
}

interface FixtureManifest {
  maxPayload: number;
  ladderStep: number;
  files: Record<string, unknown>;
  expected: Record<string, unknown>;
  head: SideFacts;
  baseline: SideFacts;
}

function readIndependent(value: unknown, where: string): IndependentDiscovery {
  const record = objectOf(value, where);
  const text = (key: string) => textOf(record, key, where);
  const count = (key: string) => countOf(record, key, where);
  return {
    piSession: text("piSession"),
    ccSession: text("ccSession"),
    piTranscript: text("piTranscript"),
    ccConfigDir: text("ccConfigDir"),
    ccTranscript: text("ccTranscript"),
    evidenceDir: text("evidenceDir"),
    harnessPid: count("harnessPid"),
    listenerPort: count("listenerPort"),
    dispatchPort: count("dispatchPort"),
    natsdClientPort: count("natsdClientPort"),
    natsdMonitorPort: count("natsdMonitorPort"),
    maxPayload: count("maxPayload"),
  };
}

function readClient(value: unknown, label: Label, where: string): ClientFacts {
  const record = objectOf(value, where);
  const text = (key: string) => textOf(record, key, where);
  const count = (key: string) => countOf(record, key, where);
  return {
    label,
    sessionId: text("sessionId"),
    subject: text("subject"),
    consumer: text("consumer"),
    stream: text("stream"),
    injectEventId: text("injectEventId"),
    injectSeq: count("injectSeq"),
    injectBytes: count("injectBytes"),
    laterText: text("laterText"),
    laterSeq: count("laterSeq"),
    laterEventId: text("laterEventId"),
    calibrationLine: text("calibrationLine"),
    probeLine: text("probeLine"),
  };
}

function readProbe(value: unknown, where: string): ProbeFacts {
  const record = objectOf(value, where);
  return {
    name: textOf(record, "name", where),
    index: countOf(record, "index", where),
    dataBytes: countOf(record, "dataBytes", where),
    physicalBytes: countOf(record, "physicalBytes", where),
    relayFrameBytes: countOf(record, "relayFrameBytes", where),
  };
}

function readSide(value: unknown, where: string): SideFacts {
  const side = objectOf(value, where);
  const clients = objectOf(side.clients, `${where}.clients`);
  const probes = objectOf(side.probes, `${where}.probes`);
  const admitted = objectOf(side.admitted_band_probes, `${where}.admitted_band_probes`);
  return {
    independent: readIndependent(side.independent, `${where}.independent`),
    clients: {
      pi: readClient(clients.pi, "pi", `${where}.clients.pi`),
      cc: readClient(clients.cc, "cc", `${where}.clients.cc`),
    },
    probes: {
      first: readProbe(probes.first, `${where}.probes.first`),
      last: readProbe(probes.last, `${where}.probes.last`),
    },
    sharedAfterLaterLines: countOf(side, "shared_log_after_later_lines", where),
    admittedBandProbes: {
      pi: countOf(admitted, "pi", `${where}.admitted_band_probes`),
      cc: countOf(admitted, "cc", `${where}.admitted_band_probes`),
    },
  };
}

function readFixtureManifest(value: unknown): FixtureManifest {
  const root = objectOf(value, MANIFEST);
  if (root.schema !== FIXTURE_SCHEMA) fault(`its schema is not ${FIXTURE_SCHEMA}`);
  const constants = objectOf(root.constants, "its constants");
  const sides = objectOf(root.sides, "its sides");
  return {
    maxPayload: countOf(constants, "max_payload", "its constants"),
    ladderStep: countOf(constants, "ladder_step", "its constants"),
    files: objectOf(root.files, "its files"),
    expected: objectOf(root.expected, "its expected"),
    head: readSide(sides.head, "sides.head"),
    baseline: readSide(sides.baseline, "sides.baseline"),
  };
}

/** The discovery fixtures of one side. */
interface DiscoveryFiles {
  banner: string;
  listener: string;
  dispatch: string;
  natsd: string;
  sessions: string;
  varz: string | null;
}

const HEAD_DISCOVERY: DiscoveryFiles = {
  banner: "serve-banner-head.txt",
  listener: "ports/keep-listener-shared-head.port",
  dispatch: "ports/keep-dispatch-head.port",
  natsd: "natsd-ports-head.log",
  sessions: "sessions-head.body",
  varz: "natsd-varz.body",
};

const BASELINE_DISCOVERY: DiscoveryFiles = {
  banner: "serve-banner-baseline.txt",
  listener: "ports/keep-listener-shared-baseline.port",
  dispatch: "ports/keep-dispatch-baseline.port",
  natsd: "natsd-ports-baseline.log",
  sessions: "sessions-baseline.body",
  varz: null,
};

const HEALTHZ: readonly [string, HealthzKind][] = [
  ["listener-healthz.body", "listener"],
  ["dispatch-healthz.body", "dispatch"],
  ["natsd-healthz.body", "natsd"],
];

function fixtureDiscovery(r: Reader, names: DiscoveryFiles, want: IndependentDiscovery): string[] {
  let varz: NatsdVarz | null = null;
  if (names.varz !== null) varz = r.parsed(names.varz, parseNatsdVarz);
  const found: Discovered = {
    banner: r.parsed(names.banner, parseServeBanner),
    listenerPort: r.read(names.listener, () => parsePortFile(r.file(names.listener))),
    dispatchPort: r.read(names.dispatch, () => parsePortFile(r.file(names.dispatch))),
    natsd: r.parsed(names.natsd, parseNatsdLog),
    sessions: r.parsed(names.sessions, parseSessions),
    varz,
  };
  return checkDiscoveryAgreement(found, want);
}

/** The head's fixtures against their expected values and every criterion of the check. */
function headFixtureFailures(r: Reader, m: FixtureManifest, failures: string[]): void {
  const side = m.head;
  const { pi, cc } = side.clients;
  failures.push(...fixtureDiscovery(r, HEAD_DISCOVERY, side.independent));
  for (const [name, kind] of HEALTHZ) {
    const health = r.parsed(name, (text) => parseHealthz(kind, text));
    if (health !== null && !healthzHealthy(health)) {
      failures.push(`${name}: ${kind} answered /healthz ${JSON.stringify(health)}, not healthy`);
    }
  }
  const publish = r.read("stored-publish", () => {
    return parseStoredPublish(r.text("stored-publish.stdout"), r.text("stored-publish.stderr"));
  });
  if (publish !== null) failures.push(...storedPublishFailures(publish, pi));
  const later = r.read("later-send", () => httpOf(r, "later-send"), answerFacts);
  if (later !== null) failures.push(...laterSendFailures(answerFacts(later), pi));
  const stored = r.parsed("later-stored.json", parseStreamGet);
  if (stored !== null) failures.push(...laterStoredFailures(stored, pi));
  const before = r.parsed("consumer-before.json", parseConsumerInfo);
  if (before !== null) failures.push(...consumerBeforeFailures("consumer-before.json", before, pi));
  const after = r.parsed("consumer-after.json", parseConsumerInfo);
  if (after !== null) {
    failures.push(...consumerAfterFailures("consumer-after.json", after, pi, "injection"));
  }
  const transcripts: [string, ClientFacts][] = [
    ["pi-notice.jsonl", pi],
    ["claude-notice.jsonl", cc],
  ];
  for (const [name, facts] of transcripts) {
    const reading = transcriptOf(r, name, facts);
    if (reading !== null) failures.push(...transcriptFailures(facts, reading));
  }
  const shared = r.parsed("shared-head.log", parseSharedListenerLog);
  if (shared !== null) {
    const early = side.sharedAfterLaterLines;
    failures.push(...sharedLogFailures(shared, [pi, cc], "after the later message", early));
    failures.push(...sharedLogFailures(shared, [pi, cc], "after the probes"));
  }
  const { first, last } = side.probes;
  failures.push(...probeStepFailures(first, last, m.ladderStep));
  const physical = r.read("physical-413", () => httpOf(r, "physical-413"), answerFacts);
  if (physical !== null) {
    failures.push(...probeAnswerFailures(first, physical, "first", m.maxPayload));
  }
  const relay = r.read("relay-413", () => httpOf(r, "relay-413"), answerFacts);
  if (relay !== null) failures.push(...probeAnswerFailures(last, relay, "last", m.maxPayload));
}

/** The baseline's fixtures against their expected values; returns what the head's criteria say of
 *  them, which must name each of BASELINE_REASONS, and holds main's WARN lines to 1, then 1 + k. */
function baselineFixtureFailures(r: Reader, m: FixtureManifest, failures: string[]): string[] {
  const side = m.baseline;
  const { pi, cc } = side.clients;
  for (const failure of fixtureDiscovery(r, BASELINE_DISCOVERY, side.independent)) {
    failures.push(`baseline: ${failure}`);
  }
  const rejection: string[] = [];
  const transcripts: [string, ClientFacts][] = [
    ["pi-baseline.jsonl", pi],
    ["claude-baseline.jsonl", cc],
  ];
  for (const [name, facts] of transcripts) {
    const reading = transcriptOf(r, name, facts);
    if (reading !== null) rejection.push(...transcriptFailures(facts, reading));
  }
  const shared = r.parsed("shared-baseline.log", parseSharedListenerLog);
  if (shared !== null) {
    const early = side.sharedAfterLaterLines;
    rejection.push(...sharedLogFailures(shared, [pi, cc], "after the later message", early));
    rejection.push(...sharedLogFailures(shared, [pi, cc], "after the probes"));
    for (const facts of [pi, cc]) {
      const own = shared.legacy.filter((warn) => warn.sessionId === facts.sessionId);
      const afterLater = own.filter((warn) => warn.line <= early).length;
      const k = side.admittedBandProbes[facts.label];
      const who = `shared-baseline.log: session ${facts.label} has`;
      if (afterLater !== 1) {
        failures.push(
          `${who} ${afterLater} silent-acknowledgement WARN lines after the later message, where main writes 1`
        );
      }
      if (own.length !== 1 + k) {
        failures.push(
          `${who} ${own.length} silent-acknowledgement WARN lines after the probes, where main writes 1 + k = ${1 + k}`
        );
      }
    }
  }
  const { first, last } = side.probes;
  const refused = "baseline-physical-413";
  const physical = r.read(refused, () => httpOf(r, refused), answerFacts);
  if (physical !== null) {
    rejection.push(...probeAnswerFailures(first, physical, "first", m.maxPayload));
  }
  const admitted = r.read("baseline-admitted", () => httpOf(r, "baseline-admitted"), answerFacts);
  if (admitted !== null) {
    rejection.push(...probeAnswerFailures(last, admitted, "last", m.maxPayload));
  }
  if (rejection.length === 0) {
    failures.push("the head's criteria accept the baseline fixtures: they would not tell main");
  }
  for (const reason of BASELINE_REASONS) {
    if (!rejection.some((line) => line.includes(reason))) {
      failures.push(`the head's criteria reject the baseline without "${reason}"`);
    }
  }
  return [...new Set(rejection)];
}

interface FixtureJudgment {
  failures: string[];
  rejection: string[];
}

/** Every failure of a set of fixtures (none when the head passes and the baseline is rejected for
 *  main's reasons), and the baseline's rejection. */
function judgeFixtures(files: ReadonlyMap<string, string>): FixtureJudgment {
  const text = files.get(MANIFEST);
  if (text === undefined) return { failures: [`fixture ${MANIFEST} is missing`], rejection: [] };
  let manifest: FixtureManifest;
  try {
    manifest = readFixtureManifest(parseJson(text, MANIFEST));
  } catch (error) {
    return { failures: [`${MANIFEST}: ${reasonOf(error)}`], rejection: [] };
  }
  const failures: string[] = [];
  for (const { row, files: names } of FIXTURE_ROWS) {
    for (const name of names) {
      if (!files.has(name)) failures.push(`fixture ${name} (${row}) is missing`);
      if (typeof asObject(manifest.files[name])?.source !== "string") {
        failures.push(`manifest.json names no source for fixture ${name}`);
      }
    }
  }
  for (const key of EXPECTED_KEYS) {
    if (manifest.expected[key] === undefined) {
      failures.push(`manifest.json holds no expected value for ${key}`);
    }
  }
  const r = makeReader((name) => files.get(name), manifest.expected, failures);
  headFixtureFailures(r, manifest, failures);
  const rejection = baselineFixtureFailures(r, manifest, failures);
  return { failures: [...new Set(failures)], rejection };
}

/** manifest.json and every fixture of FIXTURE_ROWS that DIR holds, by name. */
export function loadFixtureSet(dir: string): Map<string, string> {
  const files = new Map<string, string>();
  for (const name of [MANIFEST, ...FIXTURE_ROWS.flatMap((row) => row.files)]) {
    const text = fileIn(dir, name);
    if (text !== undefined) files.set(name, text);
  }
  return files;
}

// ---- the mutations ------------------------------------------------------------------------------

/** A copy of the fixtures with one fault, which the check must fail with a diagnostic that holds
 *  EXPECT: words of the check's own, or, where the diagnostic names a value of the capture (a pid,
 *  a port, a session id), words made from the manifest.json of the fixtures the copy was made of
 *  (mutationExpect), so no mutation pins a value a new capture changes. */
export interface Mutation {
  name: string;
  expect: string | ((manifest: FixtureManifest) => string);
  apply: (files: Map<string, string>) => void;
}

/** What the check's diagnostic of MUTATION's copy of FILES must hold. */
export function mutationExpect(files: ReadonlyMap<string, string>, mutation: Mutation): string {
  return typeof mutation.expect === "string" ? mutation.expect : mutation.expect(manifestOf(files));
}

type Change = (text: string) => string;

function fixtureText(files: ReadonlyMap<string, string>, name: string): string {
  const text = files.get(name);
  if (text === undefined) throw new Error(`the fixtures hold no ${name}`);
  return text;
}

/** CHANGE made to the fixture NAME of FILES, which it must change. */
function rewrite(files: Map<string, string>, name: string, change: Change): void {
  const before = fixtureText(files, name);
  const after = change(before);
  if (after === before) throw new Error(`the change left ${name} as it was`);
  files.set(name, after);
}

/** TO in place of the first FROM, which the text must hold. */
function swap(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.replace(from, () => to);
  };
}

/** TO in place of every FROM, which the text must hold. */
function swapAll(from: string, to: string): Change {
  return (text) => {
    if (!text.includes(from)) throw new Error(`no '${from}' to change`);
    return text.split(from).join(to);
  };
}

/** A change of the text's newline-ended lines. */
function relines(change: (lines: string[]) => string[]): Change {
  return (text) => `${change(endedLines(text)).join("\n")}\n`;
}

function drop(line: number): Change {
  return relines((lines) => lines.filter((_, index) => index !== line - 1));
}

function twice(line: number): Change {
  return relines((lines) => [...lines.slice(0, line), lines[line - 1], ...lines.slice(line)]);
}

function exchange(a: number, b: number): Change {
  return relines((lines) => {
    const out = [...lines];
    [out[a - 1], out[b - 1]] = [lines[b - 1], lines[a - 1]];
    return out;
  });
}

/** A change of a JSON file: the value at PATH, which must be there, made CHANGE of it; a change to
 *  undefined deletes it. */
function setJson(path: Path, change: (old: unknown) => unknown): Change {
  return (text) => {
    const root: unknown = JSON.parse(text);
    const parent = asObject(at(root, path.slice(0, -1)));
    const key = path[path.length - 1];
    if (parent === null || typeof key !== "string" || !(key in parent)) {
      throw new Error(`no ${path.join(".")} to change`);
    }
    const value = change(parent[key]);
    if (value === undefined) {
      Reflect.deleteProperty(parent, key);
    } else {
      parent[key] = value;
    }
    return `${JSON.stringify(root, null, 2)}\n`;
  };
}

function manifestOf(files: ReadonlyMap<string, string>): FixtureManifest {
  return readFixtureManifest(JSON.parse(fixtureText(files, MANIFEST)));
}

/** ID with its last character changed. */
function other(id: string): string {
  return `${id.slice(0, -1)}${id.endsWith("0") ? "1" : "0"}`;
}

const plusOne = (old: unknown) => Number(old) + 1;
const gone = () => undefined;

function buildMutations(): Mutation[] {
  const list: Mutation[] = [];
  const edit = (name: string, expect: Mutation["expect"], file: string, change: Change) => {
    list.push({ name, expect, apply: (copy) => rewrite(copy, file, change) });
  };

  // A missing shape: each fixture, its source and its expected value.
  for (const { row, files } of FIXTURE_ROWS) {
    for (const name of files) {
      list.push({
        name: `no ${name}`,
        expect: `fixture ${name} (${row}) is missing`,
        apply: (copy) => {
          if (!copy.delete(name)) throw new Error(`the fixtures hold no ${name}`);
        },
      });
    }
  }
  for (const key of EXPECTED_KEYS) {
    const expect = `manifest.json holds no expected value for ${key}`;
    edit(`no expected value for ${key}`, expect, MANIFEST, setJson(["expected", key], gone));
  }
  for (const name of ["pi-notice.jsonl", "baseline-admitted.body"]) {
    const expect = `manifest.json names no source for fixture ${name}`;
    edit(`no source for ${name}`, expect, MANIFEST, setJson(["files", name], gone));
  }

  // Each session's transcript: its lines are the notice, a bookkeeping record, the later message
  // and the calibration.
  const transcripts: [string, Label][] = [
    ["pi-notice.jsonl", "pi"],
    ["claude-notice.jsonl", "cc"],
  ];
  for (const [file, label] of transcripts) {
    const who = `${label} transcript`;
    const changes: [string, string, Change][] = [
      ["no notice record", `${who} holds 0 notice records`, drop(1)],
      ["the notice record twice", `${who} holds 2 notice records`, twice(1)],
      ["no later-message record", `${who} holds 0 later-message records`, drop(3)],
      ["the later-message record twice", `${who} holds 2 later-message records`, twice(3)],
      [
        "the later message before the notice",
        `${who}'s notice (line 3) does not come before its later message (line 1)`,
        exchange(1, 3),
      ],
      [
        "a line that is not JSON",
        `line 5 of the ${label} transcript is not JSON`,
        (text) => `${text}{"type":\n`,
      ],
    ];
    for (const [what, expect, change] of changes) edit(`${label}: ${what}`, expect, file, change);
    list.push({
      name: `${label}: a probe's text reaches the session`,
      expect: `${who} holds 1 probe records`,
      apply: (copy) => {
        const { calibrationLine, probeLine } = manifestOf(copy).head.clients[label];
        const calibration = endedLines(fixtureText(copy, file))[3];
        const probe = calibration.replace(calibrationLine, probeLine);
        rewrite(copy, file, (text) => `${text}${probe}\n`);
      },
    });
    list.push({
      name: `${label}: the notice names another event`,
      expect: `${who} holds 1 records reading "${NOTICE_SUMMARY}" that name no`,
      apply: (copy) => {
        const { injectEventId } = manifestOf(copy).head.clients[label];
        rewrite(copy, file, swapAll(injectEventId, `${injectEventId.slice(0, -2)}zz`));
      },
    });
  }

  // Malformed answers of the probes and of the later send, and their sizes.
  edit(
    "physical-413: a malformed status line",
    "physical-413: the status line 'HTTP/1.1 4l3",
    "physical-413.headers",
    swap("HTTP/1.1 413 ", "HTTP/1.1 4l3 ")
  );
  edit(
    "physical-413: a header line with no name",
    "physical-413: the header line ': x' has no name",
    "physical-413.headers",
    swap("\r\nContent-Type", "\r\n: x\r\nContent-Type")
  );
  edit(
    "physical-413: a body that is not JSON",
    "physical-413: the body is not JSON",
    "physical-413.body",
    swap('{"error"', '["error"')
  );
  edit(
    "physical-413: a cut body",
    "physical-413: the body is 138 bytes, and its Content-Length says 140",
    "physical-413.body",
    (text) => text.slice(0, -2)
  );
  edit(
    "physical-413: another size",
    "with its headers; the probe's envelope and headers are 1048736",
    "physical-413.body",
    swap("a message of 1048736 bytes", "a message of 1048735 bytes")
  );
  edit(
    "physical-413: another max payload",
    "was refused against a max payload of 1048577 bytes, not 1048576",
    "physical-413.body",
    swap("max payload of 1048576", "max payload of 1048577")
  );
  list.push({
    name: "physical-413: the relay frame's 413",
    expect: "is the first probe, and its 413 names a relay frame",
    apply: (copy) => {
      copy.set("physical-413.headers", fixtureText(copy, "relay-413.headers"));
      copy.set("physical-413.body", fixtureText(copy, "relay-413.body"));
    },
  });
  edit(
    "relay-413: another frame",
    "was refused for a relay frame of 1048738 bytes",
    "relay-413.body",
    swap("relay frame of 1048737", "relay frame of 1048738")
  );
  edit(
    "relay-413: other words",
    "with an error that names neither a physical size nor a relay frame",
    "relay-413.body",
    swap("in a relay frame of", "in a relay grame of")
  );
  edit(
    "relay-413: a cut body",
    "relay-413: the body is 200 bytes, and its Content-Length says 202",
    "relay-413.body",
    (text) => text.slice(0, -2)
  );
  edit(
    "relay-413: answered 200",
    "(1048417 bytes) was answered 200, not 413",
    "relay-413.headers",
    swap("HTTP/1.1 413 Request Entity Too Large", "HTTP/1.1 200 OK")
  );
  list.push({
    name: "relay-413: the physical 413",
    expect: "is the last probe, and its 413 names no relay frame",
    apply: (copy) => {
      copy.set("relay-413.headers", fixtureText(copy, "physical-413.headers"));
      copy.set("relay-413.body", fixtureText(copy, "physical-413.body"));
    },
  });
  edit(
    "later-send: a malformed status line",
    "later-send: the status line 'HTTP/1.1 2OO OK' is no HTTP status line",
    "later-send.headers",
    swap("HTTP/1.1 200 OK", "HTTP/1.1 2OO OK")
  );
  edit(
    "later-send: no empty line after the headers",
    "later-send: the response headers do not end with an empty line",
    "later-send.headers",
    (text) => text.slice(0, -2)
  );
  edit(
    "later-send: a body that is not JSON",
    "later-send: the body is not JSON",
    "later-send.body",
    swap('{"event_id"', '["event_id"')
  );

  // A later send answered other than 200, or for another session.
  const statuses: [string, string][] = [
    ["202", "HTTP/1.1 202 Accepted"],
    ["404", "HTTP/1.1 404 Not Found"],
    ["500", "HTTP/1.1 500 Internal Server Error"],
  ];
  for (const [status, line] of statuses) {
    const expect = `the later send to pi was answered ${status}, not 200`;
    edit(
      `later-send: answered ${status}`,
      expect,
      "later-send.headers",
      swap("HTTP/1.1 200 OK", line)
    );
  }
  list.push({
    name: "later-send: another recipient",
    expect: "the later send to pi answered recipient",
    apply: (copy) => {
      const { pi, cc } = manifestOf(copy).head.clients;
      const from = `"recipient":"${pi.sessionId}"`;
      rewrite(copy, "later-send.body", swap(from, `"recipient":"${cc.sessionId}"`));
    },
  });

  // The consumer's ack floor and identity.
  edit(
    "consumer-after: a floor short of the injection",
    "its ack floor 5 has not passed the injection's stream sequence 6",
    "consumer-after.json",
    setJson(["ack_floor", "stream_seq"], () => 5)
  );
  edit(
    "consumer-before: a floor already at the injection",
    "its ack floor 6 is already at the injection's stream sequence 6",
    "consumer-before.json",
    setJson(["ack_floor", "stream_seq"], () => 6)
  );
  edit(
    "consumer-after: no ack_floor",
    "consumer-after.json: the consumer info's ack_floor is not a JSON object",
    "consumer-after.json",
    setJson(["ack_floor"], gone)
  );
  edit(
    "consumer-after: cut",
    "consumer-after.json: the consumer info is not JSON",
    "consumer-after.json",
    (text) => text.slice(0, 100)
  );
  edit(
    "consumer-after: another consumer",
    "consumer-after.json names consumer s-another",
    "consumer-after.json",
    setJson(["name"], () => "s-another")
  );

  // Listener shared's notice WARN lines: lines 2 (pi) and 4 (cc) of shared-head.log.
  const log = "shared-head.log";
  edit("shared-head: no WARN line for pi", "0 notice WARN lines for session pi", log, drop(2));
  edit("shared-head: no WARN line for cc", "0 notice WARN lines for session cc", log, drop(4));
  edit("shared-head: pi's WARN line twice", "2 notice WARN lines for session pi", log, twice(2));
  list.push({
    name: "shared-head: a WARN line for no session of the run",
    expect: "no session of this run",
    apply: (copy) => {
      const { sessionId } = manifestOf(copy).head.clients.pi;
      rewrite(copy, log, swap(`"session_id":"${sessionId}"`, `"session_id":"${other(sessionId)}"`));
    },
  });
  list.push({
    name: "shared-head: pi's WARN line names cc's session",
    expect: "holds 2 notice WARN lines for session cc",
    apply: (copy) => {
      const { pi, cc } = manifestOf(copy).head.clients;
      rewrite(copy, log, swap(`"session_id":"${pi.sessionId}"`, `"session_id":"${cc.sessionId}"`));
    },
  });
  edit(
    "shared-head: another stream sequence",
    "names stream sequence 7, not the injection's 6",
    log,
    swap('"stream_seq":6,', '"stream_seq":7,')
  );
  list.push({
    name: "shared-head: another event",
    expect: "pi's notice WARN line, names event",
    apply: (copy) => {
      const { injectEventId } = manifestOf(copy).head.clients.pi;
      rewrite(copy, log, swap(`"event_id":"${injectEventId}"`, `"event_id":"${injectEventId}x"`));
    },
  });
  list.push({
    name: "shared-head: another topic",
    expect: "pi's notice WARN line, names topic",
    apply: (copy) => {
      const { subject } = manifestOf(copy).head.clients.pi;
      rewrite(copy, log, swap(`"topic":"${subject}"`, `"topic":"${subject}x"`));
    },
  });
  list.push({
    name: "shared-head: main's silent-acknowledgement line",
    expect: "1 silent-acknowledgement WARN lines",
    apply: (copy) => {
      const notice = endedLines(fixtureText(copy, log))[1];
      const legacy = notice.replace(NOTICE_WARN, LEGACY_WARN).replace('"topic":', '"subject":');
      rewrite(copy, log, (text) => `${text}${legacy}\n`);
    },
  });
  edit(
    "shared-head: the notice WARN message at INFO",
    "line 2 of listener shared's log carries a relay's WARN message at level INFO",
    log,
    swap(`"level":"WARN","msg":"${NOTICE_WARN}"`, `"level":"INFO","msg":"${NOTICE_WARN}"`)
  );
  edit(
    "shared-head: a line that is not JSON",
    "line 2 of listener shared's log is not JSON",
    log,
    relines((lines) => [lines[0], "not json", ...lines.slice(1)])
  );

  // natscli's acknowledgement of the injection.
  const ack = "stored-publish.stderr";
  edit(
    "stored-publish: another stream",
    "in stream ENVOY_OTHER, not ENVOY_NOTIFICATIONS",
    ack,
    swap("Stream: ENVOY_NOTIFICATIONS", "Stream: ENVOY_OTHER")
  );
  edit(
    "stored-publish: another sequence",
    "at sequence 7; the stream holds it at 6",
    ack,
    swap("Sequence: 6", "Sequence: 7")
  );
  edit("stored-publish: no acknowledgement", "natscli printed no 'Stored in Stream", ack, drop(3));
  edit(
    "stored-publish: the acknowledgement twice",
    "natscli printed 2 'Stored in Stream' lines",
    ack,
    twice(3)
  );
  edit(
    "stored-publish: a sequence that is no number",
    "natscli's sequence 'six' is no stream sequence",
    ack,
    swap("Sequence: 6", "Sequence: six")
  );

  // The serve banner: each field missing, twice or empty, and its order.
  const banner = "serve-banner-head.txt";
  const fields = Object.values(BANNER).filter((label) => label !== BANNER.transcript);
  for (const label of fields) {
    const field = label.trim();
    const alone = relines((lines) => lines.filter((line) => !line.startsWith(label)));
    const twin = (line: string) => (line.startsWith(label) ? [line, line] : [line]);
    const doubled = relines((lines) => lines.flatMap(twin));
    edit(`banner: no ${field} line`, `holds 0 lines starting '${field}'`, banner, alone);
    edit(`banner: the ${field} line twice`, `holds 2 lines starting '${field}'`, banner, doubled);
  }
  const transcript = `\n${BANNER.transcript}`;
  edit(
    "banner: one transcript line",
    "the serve banner holds 1 transcript lines, not two",
    banner,
    swap(transcript, "\n")
  );
  edit(
    "banner: three transcript lines",
    "the serve banner holds 3 transcript lines, not two",
    banner,
    swap(transcript, `${transcript}x${transcript}`)
  );
  edit(
    "banner: an empty Claude Code session line",
    "the serve banner's 'Claude Code session' line is empty",
    banner,
    relines((lines) => lines.map((line) => (line.startsWith(BANNER.cc) ? BANNER.cc : line)))
  );
  list.push({
    name: "banner: CLAUDE_CONFIG_DIR before Claude Code session",
    expect: "no single 'CLAUDE_CONFIG_DIR' line right after its 'Claude Code session' line",
    apply: (copy) => {
      const lines = endedLines(fixtureText(copy, banner));
      const cc = lines.findIndex((line) => line.startsWith(BANNER.cc));
      rewrite(copy, banner, exchange(cc + 1, cc + 2));
    },
  });
  edit(
    "banner: a pid that is no number",
    (m) => `the serve banner's harness pid 'x${m.head.independent.harnessPid}' is no process id`,
    banner,
    swap(BANNER.pid, `${BANNER.pid}x`)
  );
  edit(
    "banner: no serving line",
    "the serve output has no serving line",
    banner,
    relines((lines) => lines.slice(0, -1))
  );
  edit("banner: no == serve line", "the serve output holds 0 lines '== serve'", banner, drop(1));

  // The port files.
  const port = "ports/keep-listener-shared-head.port";
  const ports: [string, Mutation["expect"], Change][] = [
    ["not a number", "the port file holds 'abcde', not one decimal port", () => "abcde\n"],
    ["0", "the port file holds '0', not one decimal port in 1..65535", () => "0\n"],
    ["65536", "the port file holds 65536, past 65535", () => "65536\n"],
    ["two lines", "the port file holds 2 lines, not one", (text) => text.repeat(2)],
    [
      "no newline",
      (m) => `the port file '${m.head.independent.listenerPort}' does not end its line`,
      (text) => text.trimEnd(),
    ],
    ["empty", "the port file is empty", () => ""],
    [
      "a blank before the port",
      (m) => `the port file holds ' ${m.head.independent.listenerPort}'`,
      (text) => ` ${text}`,
    ],
  ];
  for (const [what, expect, change] of ports) {
    edit(`listener port file: ${what}`, expect, port, change);
  }
  list.push({
    name: "listener port file: missing",
    expect: `${port}: the port file is missing`,
    apply: (copy) => {
      copy.delete(port);
    },
  });
  list.push({
    name: "Dispatch port file: another port",
    expect: (m) => {
      const dispatchPort = m.head.independent.dispatchPort;
      const url = `the banner's Dispatch URL is http://127.0.0.1:${dispatchPort}`;
      return `${url}, and the Dispatch port file names ${dispatchPort + 1}`;
    },
    apply: (copy) => {
      const dispatchPort = manifestOf(copy).head.independent.dispatchPort;
      rewrite(copy, "ports/keep-dispatch-head.port", () => `${dispatchPort + 1}\n`);
    },
  });

  // natsd's log.
  const noClient = relines((lines) => lines.filter((line) => !NATSD_CLIENT.test(line)));
  const noMonitor = relines((lines) => lines.filter((line) => !NATSD_MONITOR.test(line)));
  edit(
    "natsd log: no client port",
    "natsd's log reports no client port",
    "natsd-ports-head.log",
    noClient
  );
  edit(
    "natsd log: no monitor port",
    "natsd's log reports no monitor port",
    "natsd-ports-head.log",
    noMonitor
  );
  list.push({
    name: "natsd log: client port 0",
    expect: "natsd's client port line holds '0'",
    apply: (copy) => {
      const clientPort = manifestOf(copy).head.independent.natsdClientPort;
      rewrite(copy, "natsd-ports-head.log", swap(`127.0.0.1:${clientPort}`, "127.0.0.1:0"));
    },
  });
  list.push({
    name: "natsd log: monitor port 70000",
    expect: "natsd's monitor port line holds 70000, past 65535",
    apply: (copy) => {
      const monitorPort = manifestOf(copy).head.independent.natsdMonitorPort;
      rewrite(copy, "natsd-ports-head.log", swap(`127.0.0.1:${monitorPort}`, "127.0.0.1:70000"));
    },
  });
  edit(
    "baseline natsd log: no client port",
    "natsd-ports-baseline.log: natsd's log reports no client port",
    "natsd-ports-baseline.log",
    noClient
  );

  // Discovered values that disagree with the independent record of them.
  const independent: [string, string, (old: unknown) => unknown][] = [
    ["piSession", "the banner's Oh My Pi session is", (old) => other(String(old))],
    ["ccSession", "the banner's Claude Code session is", (old) => other(String(old))],
    ["piTranscript", "the banner's Oh My Pi transcript is", (old) => `${String(old)}x`],
    ["ccConfigDir", "the banner's CLAUDE_CONFIG_DIR is", (old) => `${String(old)}x`],
    ["ccTranscript", "the banner's Claude Code transcript is", (old) => `${String(old)}x`],
    ["evidenceDir", "the banner's evidence directory is", (old) => `${String(old)}x`],
  ];
  for (const [key, expect, change] of independent) {
    const path = ["sides", "head", "independent", key];
    edit(`the independent ${key} disagrees`, expect, MANIFEST, setJson(path, change));
  }
  // A number the record holds one more of, which the diagnostic names as the fixtures hold it,
  // beside the record's.
  const numbers = [
    ["harnessPid", "the banner's harness pid is"],
    ["listenerPort", "the listener shared port file names"],
    ["dispatchPort", "the Dispatch port file names"],
    ["natsdClientPort", "natsd's log reports client port"],
    ["natsdMonitorPort", "natsd's log reports monitor port"],
  ] as const;
  for (const [key, words] of numbers) {
    const expect = (m: FixtureManifest) => {
      const value = m.head.independent[key];
      return `${words} ${value}, and the independent record is ${value + 1}`;
    };
    const path = ["sides", "head", "independent", key];
    edit(`the independent ${key} disagrees`, expect, MANIFEST, setJson(path, plusOne));
  }
  edit(
    "the independent maxPayload disagrees",
    "and the server's bound is 1048577",
    MANIFEST,
    setJson(["sides", "head", "independent", "maxPayload"], plusOne)
  );
  edit(
    "the baseline's independent ccSession disagrees",
    "baseline: the banner's Claude Code session is",
    MANIFEST,
    setJson(["sides", "baseline", "independent", "ccSession"], (old) => other(String(old)))
  );
  list.push({
    name: "banner: another Oh My Pi session",
    expect: (m) => `the banner's Oh My Pi session is ${other(m.head.independent.piSession)}`,
    apply: (copy) => {
      const { piSession } = manifestOf(copy).head.independent;
      rewrite(copy, banner, swap(`${BANNER.pi}${piSession}`, `${BANNER.pi}${other(piSession)}`));
    },
  });
  list.push({
    name: "banner: another Dispatch URL",
    expect: (m) => {
      const moved = m.head.independent.dispatchPort + 1;
      return `the banner's Dispatch URL is http://127.0.0.1:${moved}`;
    },
    apply: (copy) => {
      const dispatchPort = manifestOf(copy).head.independent.dispatchPort;
      const url = `${BANNER.dispatch}http://127.0.0.1:`;
      rewrite(copy, banner, swap(`${url}${dispatchPort}`, `${url}${dispatchPort + 1}`));
    },
  });
  edit(
    "varz: another max_payload",
    "natsd's /varz names max_payload 1048575",
    "natsd-varz.body",
    swap('"max_payload": 1048576', '"max_payload": 1048575')
  );
  list.push({
    name: "varz: another client port",
    expect: (m) => {
      const client = m.head.independent.natsdClientPort;
      return `natsd's /varz names client port ${client - 1}, and natsd's log reports ${client}`;
    },
    apply: (copy) => {
      const client = manifestOf(copy).head.independent.natsdClientPort;
      rewrite(copy, "natsd-varz.body", swap(`"port": ${client},`, `"port": ${client - 1},`));
    },
  });
  edit(
    "sessions: cc on no consumer",
    (m) => `GET /v1/sessions has no single row of session ${m.head.independent.ccSession}`,
    "sessions-head.body",
    setJson([1, "delivery"], () => "socket")
  );
  edit(
    "sessions: no pi row",
    (m) => `GET /v1/sessions has no single row of session ${m.head.independent.piSession}`,
    "sessions-head.body",
    (text) => `${JSON.stringify(JSON.parse(text).slice(1))}\n`
  );

  // The /healthz bodies, the stream's copy of the later message, and the probes' sizes.
  edit(
    "listener /healthz: degraded",
    "listener-healthz.body: listener answered /healthz",
    "listener-healthz.body",
    swap('"status":"healthy"', '"status":"degraded"')
  );
  edit(
    "Dispatch /healthz: no NATS",
    "dispatch-healthz.body: dispatch answered /healthz",
    "dispatch-healthz.body",
    swap('"nats":true', '"nats":false')
  );
  edit(
    "natsd /healthz: cut",
    "natsd-healthz.body: the natsd /healthz body is not JSON",
    "natsd-healthz.body",
    (text) => text.slice(0, -1)
  );
  edit(
    "later-stored: another sequence",
    "the stored later message of pi has stream sequence 8, not 7",
    "later-stored.json",
    swap('"seq": 7,', '"seq": 8,')
  );
  edit(
    "later-stored: data that is not base64",
    "later-stored.json: the stored message's data is not base64",
    "later-stored.json",
    swap('"data": "', '"data": "!')
  );
  edit(
    "probes: the band probe off the ladder",
    "pi/probe-08 is 1048418 bytes, where 8 steps of 20 below pi/probe-00's 1048577 make 1048417",
    MANIFEST,
    setJson(["sides", "head", "probes", "last", "dataBytes"], plusOne)
  );

  // The baseline: main's counts of its WARN line, and its 200.
  edit(
    "baseline: one silent-acknowledgement line too few",
    "session pi has 1 silent-acknowledgement WARN lines after the probes, where main writes 1 + k = 2",
    "shared-baseline.log",
    drop(8)
  );
  edit(
    "baseline: k recorded as 0",
    "session pi has 2 silent-acknowledgement WARN lines after the probes, where main writes 1 + k = 1",
    MANIFEST,
    setJson(["sides", "baseline", "admitted_band_probes", "pi"], () => 0)
  );
  edit(
    "baseline: the band probe refused",
    'the head\'s criteria reject the baseline without "was answered 200, not 413"',
    "baseline-admitted.headers",
    swap("HTTP/1.1 200 OK", "HTTP/1.1 413 Request Entity Too Large")
  );
  list.push({
    name: "baseline: main's WARN lines read as notices",
    expect: 'the head\'s criteria reject the baseline without "0 notice WARN lines for session pi"',
    apply: (copy) => {
      rewrite(copy, "shared-baseline.log", swapAll(LEGACY_WARN, NOTICE_WARN));
      rewrite(copy, "shared-baseline.log", swapAll('"subject":', '"topic":'));
    },
  });
  return list;
}

/** Each fault the fixture check must catch. */
export const MUTATIONS: readonly Mutation[] = buildMutations();

export interface MutationOutcome {
  caught: boolean;
  diagnostic: string;
}

/** Whether the check fails MUTATION's copy of FILES with its diagnostic, and that diagnostic or
 *  why not. */
export function mutationOutcome(
  files: ReadonlyMap<string, string>,
  mutation: Mutation
): MutationOutcome {
  const copy = new Map(files);
  const name = `mutation "${mutation.name}"`;
  const expect = mutationExpect(files, mutation);
  try {
    mutation.apply(copy);
  } catch (error) {
    return { caught: false, diagnostic: `${name} could not be made: ${reasonOf(error)}` };
  }
  const found = judgeFixtures(copy).failures;
  const match = found.find((failure) => failure.includes(expect));
  if (match !== undefined) return { caught: true, diagnostic: match };
  if (found.length === 0) return { caught: false, diagnostic: `${name} passed the check` };
  return {
    caught: false,
    diagnostic: `${name} failed without "${expect}": ${found.join("; ")}`,
  };
}

export interface FixtureCheck {
  failures: string[];
  lines: string[];
}

/** The fixture check of DIR: its failures (none for a pass) and what it found. */
export function checkFixtures(dir: string): FixtureCheck {
  const files = loadFixtureSet(dir);
  const { failures, rejection } = judgeFixtures(files);
  const lines = [`fixtures: ${files.size} files read from ${dir}`];
  if (failures.length > 0) return { failures, lines };
  lines.push("head: every fixture reads as manifest.json expects and passes every criterion");
  for (const reason of rejection) lines.push(`baseline rejected: ${reason}`);
  for (const mutation of MUTATIONS) {
    const outcome = mutationOutcome(files, mutation);
    if (outcome.caught) {
      lines.push(`caught ${mutation.name}: ${outcome.diagnostic}`);
    } else {
      failures.push(outcome.diagnostic);
    }
  }
  return { failures, lines };
}

// ---- judging a run ------------------------------------------------------------------------------

export interface Verdict {
  pass: boolean;
  failures: string[];
  summary: Record<string, unknown>;
}

function textAt(root: unknown, path: Path): string {
  const value = at(root, path);
  if (typeof value !== "string" || value === "") fault(`it has no ${path.join(".")}`);
  return value;
}

function countAt(root: unknown, path: Path): number {
  const value = at(root, path);
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    fault(`it has no count at ${path.join(".")}`);
  }
  return value;
}

/** The run manifest's record of the port file LABEL: its port, and whether a held-port.py keeper
 *  of that file held its socket. */
function keptPort(root: unknown, label: string): { port: number; kept: boolean } {
  const entries = at(root, ["discovery", "ports"]);
  const list: unknown[] = Array.isArray(entries) ? entries : [];
  const index = list.findIndex((entry) => asObject(entry)?.label === label);
  if (index < 0) fault(`it has no discovery.ports entry ${label}`);
  const producer = at(root, ["discovery", "ports", index, "producer"]);
  return {
    port: countAt(root, ["discovery", "ports", index, "port"]),
    kept: producer !== undefined && producer !== null,
  };
}

interface RunFacts {
  maxPayload: number;
  ladderStep: number;
  independent: IndependentDiscovery;
  keepers: { listener: boolean; dispatch: boolean };
  natsdLaunched: boolean;
}

/** What the run's manifest records of its discovery by reads other than the banner, the port files
 *  and natsd's log. */
function runFactsOf(root: unknown): RunFacts {
  if (at(root, ["schema"]) !== RUN_SCHEMA) fault(`it is no ${RUN_SCHEMA} manifest`);
  const evidenceDir = textAt(root, ["command", "harness", "env", "SESSION_DELIVERY_EVIDENCE_DIR"]);
  const listener = keptPort(root, "keep-listener-shared");
  const dispatch = keptPort(root, "keep-dispatch");
  const maxPayload = countAt(root, ["constants", "max_payload"]);
  return {
    maxPayload,
    ladderStep: countAt(root, ["constants", "ladder_step"]),
    independent: {
      piSession: textAt(root, ["clients", "pi", "session_id"]),
      ccSession: textAt(root, ["clients", "cc", "session_id"]),
      piTranscript: textAt(root, ["clients", "pi", "transcript"]),
      ccConfigDir: `${evidenceDir}/sessions/cc/config`,
      ccTranscript: textAt(root, ["clients", "cc", "transcript"]),
      evidenceDir,
      harnessPid: countAt(root, ["harness", "pid"]),
      listenerPort: listener.port,
      dispatchPort: dispatch.port,
      natsdClientPort: countAt(root, ["discovery", "natsd", "client_port"]),
      natsdMonitorPort: countAt(root, ["discovery", "natsd", "monitor_port"]),
      maxPayload,
    },
    keepers: { listener: listener.kept, dispatch: dispatch.kept },
    natsdLaunched: at(root, ["discovery", "natsd", "launch_matches"]) === true,
  };
}

/** What the run's manifest records of LABEL's session from its inputs and its stream reads. */
function runClientOf(root: unknown, label: Label): ClientFacts {
  const path = (...rest: string[]): Path => ["clients", label, ...rest];
  return {
    label,
    sessionId: textAt(root, path("session_id")),
    subject: textAt(root, path("subject")),
    consumer: textAt(root, path("consumer")),
    stream: textAt(root, path("stream")),
    injectEventId: textAt(root, path("inject", "event_id")),
    injectSeq: countAt(root, path("stored", "inject-stored", "seq")),
    injectBytes: countAt(root, path("inject", "bytes")),
    laterText: textAt(root, path("later", "text")),
    laterSeq: countAt(root, path("stored", "later-stored", "seq")),
    laterEventId: textAt(root, path("later", "delivered", "event_id")),
    calibrationLine: textAt(root, path("calibration", "first_line")),
    probeLine: textAt(root, path("probe_first_line")),
  };
}

/** The probes the run sent LABEL's session, in the order it sent them. */
function runProbesOf(root: unknown, label: Label): ProbeFacts[] {
  const list = at(root, ["clients", label, "probes"]);
  if (!Array.isArray(list)) fault(`it has no clients.${label}.probes`);
  return list.map((_: unknown, index: number) => {
    const path = (key: string): Path => ["clients", label, "probes", index, key];
    return {
      name: textAt(root, path("answer_prefix")),
      index: countAt(root, path("index")),
      dataBytes: countAt(root, path("data_bytes")),
      physicalBytes: countAt(root, path("physical_bytes")),
      relayFrameBytes: countAt(root, path("relay_frame_bytes")),
    };
  });
}

/** Every criterion of one session; returns what the verdict's summary keeps of it. */
function judgeClient(
  r: Reader,
  root: unknown,
  facts: ClientFacts,
  run: RunFacts,
  failures: string[]
): Record<string, unknown> {
  const label = facts.label;
  const stem = `${label}/stored-publish`;
  const publish = r.read(stem, () => {
    return parseStoredPublish(r.text(`${stem}.stdout`), r.text(`${stem}.stderr`));
  });
  if (publish !== null) failures.push(...storedPublishFailures(publish, facts));
  const later = r.read(`${label}/later-send`, () => httpOf(r, `${label}/later-send`));
  if (later !== null) failures.push(...laterSendFailures(answerFacts(later), facts));
  const stored = r.parsed(`${label}/later-stored.json`, parseStreamGet);
  if (stored !== null) failures.push(...laterStoredFailures(stored, facts));
  const consumers: [string, "before" | "injection" | "later message"][] = [
    ["consumer-before", "before"],
    ["consumer-after-later", "injection"],
    ["consumer-after-probes", "later message"],
  ];
  const floors: Record<string, number | null> = {};
  for (const [phase, passes] of consumers) {
    const name = `${label}/${phase}.json`;
    const info = r.parsed(name, parseConsumerInfo);
    floors[phase] = info?.ackFloorStreamSeq ?? null;
    if (info === null) continue;
    if (passes === "before") {
      failures.push(...consumerBeforeFailures(name, info, facts));
    } else {
      failures.push(...consumerAfterFailures(name, info, facts, passes));
    }
  }
  const transcript = transcriptOf(r, `snapshots/${label}.after-probes.jsonl`, facts);
  if (transcript !== null) failures.push(...transcriptFailures(facts, transcript));
  const probes = r.read(`${MANIFEST} (${label}'s probes)`, () => runProbesOf(root, label)) ?? [];
  const answers = probes.map((probe) => r.read(probe.name, () => httpOf(r, probe.name)));
  failures.push(...probeLadderFailures(label, probes, answers, run.maxPayload, run.ladderStep));
  return {
    session_id: facts.sessionId,
    transcript,
    ack_floors: floors,
    probes: probes.map((probe, index) => ({
      probe: probe.name,
      data_bytes: probe.dataBytes,
      status: answers[index]?.status ?? null,
      refusal: answers[index]?.refusal ?? null,
    })),
  };
}

function verdictOf(failures: string[], summary: Record<string, unknown>): Verdict {
  const unique = [...new Set(failures)];
  return { pass: unique.length === 0, failures: unique, summary };
}

const RUN_HEALTHZ: readonly [string, HealthzKind][] = [
  ["discovery/listener-shared-healthz.body", "listener"],
  ["discovery/dispatch-healthz.body", "dispatch"],
  ["discovery/natsd-healthz.body", "natsd"],
];

/** The verdict of the run that DIR holds, against every criterion of the live check. */
export function judgeRun(dir: string): Verdict {
  const failures: string[] = [];
  const summary: Record<string, unknown> = { run: dir };
  const r = makeReader((name) => fileIn(dir, name), {}, failures);
  const root = r.parsed(MANIFEST, (text) => objectOf(parseJson(text, MANIFEST), MANIFEST));
  if (root === null) return verdictOf(failures, summary);
  summary.mode = at(root, ["mode"]) ?? null;
  summary.sources = at(root, ["sources"]) ?? null;
  if (at(root, ["complete"]) !== true) {
    failures.push(`the run did not complete: ${JSON.stringify(at(root, ["failure"]) ?? null)}`);
  }
  const run = r.read(MANIFEST, () => runFactsOf(root));
  if (run === null) return verdictOf(failures, summary);
  if (!run.keepers.listener) failures.push("no held-port.py keeper held listener shared's port");
  if (!run.keepers.dispatch) failures.push("no held-port.py keeper held Dispatch's port");
  if (!run.natsdLaunched) {
    failures.push("natsd's two ports were not held by the one natsd the harness launches");
  }
  const listenerFile = "discovery/ports/keep-listener-shared.port";
  const dispatchFile = "discovery/ports/keep-dispatch.port";
  const found: Discovered = {
    banner: r.parsed("serve.stdout", parseServeBanner),
    listenerPort: r.read(listenerFile, () => parsePortFile(r.file(listenerFile))),
    dispatchPort: r.read(dispatchFile, () => parsePortFile(r.file(dispatchFile))),
    natsd: r.parsed("discovery/natsd.log", parseNatsdLog),
    sessions: r.parsed("discovery/sessions.body", parseSessions),
    varz: r.parsed("discovery/natsd-varz.body", parseNatsdVarz),
  };
  failures.push(...checkDiscoveryAgreement(found, run.independent));
  for (const [name, kind] of RUN_HEALTHZ) {
    const health = r.parsed(name, (text) => parseHealthz(kind, text));
    if (health !== null && !healthzHealthy(health)) {
      failures.push(`${name}: ${kind} answered /healthz ${JSON.stringify(health)}, not healthy`);
    }
  }
  const clients: ClientFacts[] = [];
  for (const label of LABELS) {
    const facts = r.read(`${MANIFEST} (${label})`, () => runClientOf(root, label));
    if (facts !== null) clients.push(facts);
  }
  const phases: [string, string][] = [
    ["snapshots/listener-shared.after-later.log", "after the later message"],
    ["snapshots/listener-shared.after-probes.log", "after the probes"],
  ];
  for (const [name, phase] of phases) {
    const shared = r.parsed(name, parseSharedListenerLog);
    if (shared !== null) failures.push(...sharedLogFailures(shared, clients, phase));
  }
  const sessions: Record<string, unknown> = {};
  for (const facts of clients) sessions[facts.label] = judgeClient(r, root, facts, run, failures);
  summary.sessions = sessions;
  return verdictOf(failures, summary);
}

// ---- the command line ---------------------------------------------------------------------------

const USAGE = "usage: relay-too-large-parser.ts --check-fixtures <dir> | --judge <run-dir>\n";

function main(args: string[]): number {
  const [mode, dir] = args;
  const known = mode === "--check-fixtures" || mode === "--judge";
  if (args.length !== 2 || !known || !statSync(dir, { throwIfNoEntry: false })?.isDirectory()) {
    process.stderr.write(USAGE);
    return 2;
  }
  if (mode === "--check-fixtures") {
    const check = checkFixtures(dir);
    for (const line of check.lines) process.stdout.write(`${line}\n`);
    for (const failure of check.failures) process.stdout.write(`FAIL ${failure}\n`);
    if (check.failures.length > 0) {
      process.stdout.write(`FAIL: ${check.failures.length} faults in the fixtures of ${dir}\n`);
      return 1;
    }
    const caught = check.lines.filter((line) => line.startsWith("caught ")).length;
    process.stdout.write(
      `PASS: the head's fixtures pass, the baseline's are rejected, and all ${caught} mutations are caught\n`
    );
    return 0;
  }
  const verdict = judgeRun(dir);
  const path = join(dir, "verdict.json");
  writeFileSync(path, `${JSON.stringify(verdict, null, 2)}\n`);
  for (const failure of verdict.failures) process.stdout.write(`FAIL ${failure}\n`);
  if (!verdict.pass) {
    process.stdout.write(`FAIL: ${verdict.failures.length} criteria fail; see ${path}\n`);
    return 1;
  }
  process.stdout.write(`PASS: both sessions meet every criterion of c-real-sessions (${path})\n`);
  return 0;
}

if (import.meta.main) process.exitCode = main(process.argv.slice(2));
