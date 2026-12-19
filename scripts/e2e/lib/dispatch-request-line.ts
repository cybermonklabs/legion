/** The message of the line Dispatch's server writes for each request it served. The
 *  previous-shared-token warning's message starts with the same words, so it is matched whole. */
const REQUEST_MESSAGE = "dispatch: request";

// A field of slog's text line: its key, and its value, whole where slog quoted it, so a field that a
// quoted value such as a user agent seems to hold is never one of the line's.
const TEXT_FIELD = /(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)/g;

/**
 * The members of `line`, one line of Dispatch's log, by name where it is the line of a request the
 * server served, and undefined for any other line. The server writes that line as one JSON object,
 * its message the member `message` and its numbers JSON numbers (cmd/dispatch's README, "Access
 * log"), while its other lines stay slog's text. A build before that form, which a rollback or a
 * reference run of an older commit runs, wrote it as slog's text line, its message `msg` and every
 * value text: such a line is read field by field, so a log that holds both forms reads each.
 */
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

/** `value`, a member of a request line (`dispatchRequestLine`), as a whole number: the JSON line's
 *  number or the text line's digits; undefined for anything else. */
export function requestNumber(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isSafeInteger(value) ? value : undefined;
  return typeof value === "string" && /^\d+$/.test(value) ? Number(value) : undefined;
}

// Go quotes a value with escapes JSON lacks; such a value stays as slog wrote it.
function unquoted(value: string): string {
  try {
    return JSON.parse(value) as string;
  } catch {
    return value;
  }
}
