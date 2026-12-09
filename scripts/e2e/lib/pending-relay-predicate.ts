import { readFileSync, writeFileSync } from "node:fs";

// The predicate that scripts/e2e/pending-relay-predicate.sh runs over Dispatch's request lines.
// It reads the line of each request of the two pending relays, GET /api/v1/credential-requests and
// GET /api/v2/credential-requests, and judges what the line says the relay read of the secrets
// broker: pending_rows, pending_pages and pending_continuation_left
// (packages/envoy/internal/dispatch/accesslog, NotePendingTraversal).
// scripts/e2e/docs/pending-relay-predicate.md says what it reads, prints and exits.
//
//   bun scripts/e2e/lib/pending-relay-predicate.ts --input <file> \
//     [--expected-rows <n> --expected-pages <n>] [--redacted-out <file>]
//
// It prints one JSON object on stdout. Nothing it prints or writes holds a caller, an address, a
// peer, a user agent, a host, a path or any other text of the input but the fields it judges.

const USAGE =
  "usage: scripts/e2e/pending-relay-predicate.sh --input <file> [--expected-rows <n> --expected-pages <n>] [--redacted-out <file>]";

/** The message of the one line Dispatch writes for each request (accesslog.Message). */
const REQUEST_MESSAGE = "dispatch: request";

/** The fields a record must hold, with these values exactly, to be a pending relay's line. */
const SELECTORS: ReadonlyArray<readonly [string, readonly string[]]> = [
  ["method", ["GET"]],
  ["route", ["/api/v1/credential-requests", "/api/v2/credential-requests"]],
];

/** The three fields a relay's line carries once it noted what it read of the broker. */
const TRAVERSAL = ["pending_rows", "pending_pages", "pending_continuation_left"] as const;
type TraversalField = (typeof TRAVERSAL)[number];

/** Every field the predicate reads of a text line: a line that holds one twice is unreadable. */
const READ_FIELDS: readonly string[] = ["time", "msg", "method", "route", "status", ...TRAVERSAL];

type ViolationReason =
  | "status_409"
  | "fields_absent"
  | "field_absent"
  | "bad_type"
  | "no_pages"
  | "continuation_left"
  | "rows_mismatch"
  | "pages_mismatch";

type EvidenceReason =
  | "input_unreadable"
  | "json_unparsed"
  | "text_cut"
  | "text_not_fields"
  | "field_repeated"
  | "record_incomplete"
  | "status_unreadable";

interface Violation {
  record: number;
  reason: ViolationReason;
  field?: TraversalField;
}

interface EvidenceFailure {
  record: number | null;
  reason: EvidenceReason;
  code?: string;
}

interface Expected {
  rows: number;
  pages: number;
}

/** One field's value as the input wrote it: a token of a slog text line, or a JSON value. */
type Value = { text: string; quoted: boolean } | { json: unknown };
type Fields = Map<string, Value>;

/** What one record is: no pending relay's line, a line the predicate cannot read, or one it judges. */
type Outcome =
  | { kind: "skipped" }
  | { kind: "unreadable"; reason: EvidenceReason }
  | { kind: "selected"; fields: Fields; time: string | undefined };

const skipped: Outcome = { kind: "skipped" };
const unreadable = (reason: EvidenceReason): Outcome => ({ kind: "unreadable", reason });

class UsageError extends Error {}

const GO_ESCAPES: Readonly<Record<string, string>> = {
  a: "\x07",
  b: "\b",
  f: "\f",
  n: "\n",
  r: "\r",
  t: "\t",
  v: "\v",
  "\\": "\\",
  '"': '"',
  "'": "'",
};

/** The digits of each numeric escape of Go's strconv.Quote: \xHH, \uHHHH and \UHHHHHHHH. */
const GO_HEX_WIDTHS: Readonly<Record<string, number>> = { x: 2, u: 4, U: 8 };

/**
 * A quoted value of a slog text line, decoded whole. slog's text handler writes it as Go's
 * strconv.Quote does, whose \x, \U and octal escapes JSON has not; a \x or octal byte decodes to
 * the character of that number, which is enough for the ASCII values the predicate compares.
 * Undefined for an escape Go never writes.
 */
