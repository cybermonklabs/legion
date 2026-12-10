// The readers of the live check of a message too large to relay
// (scripts/e2e/relay-too-large-sessions.sh). Each reader below takes one external format, and these
// are all the formats the check reads: the harness's serve banner, a held-port.py port file,
// natsd's log, a curl -D header block and its JSON body, natscli's publish output,
// `nats consumer info --json`, `nats stream get --json`, GET /v1/sessions, natsd's /varz, the three
// /healthz bodies, both clients' transcripts and listener shared's log, each with its fixture
// (scripts/e2e/testdata/relay-too-large/). A reader throws a ParseError naming the fault.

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

export type Label = "pi" | "cc";
export const LABELS: readonly Label[] = ["pi", "cc"];

/** A fault in what a reader was given: why it is not the reader's format. */
class ParseError extends Error {}

export function fault(message: string): never {
  throw new ParseError(message);
}

export function reasonOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function parseJson(text: string, what: string): unknown {
  try {
    return JSON.parse(text);
  } catch (error) {
    throw new ParseError(`${what} is not JSON: ${reasonOf(error)}`);
  }
}

export function asObject(value: unknown): Record<string, unknown> | null {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

export function objectOf(value: unknown, what: string): Record<string, unknown> {
  const object = asObject(value);
  if (object === null) fault(`${what} is not a JSON object`);
  return object;
}

export function textOf(record: Record<string, unknown>, key: string, what: string): string {
  const value = record[key];
  if (typeof value !== "string" || value === "") fault(`${what} has no ${key}`);
  return value;
}

export function countOf(record: Record<string, unknown>, key: string, what: string): number {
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

export type Path = readonly (string | number)[];

/** The value at PATH of a parsed JSON document, or undefined where there is none. */
export function at(root: unknown, path: Path): unknown {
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
export function endedLines(text: string): string[] {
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
export const BANNER = {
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
export const NATSD_CLIENT = /Listening for client connections on \S*:([0-9]+)/;
export const NATSD_MONITOR = /Starting http monitor on \S*:([0-9]+)/;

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
