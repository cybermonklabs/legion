export interface DispatchLogLine {
  readonly severity: string;
  readonly message: string;
  readonly fields: Readonly<Record<string, unknown>>;
}

export function dispatchJsonLogLine(line: string): DispatchLogLine | undefined {
  return dispatchLogLine(line);
}

export function dispatchLogLine(line: string): DispatchLogLine | undefined {
  if (line.startsWith("{")) return jsonLogLine(line);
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
