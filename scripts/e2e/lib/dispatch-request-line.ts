const REQUEST_MESSAGE = "dispatch: request";

const TEXT_FIELD = /(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)/g;
const JSON_MEMBER = /(?<!\\)"([^"\\]+)":("(?:[^"\\]|\\.)*"|[^",{}[\]]+)/g;

export function dispatchRequestLine(line: string): Record<string, unknown> | undefined {
  if (jsonObject(line) !== undefined) return wholeRequestLine(line);
  const left = line.endsWith("}") ? membersOf(line, JSON_MEMBER, jsonValue) : {};
  return left.message === REQUEST_MESSAGE ? left : textRequest(line);
}

export function wholeRequestLine(line: string): Record<string, unknown> | undefined {
  if (!line.startsWith("{")) return textRequest(line);
  const json = jsonObject(line);
  return json?.message === REQUEST_MESSAGE ? json : undefined;
}

function textRequest(line: string): Record<string, unknown> | undefined {
  const text = membersOf(line, TEXT_FIELD, (value) =>
    value.startsWith('"') ? jsonValue(value) : value
  );
  return text.msg === REQUEST_MESSAGE ? text : undefined;
}

function jsonObject(line: string): Record<string, unknown> | undefined {
  const json = line.startsWith("{") ? jsonValue(line) : undefined;
  return typeof json === "object" ? (json as Record<string, unknown>) : undefined;
}

function membersOf(
  line: string,
  member: RegExp,
  read: (value: string) => unknown
): Record<string, unknown> {
  const members: Record<string, unknown> = {};
  for (const [, key, value] of line.matchAll(member)) {
    if (key !== undefined && value !== undefined) members[key] = read(value);
  }
  return members;
}

export function requestNumber(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isSafeInteger(value) ? value : undefined;
  return typeof value === "string" && /^\d+$/.test(value) ? Number(value) : undefined;
}

function jsonValue(value: string): unknown {
  try {
    return JSON.parse(value);
  } catch {
    return value;
  }
}
