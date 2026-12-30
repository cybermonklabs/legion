const REQUEST_MESSAGE = "dispatch: request";

const TEXT_FIELD = /(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)/g;
const JSON_MEMBER = /(?<!\\)"([^"\\]+)":("(?:[^"\\]|\\.)*"|[^",{}[\]]+)/g;

export function dispatchRequestLine(line: string): Record<string, unknown> | undefined {
  const json = jsonValue(line);
  if (typeof json === "object" && json !== null) {
    const members = json as Record<string, unknown>;
    return members.message === REQUEST_MESSAGE ? members : undefined;
  }
  const left = line.endsWith("}") ? membersOf(line, JSON_MEMBER, jsonValue) : {};
  if (left.message === REQUEST_MESSAGE) return left;
  const text = membersOf(line, TEXT_FIELD, (value) =>
    value.startsWith('"') ? jsonValue(value) : value
  );
  return text.msg === REQUEST_MESSAGE ? text : undefined;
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
