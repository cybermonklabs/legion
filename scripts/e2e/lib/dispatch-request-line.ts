const REQUEST_MESSAGE = "dispatch: request";

const TEXT_FIELD = /(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)/g;

export function dispatchRequestLine(line: string): Record<string, unknown> | undefined {
  if (line.startsWith("{")) {
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      return undefined;
    }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return undefined;
    const json = parsed as Record<string, unknown>;
    return json.message === REQUEST_MESSAGE ? json : undefined;
  }
  const members: Record<string, unknown> = {};
  for (const [, key, value] of line.matchAll(TEXT_FIELD)) {
    if (key === undefined || value === undefined) continue;
    members[key] = value.startsWith('"') ? unquoted(value) : value;
  }
  return members.msg === REQUEST_MESSAGE ? members : undefined;
}

export function requestNumber(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isSafeInteger(value) ? value : undefined;
  return typeof value === "string" && /^\d+$/.test(value) ? Number(value) : undefined;
}

export function paneWriteCredential(value: unknown): boolean {
  return value === "shared-token" || (typeof value === "string" && /^broker-token:\S+$/.test(value));
}

function unquoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value;
  }
}
