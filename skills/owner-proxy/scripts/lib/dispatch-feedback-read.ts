export type DispatchRead = (path: string) => Promise<unknown>;
export type JsonObject = Record<string, unknown>;

export function object(value: unknown, field: string): JsonObject {
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    throw new Error(`Invalid Dispatch ${field}: expected an object`);
  }
  return value as JsonObject;
}

export function text(value: unknown, field: string): string {
  if (typeof value !== "string") {
    throw new Error(`Invalid Dispatch ${field}: expected a string`);
  }
  return value;
}

export function integer(value: unknown, field: string, minimum = 1): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < minimum) {
    throw new Error(`Invalid Dispatch ${field}: expected an integer of at least ${minimum}`);
  }
  return value;
}

export function list(value: unknown, field: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`Invalid Dispatch ${field}: expected an array`);
  return value;
}

export function instant(value: unknown, field: string): string {
  const at = text(value, field);
  const parts = /^(.*:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/.exec(at);
  if (parts == null) throw new Error(`Invalid Dispatch ${field}: expected an RFC 3339 time`);
  const second = new Date(`${parts[1]}${parts[3]}`).toISOString().slice(0, -5);
  return `${second}.${(parts[2] ?? "").padEnd(9, "0")}Z`;
}

export async function readOffsetRows(
  read: DispatchRead,
  path: string,
  filters: Record<string, string> = {},
  collection: "rows" | "items" = "rows"
): Promise<JsonObject[]> {
  const rows: JsonObject[] = [];
  for (;;) {
    const offset = rows.length;
    const params = new URLSearchParams({ ...filters, limit: "200", offset: String(offset) });
    const target = `${path}?${params}`;
    const page = object(await read(target), target);
    const pageRows = list(page[collection], `${target} ${collection}`);
    const total = integer(page.total, `${target} total`, 0);
    if (page.offset !== offset || (pageRows.length === 0 && offset < total)) {
      throw new Error(`Invalid Dispatch offset page at ${target}`);
    }
    for (const row of pageRows) rows.push(object(row, `${path} row`));
    if (rows.length >= total) return rows;
  }
}

export async function readDismissedRows(read: DispatchRead): Promise<JsonObject[]> {
  const path = "/api/v1/me/replies?state=dismissed&kind=reply,agent";
  const rows: JsonObject[] = [];
  const seen = new Set<string>();
  let cursor = "";
  do {
    const target = cursor === "" ? path : `${path}&cursor=${encodeURIComponent(cursor)}`;
    const page = object(await read(target), target);
    for (const row of list(page.rows, `${target} rows`)) {
      rows.push(object(row, "dismissed thread row"));
    }
    cursor = page.next_cursor === undefined ? "" : text(page.next_cursor, "dismissed next_cursor");
    if (seen.has(cursor)) throw new Error("Dispatch repeated a dismissed thread cursor");
    seen.add(cursor);
  } while (cursor !== "");
  return rows;
}

interface AnswerEventLocation {
  eventId: number;
  askId: string;
  issueKey: string | null;
}

async function answerEventPath(read: DispatchRead, row: AnswerEventLocation): Promise<string> {
  if (row.issueKey !== null) return `/api/v1/issues/${encodeURIComponent(row.issueKey)}/events`;
  const path = `/api/v1/asks/${encodeURIComponent(row.askId)}`;
  const response = object(await read(path), path);
  const ask = object(response.ask, `${path} ask`);
  const artifact = text(ask.artifact_id, `${path} artifact_id`);
  return `/api/v1/artifacts/${encodeURIComponent(artifact)}/events`;
}

export async function readAnswerEvents(
  read: DispatchRead,
  locations: Iterable<AnswerEventLocation>
): Promise<Map<number, JsonObject>> {
  const byPath = new Map<string, number[]>();
  const pathsByAsk = new Map<string, string>();
  for (const row of locations) {
    let path = pathsByAsk.get(row.askId);
    if (path === undefined) {
      path = await answerEventPath(read, row);
      pathsByAsk.set(row.askId, path);
    }
    const ids = byPath.get(path);
    if (ids === undefined) byPath.set(path, [row.eventId]);
    else ids.push(row.eventId);
  }
  const events = new Map<number, JsonObject>();
  for (const [path, ids] of byPath) {
    for (let from = 0; from < ids.length; from += 50) {
      const batch = ids.slice(from, from + 50);
      const target = `${path}?ids=${batch.join(",")}`;
      for (const raw of list(await read(target), target)) {
        const event = object(raw, "answer event");
        events.set(integer(event.id, "answer event id"), event);
      }
      for (const id of batch) {
        if (!events.has(id)) {
          throw new Error(`Dispatch did not return answer event ${id} at ${path}`);
        }
      }
    }
  }
  return events;
}