function goUnquote(quoted: string): string | undefined {
  let out = "";
  for (let at = 1; at < quoted.length - 1; at++) {
    if (quoted[at] !== "\\") {
      out += quoted[at];
      continue;
    }
    const escaped = quoted[++at];
    if (escaped === undefined) return undefined;
    if (Object.hasOwn(GO_ESCAPES, escaped)) {
      out += GO_ESCAPES[escaped];
      continue;
    }
    const width = GO_HEX_WIDTHS[escaped];
    let code: number;
    if (width !== undefined) {
      const digits = quoted.slice(at + 1, at + 1 + width);
      if (digits.length !== width || !/^[0-9a-fA-F]+$/.test(digits)) return undefined;
      code = Number.parseInt(digits, 16);
      at += width;
    } else {
      const digits = quoted.slice(at, at + 3);
      if (!/^[0-7]{3}$/.test(digits)) return undefined;
      code = Number.parseInt(digits, 8);
      at += 2;
    }
    if (code > 0x10ffff) return undefined;
    out += String.fromCodePoint(code);
  }
  return out;
}

function stringOf(value: Value | undefined): string | undefined {
  if (value === undefined) return undefined;
  if ("json" in value) return typeof value.json === "string" ? value.json : undefined;
  return value.quoted ? goUnquote(value.text) : value.text;
}

/** A non-negative whole number: a JSON integer, or an unquoted run of digits in text. */
function countOf(value: Value | undefined): number | undefined {
  if (value === undefined) return undefined;
  if ("json" in value) {
    const { json } = value;
    return typeof json === "number" && Number.isSafeInteger(json) && json >= 0 ? json : undefined;
  }
  if (value.quoted || !/^(?:0|[1-9][0-9]*)$/.test(value.text)) return undefined;
  const count = Number(value.text);
  return Number.isSafeInteger(count) ? count : undefined;
}

/** A JSON boolean, or an unquoted `true` or `false` in text. */
function flagOf(value: Value | undefined): boolean | undefined {
  if (value === undefined) return undefined;
  if ("json" in value) return typeof value.json === "boolean" ? value.json : undefined;
  if (value.quoted) return undefined;
  return value.text === "true" ? true : value.text === "false" ? false : undefined;
}

const INSTANT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/;

/** The record's time where it is an RFC 3339 instant; any other text stays out of the output. */
function instantOf(value: unknown): string | undefined {
  return typeof value === "string" && INSTANT.test(value) ? value : undefined;
}

/** Where a text line's fields stop before its end, or null where every token is a whole field. */
type Stop = { cutIn: string; partial: string } | { notAField: true } | null;

interface TextLine {
  fields: Fields;
  /** Each key the line holds more than once. */
  repeated: Set<string>;
  /** The key of the last field read whole. */
  last: string | undefined;
  stop: Stop;
}

