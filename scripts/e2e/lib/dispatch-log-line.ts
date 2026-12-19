// The one reader of the lines a Dispatch server writes to stderr that the drivers under scripts/e2e
// and their libraries share (scripts/e2e/docs/lib/dispatch-log-line.md). This tree's server writes
// each line as one JSON object of packages/envoy/internal/logging's NewCloudHandler (`time`,
// `severity`, `message`, then each attribute); an earlier build writes slog's text line
// (`time=… level=… msg="…" key=value`, a value with a space quoted as Go quotes it). A reader of
// this tree's own server reads the JSON form alone (`dispatchJsonLogLine`); one that can read the
// lines of another build, a baseline a drive runs beside the head or an older Dispatch a rig runs,
// reads both (`dispatchLogLine`).

/** One line of Dispatch's log: its severity, its message and its other fields. */
export interface DispatchLogLine {
  /** The line's level by Cloud Logging's name: DEBUG, INFO, WARNING or ERROR. */
  readonly severity: string;
  readonly message: string;
  /** Every other field: a JSON line's values as JSON gives them, a text line's as strings. */
  readonly fields: Readonly<Record<string, unknown>>;
}

/** A line in the form this tree's server writes it, one JSON object with a string `severity` and
 *  `message`; undefined for any other line: a text line, a JSON value that is no object, and a
 *  line still being written. */
export function dispatchJsonLogLine(line: string): DispatchLogLine | undefined {
  if (!line.startsWith("{")) return undefined;
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return undefined;
  const { severity, message, ...fields } = parsed as Record<string, unknown>;
  if (typeof severity !== "string" || typeof message !== "string") return undefined;
  return { fields, message, severity };
}

/** A line in either form a Dispatch writes: as `dispatchJsonLogLine` reads it, or slog's text
 *  line, its `level` named as Cloud Logging names it (slog's WARN is WARNING). Undefined for any
 *  other line. */
export function dispatchLogLine(line: string): DispatchLogLine | undefined {
  if (line.startsWith("{")) return dispatchJsonLogLine(line);
  const fields: Record<string, string> = {};
  for (const [, key, value] of line.matchAll(/(?:^| )([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)/g)) {
    if (key === undefined || value === undefined) continue;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  const { level, msg, ...rest } = fields;
  if (level === undefined || msg === undefined) return undefined;
  return { fields: rest, message: msg, severity: level === "WARN" ? "WARNING" : level };
}

/** A value slog quoted as Go quotes it, unquoted; one with an escape JSON lacks keeps its text. */
function goQuoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value.slice(1, -1);
  }
}
