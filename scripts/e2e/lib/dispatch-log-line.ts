export interface DispatchLogLine {
  readonly severity: string;
  readonly message: string;
  readonly fields: Readonly<Record<string, unknown>>;
}

export function dispatchJsonLogLine(line: string): DispatchLogLine | undefined {
  const { severity, message, ...fields } = jsonObject(line) ?? {};
  return typeof severity === "string" && typeof message === "string"
    ? { fields, message, severity }
    : undefined;
}

export function dispatchLogLine(line: string): DispatchLogLine | undefined {
  if (line.startsWith("{")) return dispatchJsonLogLine(line) ?? slogLine(jsonObject(line) ?? {});
  if (!SLOG_TEXT_LINE.test(line)) return undefined;
  const fields: Record<string, string> = Object.create(null);
  for (const [, key, value] of line.matchAll(SLOG_TEXT_FIELD)) {
    if (key === undefined || value === undefined) continue;
    if (Object.hasOwn(fields, key)) return undefined;
    fields[key] = value.startsWith('"') ? goQuoted(value) : value;
  }
  return slogLine(fields);
}

const TEXT_VALUE = String.raw`(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?`;
const SLOG_TEXT_LINE = new RegExp(
  `^time=${TEXT_VALUE} level=${TEXT_VALUE} msg=${TEXT_VALUE}(?: [^ "=]+=${TEXT_VALUE})* ?$`
);
const SLOG_TEXT_FIELD = new RegExp(`(?:^| )([^ "=]+)=(${TEXT_VALUE})`, "g");

function jsonObject(line: string): Readonly<Record<string, unknown>> | undefined {
  if (!line.startsWith("{")) return undefined;
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return undefined;
  }
  return typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
    ? (parsed as Record<string, unknown>)
    : undefined;
}

function slogLine(line: Readonly<Record<string, unknown>>): DispatchLogLine | undefined {
  const { level, msg, ...fields } = line;
  if (typeof level !== "string" || typeof msg !== "string") return undefined;
  return { fields, message: msg, severity: level === "WARN" ? "WARNING" : level };
}

export function wholeNumber(value: unknown): number | undefined {
  const number = typeof value === "string" && /^\d+$/u.test(value) ? Number(value) : value;
  return typeof number === "number" && Number.isSafeInteger(number) && number >= 0
    ? number
    : undefined;
}

function goQuoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value.slice(1, -1);
  }
}

const REFUSAL_WARNING_TOPIC = /agent|frame|stream/i;
const DAMAGED_ERROR = /(?<!\\)"(?:level|severity)"\s*:\s*"ERROR"|\blevel=(?:"ERROR"|ERROR\b)/;
const DAMAGED_WARNING =
  /(?<!\\)"(?:level|severity)"\s*:\s*"WARN(?:ING)?"|\blevel=(?:"WARN(?:ING)?"|WARN(?:ING)?\b)/;
const DAMAGED_STATUS =
  /(?<!\\)"status"\s*:\s*(?:"[45]\d\d"|[45]\d\d\b)|\bstatus=(?:"[45]\d\d"|[45]\d\d\b)/;

function refusedStatus(value: unknown): boolean {
  const status = wholeNumber(value);
  return status !== undefined && status >= 400 && status <= 599;
}

export function dispatchLogLineRefusal(line: string): boolean {
  const parsed = dispatchLogLine(line);
  if (parsed !== undefined) {
    return (
      parsed.severity === "ERROR" ||
      (parsed.severity === "WARNING" && REFUSAL_WARNING_TOPIC.test(line)) ||
      refusedStatus(parsed.fields.status)
    );
  }
  return (
    DAMAGED_ERROR.test(line) ||
    (DAMAGED_WARNING.test(line) && REFUSAL_WARNING_TOPIC.test(line)) ||
    DAMAGED_STATUS.test(line)
  );
}