const KEY = /[^\s="]+=/y;
const BARE = /[^\s"]*/y;

/**
 * The whole fields of one slog text line, left to right: each `key=value`, where a value is a
 * run of bytes with no space and no quote, or a quoted value read to its closing quote, so no
 * field is ever found inside another field's value. The read stops at a quoted value with no
 * closing quote (a cut line), and at text that is no field.
 */
function textLine(line: string): TextLine {
  const fields: Fields = new Map();
  const repeated = new Set<string>();
  let last: string | undefined;
  let at = 0;
  const stopped = (stop: Stop): TextLine => ({ fields, repeated, last, stop });
  for (;;) {
    while (line[at] === " " || line[at] === "\t") at++;
    if (at >= line.length) return stopped(null);
    KEY.lastIndex = at;
    const key = KEY.exec(line)?.[0].slice(0, -1);
    if (key === undefined) return stopped({ notAField: true });
    at = KEY.lastIndex;
    let value: Value;
    if (line[at] === '"') {
      let end = at + 1;
      while (end < line.length && line[end] !== '"') end += line[end] === "\\" ? 2 : 1;
      if (end >= line.length) return stopped({ cutIn: key, partial: line.slice(at + 1) });
      value = { text: line.slice(at, end + 1), quoted: true };
      at = end + 1;
    } else {
      BARE.lastIndex = at;
      value = { text: BARE.exec(line)?.[0] ?? "", quoted: false };
      at = BARE.lastIndex;
    }
    if (at < line.length && line[at] !== " " && line[at] !== "\t") {
      return stopped({ notAField: true });
    }
    if (fields.has(key)) repeated.add(key);
    else fields.set(key, value);
    last = key;
  }
}

/**
 * Whether the record's method and route are a pending relay's: "no" where a field read whole
 * rules it out, "unknown" where one is missing, or where a cut line's last field may be a cut
 * value of a selected one.
 */
function selection(fields: Fields, cutAfter: string | undefined): "yes" | "no" | "unknown" {
  let unknown = false;
  for (const [key, allowed] of SELECTORS) {
    const value = stringOf(fields.get(key));
    if (value !== undefined && allowed.includes(value)) continue;
    if (
      value === undefined ||
      (key === cutAfter && allowed.some((whole) => whole.startsWith(value)))
    ) {
      unknown = true;
      continue;
    }
    return "no";
  }
  return unknown ? "unknown" : "yes";
}

/**
 * One slog text line. A line whose message is no request line's is skipped; a request line that
 * is a pending relay's, or may be one, must be read whole, with its method, route and status:
 * a line cut before them, or inside a quoted value, is a line the predicate cannot judge.
 */
function textOutcome(line: string): Outcome {
  const { fields, repeated, last, stop } = textLine(line);
  const message = stringOf(fields.get("msg"));
  if (message === undefined) {
    const cutMessage =
      stop !== null &&
      "cutIn" in stop &&
      stop.cutIn === "msg" &&
      REQUEST_MESSAGE.startsWith(stop.partial);
    return cutMessage ? unreadable("text_cut") : skipped;
  }
  if (message !== REQUEST_MESSAGE) return skipped;
  const ending: EvidenceReason | null =
    stop === null
      ? fields.has("status")
        ? null
        : "text_cut"
      : "cutIn" in stop
        ? "text_cut"
        : "text_not_fields";
  const selected = selection(fields, ending === null ? undefined : last);
  if (selected === "no") return skipped;
  if (selected === "unknown") return unreadable(ending ?? "record_incomplete");
  if (ending !== null) return unreadable(ending);
  if (READ_FIELDS.some((key) => repeated.has(key))) return unreadable("field_repeated");
  return { kind: "selected", fields, time: instantOf(stringOf(fields.get("time"))) };
}

function objectOf(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

/** One JSON record: slog's JSON handler names its message `msg`, the Cloud handler `message`. */
function jsonRecordOutcome(record: Record<string, unknown>): Outcome {
  const fields: Fields = new Map(Object.entries(record).map(([key, json]) => [key, { json }]));
  const message = stringOf(fields.get("msg")) ?? stringOf(fields.get("message"));
  if (message !== REQUEST_MESSAGE) return skipped;
  const selected = selection(fields, undefined);
  if (selected === "no") return skipped;
  if (selected === "unknown") return unreadable("record_incomplete");
  return { kind: "selected", fields, time: instantOf(record.time) };
}

/**
 * One JSON value of the input: a Cloud Logging entry, whose `textPayload` is a slog text line and
 * whose `jsonPayload` is a JSON record, or a JSON record itself. An entry with neither, such as a
 * load balancer's, is skipped. An entry's `timestamp` stands in for a record that names no time.
 */
function jsonOutcome(value: unknown): Outcome {
  const object = objectOf(value);
  if (object === null) return skipped;
  let outcome: Outcome;
  if ("textPayload" in object) {
    if (typeof object.textPayload !== "string") return skipped;
    outcome = textOutcome(object.textPayload.trim());
  } else if ("jsonPayload" in object) {
    const payload = objectOf(object.jsonPayload);
    if (payload === null) return skipped;
    outcome = jsonRecordOutcome(payload);
  } else {
    return jsonRecordOutcome(object);
  }
  if (outcome.kind === "selected" && outcome.time === undefined) {
    return { ...outcome, time: instantOf(object.timestamp) };
  }
  return outcome;
}

/** What a 200 line misses of the traversal it must name, each miss with its field. */
function traversalMisses(fields: Fields, expected: Expected | null): Omit<Violation, "record">[] {
  if (TRAVERSAL.every((field) => !fields.has(field))) return [{ reason: "fields_absent" }];
  const misses: Omit<Violation, "record">[] = [];
  const read = <T>(
    field: TraversalField,
    typed: (value: Value) => T | undefined
  ): T | undefined => {
    const value = fields.get(field);
    if (value === undefined) {
      misses.push({ reason: "field_absent", field });
      return undefined;
    }
    const read = typed(value);
    if (read === undefined) misses.push({ reason: "bad_type", field });
    return read;
  };
  const rows = read("pending_rows", countOf);
  const pages = read("pending_pages", countOf);
  const left = read("pending_continuation_left", flagOf);
  if (pages === 0) misses.push({ reason: "no_pages" });
  if (left === true) misses.push({ reason: "continuation_left" });
  if (expected !== null && rows !== undefined && rows !== expected.rows) {
    misses.push({ reason: "rows_mismatch" });
  }
  if (expected !== null && pages !== undefined && pages !== expected.pages) {
    misses.push({ reason: "pages_mismatch" });
  }
  return misses;
}

interface Judgement {
  qualifying: number;
  statuses: Map<number, number>;
  skipped: number;
  violations: Violation[];
  evidence: EvidenceFailure[];
  projections: string[];
}

/**
 * Every record of the input judged. A document whose first byte that is no space is `[` is one
 * JSON array of records or entries; any other input is lines, each a JSON value where it starts
 * with `{` and a slog text line otherwise. A record's number is its line's, or its place in the
 * array, from 1.
 */
function judgeInput(input: string, expected: Expected | null, project: boolean): Judgement {
  const judgement: Judgement = {
    qualifying: 0,
    statuses: new Map(),
    skipped: 0,
    violations: [],
    evidence: [],
    projections: [],
  };
  const take = (record: number, outcome: Outcome) => {
    if (outcome.kind === "skipped") {
      judgement.skipped++;
      return;
    }
    if (outcome.kind === "unreadable") {
      judgement.evidence.push({ record, reason: outcome.reason });
      return;
    }
    const { fields, time } = outcome;
    const status = countOf(fields.get("status"));
    if (status === undefined) {
      judgement.evidence.push({ record, reason: "status_unreadable" });
      return;
    }
    judgement.statuses.set(status, (judgement.statuses.get(status) ?? 0) + 1);
    if (project) {
      judgement.projections.push(
        JSON.stringify({
          ...(time === undefined ? {} : { time }),
          method: stringOf(fields.get("method")),
          route: stringOf(fields.get("route")),
          status,
          pending_rows: countOf(fields.get("pending_rows")) ?? null,
          pending_pages: countOf(fields.get("pending_pages")) ?? null,
          pending_continuation_left: flagOf(fields.get("pending_continuation_left")) ?? null,
        })
      );
    }
    if (status === 409) {
      judgement.violations.push({ record, reason: "status_409" });
    } else if (status === 200) {
      const misses = traversalMisses(fields, expected);
      if (misses.length === 0) judgement.qualifying++;
      for (const miss of misses) judgement.violations.push({ record, ...miss });
    }
  };

  if (input.trimStart().startsWith("[")) {
    let document: unknown;
    try {
      document = JSON.parse(input);
    } catch {
      // The parser's message quotes the input, so it is never printed.
      judgement.evidence.push({ record: null, reason: "json_unparsed" });
      return judgement;
    }
    for (const [index, entry] of (document as unknown[]).entries()) {
      take(index + 1, jsonOutcome(entry));
    }
    return judgement;
  }
  input.split("\n").forEach((raw, index) => {
    const line = raw.trim();
    if (line === "") return;
    if (!line.startsWith("{")) {
      take(index + 1, textOutcome(line));
      return;
    }
    let value: unknown;
    try {
      value = JSON.parse(line);
    } catch {
      take(index + 1, unreadable("json_unparsed"));
      return;
    }
    take(index + 1, jsonOutcome(value));
  });
  return judgement;
}

interface Inputs {
  input: string;
  expected: Expected | null;
  redactedOut: string | null;
}

const FLAGS = ["--input", "--expected-rows", "--expected-pages", "--redacted-out"];

function inputsOf(argv: string[]): Inputs | "help" {
  if (argv.includes("--help") || argv.includes("-h")) return "help";
  const given = new Map<string, string>();
  for (let at = 0; at < argv.length; at += 2) {
    const flag = argv[at];
    if (flag === undefined || !FLAGS.includes(flag))
      throw new UsageError(`it takes no argument ${flag}`);
    if (given.has(flag)) throw new UsageError(`${flag} is given twice`);
    const value = argv[at + 1];
    if (value === undefined || value === "") throw new UsageError(`${flag} takes a value`);
    given.set(flag, value);
  }
  const input = given.get("--input");
  if (input === undefined) throw new UsageError("it needs --input");
  const count = (flag: string): number | undefined => {
    const value = given.get(flag);
    if (value === undefined) return undefined;
    if (!/^(?:0|[1-9][0-9]*)$/.test(value) || !Number.isSafeInteger(Number(value))) {
      throw new UsageError(`${flag} takes a whole number`);
    }
    return Number(value);
  };
  const rows = count("--expected-rows");
  const pages = count("--expected-pages");
  if ((rows === undefined) !== (pages === undefined)) {
    throw new UsageError("--expected-rows and --expected-pages are given together or not at all");
  }
  return {
    input,
    expected: rows === undefined || pages === undefined ? null : { rows, pages },
    redactedOut: given.get("--redacted-out") ?? null,
  };
}

function errorCode(error: unknown): string | undefined {
  const code = (error as { code?: unknown } | null)?.code;
  return typeof code === "string" && /^[A-Z0-9_]+$/.test(code) ? code : undefined;
}

/** The verdict's exit: 0 pass, 1 fail or evidence_failed, 2 usage, 3 pending. */
function pendingRelayPredicate(argv: string[]): number {
  let inputs: Inputs | "help";
  try {
    inputs = inputsOf(argv);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    process.stderr.write(`pending-relay-predicate: ${error.message}\n${USAGE}\n`);
    return 2;
  }
  if (inputs === "help") {
    process.stdout.write(`${USAGE}\n`);
    return 0;
  }

  let judgement: Judgement;
  let text: string | undefined;
  let unreadableInput: EvidenceFailure | undefined;
  try {
    text = readFileSync(inputs.input, "utf8");
  } catch (error) {
    const code = errorCode(error);
    unreadableInput = {
      record: null,
      reason: "input_unreadable",
      ...(code === undefined ? {} : { code }),
    };
  }
  if (text === undefined) {
    judgement = {
      qualifying: 0,
      statuses: new Map(),
      skipped: 0,
      violations: [],
      evidence: unreadableInput === undefined ? [] : [unreadableInput],
      projections: [],
    };
  } else {
    judgement = judgeInput(text, inputs.expected, inputs.redactedOut !== null);
  }

  if (inputs.redactedOut !== null) {
    try {
      writeFileSync(
        inputs.redactedOut,
        judgement.projections.map((projection) => `${projection}\n`).join("")
      );
    } catch (error) {
      const code = errorCode(error) ?? "an error with no code";
      process.stderr.write(`pending-relay-predicate: cannot write --redacted-out (${code})\n`);
      return 2;
    }
  }

  // A violation is a finding whatever the records the predicate could not read hold, so it
  // decides the verdict before an evidence failure does.
  const verdict =
    judgement.violations.length > 0
      ? "fail"
      : judgement.evidence.length > 0
        ? "evidence_failed"
        : judgement.qualifying > 0
          ? "pass"
          : "pending";
  const statuses = Object.fromEntries(
    [...judgement.statuses]
      .sort(([a], [b]) => a - b)
      .map(([status, count]) => [String(status), count])
  );
  process.stdout.write(
    `${JSON.stringify({
      verdict,
      qualifying_200: judgement.qualifying,
      statuses,
      skipped: judgement.skipped,
      violations: judgement.violations,
      evidence_failures: judgement.evidence,
      expected: inputs.expected,
    })}\n`
  );
  return verdict === "pass" ? 0 : verdict === "pending" ? 3 : 1;
}

if (import.meta.main) {
  try {
    process.exitCode = pendingRelayPredicate(process.argv.slice(2));
  } catch (error) {
    // An error's message may quote the input, so only its kind is printed.
    const kind = error instanceof Error ? error.name : typeof error;
    process.stderr.write(`pending-relay-predicate: stopped on an internal error (${kind})\n`);
    process.exitCode = 2;
  }
}
