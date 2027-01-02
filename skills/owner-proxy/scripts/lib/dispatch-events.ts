import { type DispatchListGet, readDispatchList } from "./dispatch-list-transport.ts";
import { timestampMicros } from "./timestamp.ts";

export interface DispatchEventRow extends Record<string, unknown> {
  id: number;
  type: string;
  seq?: number;
}

export interface DispatchEventQuery {
  issue?: string;
  artifact?: string;
  ids?: readonly number[];
  types?: readonly string[];
  after?: number;
  before?: number;
  afterSeq?: number;
  sort?: "id" | "-id";
  limit?: number;
  asOf?: string;
}

export interface DispatchEventPage<T = DispatchEventRow> {
  items: readonly T[];
  next: string | null;
  path: string;
  headers: Headers;
}

export interface DispatchEventRead<T = DispatchEventRow> {
  decode?: (row: DispatchEventRow, headers: Headers) => T;
  seen?: Set<string>;
}

export interface DispatchEventWalk<T = DispatchEventRow> extends DispatchEventRead<T> {
  through?: number;
}

const EVENT_LIST_PATH = "/api/v2/events";
const DEFAULT_EVENT_LIMIT = 1000;

function object(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function integer(value: unknown, minimum: number): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= minimum;
}

export function eventListPath(query: DispatchEventQuery = {}): string {
  const { issue, artifact, ids, types, after, before, afterSeq, sort, limit } = query;
  if (issue !== undefined && artifact !== undefined) {
    throw new Error("Dispatch events can be scoped to one issue or one artifact");
  }
  if (afterSeq !== undefined && ((!issue && !artifact) || sort === "-id")) {
    throw new Error("Dispatch events require a forward scoped read for after_seq");
  }
  const params = new URLSearchParams();
  if (issue !== undefined) params.set("issue", issue);
  if (artifact !== undefined) params.set("artifact", artifact);
  if (ids !== undefined) params.set("ids", ids.join(","));
  if (types !== undefined) params.set("types", types.join(","));
  if (after !== undefined) params.set("after", String(after));
  if (before !== undefined) params.set("before", String(before));
  if (afterSeq !== undefined) params.set("after_seq", String(afterSeq));
  if (sort !== undefined) params.set("sort", sort);
  if (limit !== undefined) params.set("limit", String(limit));
  return params.size ? `${EVENT_LIST_PATH}?${params}` : EVENT_LIST_PATH;
}

export function parseDispatchEventPage(
  value: unknown,
  requireNext = false
): { items: readonly unknown[]; next: string | null } {
  if (!object(value) || !Array.isArray(value.items)) {
    throw new Error("Dispatch did not return an event page");
  }
  const { items, next, limit, offset, total } = value;
  if (next === undefined) {
    if (requireNext || total !== null || !integer(limit, 1) || !integer(offset, 0)) {
      throw new Error("Dispatch did not return an event page with a valid envelope");
    }
    if (items.length > limit) throw new Error("Dispatch returned an oversized event page");
    return { items, next: null };
  }
  if (
    next !== null &&
    (typeof next !== "string" || !next.startsWith(`${EVENT_LIST_PATH}?`) || next.includes("#"))
  ) {
    throw new Error("Dispatch returned an invalid event continuation");
  }
  return { items, next };
}

function dispatchEventRow(value: unknown, scoped: boolean): DispatchEventRow {
  if (!object(value) || !integer(value.id, 1)) {
    throw new Error("Dispatch returned an invalid event ID");
  }
  if (typeof value.type !== "string" || value.type.length === 0) {
    throw new Error(`Dispatch event ${value.id} has no valid type`);
  }
  if ((value.seq !== undefined || scoped) && !integer(value.seq, 0)) {
    throw new Error(`Dispatch event ${value.id} has an invalid sequence`);
  }
  return value as DispatchEventRow;
}

function eventOrder(params: URLSearchParams): string {
  const beforeOnly = params.has("before") && !params.has("after") && !params.has("after_seq");
  return params.get("sort") ?? (beforeOnly ? "-id" : "id");
}

function eventParams(path: string): URLSearchParams {
  return new URLSearchParams(path.slice(EVENT_LIST_PATH.length + 1));
}

