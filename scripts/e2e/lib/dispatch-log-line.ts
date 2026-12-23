// The one reader of the lines a Dispatch server writes to stderr that the drivers under scripts/e2e
// and their libraries share (scripts/e2e/docs/lib/dispatch-log-line.md). A line takes one of three
// forms: slog's text line (`time=… level=… msg="…" key=value`, a value with a space quoted as Go
// quotes it), slog's JSON object (`time`, `level`, `msg`, then each attribute) and the JSON object
// of packages/envoy/internal/logging's NewCloudHandler (`time`, `severity`, `message`, then each
// attribute). The server's default logger writes slog's text and its writers with handlers of their
// own write slog's JSON; a build that logs through NewCloudHandler writes the Cloud form. Both
// readers take every form.

/** One line of Dispatch's log: its severity, its message and its other fields. */
export interface DispatchLogLine {
  /** The line's level by Cloud Logging's name: DEBUG, INFO, WARNING or ERROR. */
  readonly severity: string;
  readonly message: string;
  /** Every other field: a JSON line's values as JSON gives them, a text line's as strings. */
  readonly fields: Readonly<Record<string, unknown>>;
}

/** A line of this tree's own server, as `dispatchLogLine` reads it: the server writes slog's text
 *  and its writers with handlers of their own slog's JSON, so this reader takes every form. */
export function dispatchJsonLogLine(line: string): DispatchLogLine | undefined {
  return dispatchLogLine(line);
}

/** A line in any form a Dispatch writes, its level named as Cloud Logging names it (slog's WARN is
 *  WARNING): a JSON object with a string `severity` and `message`, one with a string `level` and
 *  `msg`, or slog's text line, which opens with `time=`, `level=` and `msg=`. Undefined for any
 *  other line, another program's line that holds a `key=value`, a text line with a field slog does
 *  not write, a text line that writes a key twice, a JSON value that is no object and a line still
 *  being written among them. */
export function dispatchLogLine(line: string): DispatchLogLine | undefined {
  if (line.startsWith("{")) return jsonLogLine(line);
  if (!SLOG_TEXT_LINE.test(line)) return undefined;
  // Go's dispatchlog.TextLine refuses a key written twice, so an attribute named msg cannot stand
  // in for the message; a null prototype keeps `__proto__` an ordinary key that this check sees.
  const fields: Record<string, string> = Object.create(null);
  for (const [, key, value] of line.matchAll(SLOG_TEXT_FIELD)) {
    if (key === undefined || value === undefined) continue;
    if (Object.hasOwn(fields, key)) return undefined;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  return slogLine(fields);
}

// Validate the whole line before collecting fields so a malformed quoted value cannot become a
// valid prefix and leave the rest unread.
const TEXT_VALUE = String.raw`(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?`;
const SLOG_TEXT_LINE = new RegExp(
  `^time=${TEXT_VALUE} level=${TEXT_VALUE} msg=${TEXT_VALUE}(?: [^ "=]+=${TEXT_VALUE})* ?$`
);
const SLOG_TEXT_FIELD = new RegExp(`(?:^| )([^ "=]+)=(${TEXT_VALUE})`, "g");

function jsonLogLine(line: string): DispatchLogLine | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return undefined;
  const { severity, message, ...fields } = parsed as Record<string, unknown>;
  if (typeof severity === "string" && typeof message === "string") {
    return { fields, message, severity };
  }
  return slogLine(parsed as Record<string, unknown>);
}

/** The fields of a line in one of slog's forms, its `msg` as the message and its `level` as the
 *  severity. */
function slogLine(line: Readonly<Record<string, unknown>>): DispatchLogLine | undefined {
  const { level, msg, ...fields } = line;
  if (typeof level !== "string" || typeof msg !== "string") return undefined;
  return { fields, message: msg, severity: level === "WARN" ? "WARNING" : level };
}

/** The whole number a line's field holds, a JSON line's number or a text line's decimal digits, at
 *  most Number.MAX_SAFE_INTEGER; undefined for any other value, a negative or fractional number
 *  among them. */
export function wholeNumber(value: unknown): number | undefined {
  const number = typeof value === "string" && /^\d+$/u.test(value) ? Number(value) : value;
  return typeof number === "number" && Number.isSafeInteger(number) && number >= 0
    ? number
    : undefined;
}

/** A value slog quoted as Go quotes it, unquoted; one with an escape JSON lacks keeps its text. */
function goQuoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value.slice(1, -1);
  }
}
