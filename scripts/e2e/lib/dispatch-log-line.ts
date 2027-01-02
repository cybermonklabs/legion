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
  for (const [key, value] of textFields(line)) {
    if (Object.hasOwn(fields, key)) return undefined;
    fields[key] = value;
  }
  return slogLine(fields);
}

const TEXT_VALUE = String.raw`(?:"(?:[^"\\]|\\.)*"|[^" ][^ ]*)?`;
const SLOG_TEXT_LINE = new RegExp(
  `^time=${TEXT_VALUE} level=${TEXT_VALUE} msg=${TEXT_VALUE}(?: [^ "=]+=${TEXT_VALUE})* ?$`
);
const SLOG_TEXT_FIELD = new RegExp(`(?:^| )([^ "=]+)=(${TEXT_VALUE})`, "g");
// The lookahead lets a member begin at the quote that closed the one before it: another writer's line
// that was cut inside a string ends its string at the first quote of the line behind it.
const JSON_MEMBER = /(?<!\\)(?="([^"\\]+)":("(?:[^"\\]|\\.)*"|[^\s",{}[\]]+))/g;

export function textFields(line: string): [key: string, value: string][] {
  return Array.from(line.matchAll(SLOG_TEXT_FIELD), ([, key = "", value = ""]) => [
    key,
    value.startsWith('"') ? goQuoted(value) : value,
  ]);
}

export function damagedJsonMembers(line: string): [key: string, value: unknown][] {
  return Array.from(line.matchAll(JSON_MEMBER), ([, key = "", value = ""]) => [
    key,
    value.startsWith('"') ? goQuoted(value) : (wholeNumber(value) ?? value),
  ]);
}

export function jsonObject(line: string): Readonly<Record<string, unknown>> | undefined {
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
const DAMAGED_TEXT_ERROR = /\blevel=(?:"ERROR"|ERROR\b)/;
const DAMAGED_TEXT_WARNING = /\blevel=(?:"WARN(?:ING)?"|WARN(?:ING)?\b)/;
const DAMAGED_TEXT_STATUS = /\bstatus=(?:"[45]\d\d"|[45]\d\d\b)/;
// A text error whose message begins with } or ,, behind half a JSON line, reads as a JSON member and
// is not reported, and a request cut right behind a user agent that says status=500 is reported. The
// server writes neither line. Ending the lookahead with |$ too would lose an error cut right behind
// its msg=".
const JSON_TEXT_MEMBER = /(?<!\\)"[^"\\]+":"(?:[^"\\]|\\.)*"(?=[,}])/g;

function refusedStatus(value: unknown): boolean {
  const status = wholeNumber(value);
  return status !== undefined && status >= 400 && status <= 599;
}

export function dispatchLogLineRefusal(line: string): boolean {
  const parsed = dispatchLogLine(line);
  if (parsed !== undefined) {
    const { status } = parsed.fields;
    return (
      parsed.severity === "ERROR" ||
      (parsed.severity === "WARNING" && REFUSAL_WARNING_TOPIC.test(line)) ||
      refusedStatus(status)
    );
  }
  const members = damagedJsonMembers(line);
  const levels = members
    .filter(([key]) => key === "level" || key === "severity")
    .map(([, value]) => value);
  const text = line.replace(JSON_TEXT_MEMBER, "");
  return (
    levels.includes("ERROR") ||
    DAMAGED_TEXT_ERROR.test(text) ||
    ((levels.includes("WARN") || levels.includes("WARNING") || DAMAGED_TEXT_WARNING.test(text)) &&
      REFUSAL_WARNING_TOPIC.test(line)) ||
    members.some(([key, value]) => key === "status" && refusedStatus(value)) ||
    DAMAGED_TEXT_STATUS.test(text)
  );
}