function eventFilters(params: URLSearchParams, descending: boolean): string {
  params.set("sort", eventOrder(params));
  params.delete("limit");
  params.delete("as_of");
  params.delete(descending ? "before" : "after");
  if (!descending) params.delete("after_seq");
  params.sort();
  return params.toString();
}

function checkEventContinuation(
  next: string,
  requestPath: string,
  firstQuery: DispatchEventQuery,
  seen?: ReadonlySet<string>
) {
  const first = eventParams(eventListPath(firstQuery));
  const following = eventParams(next);
  const cutoff = following.get("as_of");
  const cutoffMicros = timestampMicros(cutoff);
  const descending = eventOrder(first) === "-id";
  if (
    firstQuery.ids !== undefined ||
    next === requestPath ||
    seen?.has(next) ||
    (cutoff !== null &&
      (cutoffMicros === undefined || cutoffMicros !== timestampMicros(firstQuery.asOf))) ||
    eventFilters(first, descending) !== eventFilters(following, descending)
  ) {
    throw new Error("Dispatch returned an invalid event continuation for the request");
  }
}

export function decodeEventPage<T = DispatchEventRow>(
  body: unknown,
  requestPath: string,
  firstQuery: DispatchEventQuery,
  headers: Headers = new Headers(),
  options?: DispatchEventRead<T>
): Pick<DispatchEventPage<T>, "items" | "next"> {
  const scoped = firstQuery.issue !== undefined || firstQuery.artifact !== undefined;
  const { items, next } = parseDispatchEventPage(
    body,
    scoped || firstQuery.ids !== undefined || firstQuery.types !== undefined
  );
  const limit = Number(eventParams(requestPath).get("limit") ?? DEFAULT_EVENT_LIMIT);
  if (!integer(limit, 0)) throw new Error("Dispatch event request has an invalid limit");
  if (items.length > limit) throw new Error("Dispatch returned an oversized event page");
  if (next !== null) checkEventContinuation(next, requestPath, firstQuery, options?.seen);
  const decoded = items.map((value) => {
    const row = dispatchEventRow(value, scoped);
    return options?.decode ? options.decode(row, headers) : (row as unknown as T);
  });
  options?.seen?.add(requestPath);
  return { items: decoded, next };
}

async function readEventPageAt<T>(
  get: DispatchListGet,
  path: string,
  query: DispatchEventQuery,
  options?: DispatchEventRead<T>
): Promise<DispatchEventPage<T>> {
  const { issue, artifact, ids, types, asOf } = query;
  const { value, headers } = await readDispatchList(
    get,
    path,
    { issue, artifact, ids, types },
    asOf,
    (body, headers) => decodeEventPage(body, path, query, headers, options)
  );
  return { ...value, path, headers };
}

export async function readEventPage<T = DispatchEventRow>(
  get: DispatchListGet,
  query: DispatchEventQuery,
  options?: DispatchEventRead<T>
): Promise<DispatchEventPage<T>> {
  return readEventPageAt(get, eventListPath(query), query, options);
}

export async function* walkDispatchEvents<T = DispatchEventRow>(
  get: DispatchListGet,
  query: DispatchEventQuery,
  options?: DispatchEventWalk<T>
): AsyncIterable<DispatchEventPage<T>> {
  let path: string | null = eventListPath(query);
  const descending = eventOrder(eventParams(path)) === "-id";
  const seen = options?.seen ?? new Set<string>();
  const through = options?.through;
  while (path !== null) {
    if (through === undefined) {
      const page: DispatchEventPage<T> = await readEventPageAt(get, path, query, {
        ...options,
        seen,
      });
      yield page;
      path = page.next;
      continue;
    }
    let reachedBound = false;
    const page: DispatchEventPage<T[]> = await readEventPageAt(get, path, query, {
      seen,
      decode(row, headers) {
        if (!descending && row.id >= through) reachedBound = true;
        if (row.id > through) return [];
        return [options?.decode ? options.decode(row, headers) : (row as unknown as T)];
      },
    });
    yield { ...page, items: page.items.flat() };
    path = reachedBound ? null : page.next;
  }
}
