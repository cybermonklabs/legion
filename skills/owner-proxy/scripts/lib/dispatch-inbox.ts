import {
  type DispatchListGet,
  type DispatchListPage,
  readDispatchList,
  walkDispatchList,
} from "./dispatch-list-transport.ts";
import { asObject, isStrings } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

export interface DispatchAskRow extends Record<string, unknown> {
  id: string;
  kind: "approval" | "question";
  approval?: {
    documents: readonly (Record<string, unknown> & {
      artifact_id: string;
      requested_version: number;
    })[];
  } | null;
  last_reply: (Record<string, unknown> & { created_at: string }) | null;
}

export interface DispatchWaitingAsksQuery {
  waitingOn: string;
  kind?: DispatchAskRow["kind"];
  project?: readonly string[];
  limit?: number;
  asOf?: string;
}

export interface DispatchWaitingAsksPage<T = DispatchAskRow> {
  items: readonly T[];
  path: string;
  headers: Headers;
}

export interface DispatchWaitingAsks<T = DispatchAskRow> {
  items: readonly T[];
  total: number;
  pages: readonly DispatchWaitingAsksPage<T>[];
}

export interface DispatchWaitingAsksRead<T> {
  decode?: (row: DispatchAskRow, headers: Headers) => T;
  onInvalidRow?: (error: unknown) => void;
  onPage?: (page: DispatchWaitingAsksPage<T>, hasMore: boolean) => Promise<void>;
}

function decodeAsk(value: unknown): DispatchAskRow {
  const row = asObject(value);
  if (
    !row ||
    typeof row.id !== "string" ||
    !row.id ||
    (row.kind !== "question" && row.kind !== "approval")
  ) {
    throw new Error("Dispatch returned an invalid ask row");
  }
  if (row.last_reply !== null) {
    const createdAt = asObject(row.last_reply)?.created_at;
    if (typeof createdAt !== "string" || timestampMicros(createdAt) === undefined) {
      throw new Error(`Dispatch ask ${row.id} has an invalid last reply`);
    }
  }
  if (row.kind === "approval") {
    const documents = asObject(row.approval)?.documents;
    if (!Array.isArray(documents) || documents.length === 0) {
      throw new Error(`Dispatch approval ${row.id} has no requested document versions`);
    }
    const artifacts = new Set<string>();
    for (const raw of documents) {
      const document = asObject(raw);
      if (
        typeof document?.artifact_id !== "string" ||
        !document.artifact_id ||
        artifacts.has(document.artifact_id) ||
        typeof document.requested_version !== "number" ||
        !Number.isSafeInteger(document.requested_version) ||
        document.requested_version < 1
      ) {
        throw new Error(`Dispatch approval ${row.id} has an invalid requested document version`);
      }
      artifacts.add(document.artifact_id);
    }
  }
  return row as DispatchAskRow;
}

export async function listWaitingAsks<T = DispatchAskRow>(
  get: DispatchListGet,
  { waitingOn, kind, project, limit = 200, asOf }: DispatchWaitingAsksQuery,
  options?: DispatchWaitingAsksRead<T>
): Promise<DispatchWaitingAsks<T>> {
  const query = new URLSearchParams({
    state: "open",
    waiting_on: waitingOn,
    ...(kind !== undefined && { kind }),
    limit: String(limit),
  });
  for (const key of project ?? []) query.append("project", key);
  const pages: DispatchWaitingAsksPage<T>[] = [];
  let offset = 0;
  let total: number | undefined;
  do {
    if (offset) query.set("offset", String(offset));
    const path = `/api/v2/asks?${query}`;
    const response = await readDispatchList(
      get,
      path,
      { project, waitingOn },
      asOf,
      (body, headers) => {
        const page = asObject(body);
        if (
          !page ||
          !Array.isArray(page.items) ||
          typeof page.total !== "number" ||
          !Number.isSafeInteger(page.total) ||
          page.total < offset ||
          page.offset !== offset ||
          typeof page.limit !== "number" ||
          !Number.isSafeInteger(page.limit) ||
          page.limit < 1 ||
          page.limit > limit ||
          page.items.length !== Math.min(page.limit, page.total - offset) ||
          (total !== undefined && page.total !== total)
        ) {
          throw new Error("Dispatch returned an invalid waiting asks page");
        }
        const items: T[] = [];
        for (const value of page.items) {
          checkWakeDeadline();
          try {
            const row = decodeAsk(value);
            if (kind !== undefined && row.kind !== kind)
              throw new Error("Dispatch Inbox returned an item outside the requested kind");
            items.push(options?.decode ? options.decode(row, headers) : (row as T));
          } catch (error) {
            if (!options?.onInvalidRow || error instanceof WakeDeadlineExceeded) throw error;
            options.onInvalidRow(error);
          }
        }
        return { total: page.total, count: page.items.length, items };
      }
    );
    total = response.value.total;
    offset += response.value.count;
    const page = { path, items: response.value.items, headers: response.headers };
    await options?.onPage?.(page, offset < total);
    pages.push(page);
  } while (offset < total);
  return { total, items: pages.flatMap(({ items }) => items), pages };
}

export interface DispatchDismissedInboxRow extends Record<string, unknown> {
  kind: "thread";
  type: "thread";
  at: string;
  labels: readonly string[];
  thread: Record<string, unknown> & {
    thread_id: string;
    kind: string;
    ref: string;
    dismissed_at: string;
  };
}

export interface DispatchDismissedInboxThread {
  thread_id: string;
  type: string;
  node: string;
  dismissed_at: string;
}

export interface DispatchDismissedInboxQuery {
  asOf?: string;
  origin?: string;
}

export interface DispatchDismissedInbox<T = DispatchDismissedInboxThread> {
  items: readonly T[];
  total: null;
  pages: readonly DispatchListPage<T>[];
}

function decodeDismissedInboxRow(value: unknown): DispatchDismissedInboxRow {
  const row = asObject(value);
  const thread = asObject(row?.thread);
  if (
    row?.kind !== "thread" ||
    row.type !== "thread" ||
    !isStrings(row.labels) ||
    !thread ||
    typeof thread.thread_id !== "string" ||
    !thread.thread_id.trim() ||
    typeof thread.kind !== "string" ||
    !thread.kind.trim() ||
    typeof thread.ref !== "string" ||
    !thread.ref.trim() ||
    typeof thread.dismissed_at !== "string" ||
    typeof row.at !== "string"
  ) {
    throw new Error("Dispatch returned an invalid dismissed inbox thread");
  }
  const dismissedAt = timestampMicros(thread.dismissed_at);
  if (dismissedAt === undefined || dismissedAt !== timestampMicros(row.at))
    throw new Error("Dispatch returned an invalid dismissed inbox time");
  return row as DispatchDismissedInboxRow;
}

export async function readDismissedInboxThreads<T = DispatchDismissedInboxThread>(
  get: DispatchListGet,
  { asOf, origin }: DispatchDismissedInboxQuery,
  options?: { decode?: (row: DispatchDismissedInboxRow, headers: Headers) => T }
): Promise<DispatchDismissedInbox<T>> {
  const pages: DispatchListPage<T>[] = [];
  for await (const page of walkDispatchList(get, "/api/v2/me/inbox?state=dismissed", {}, asOf, {
    origin,
    validatePage(page) {
      if (page.total !== null)
        throw new Error("Dispatch returned an invalid dismissed inbox total");
    },
    decode(value, headers): T {
      const row = decodeDismissedInboxRow(value);
      if (options?.decode) return options.decode(row, headers);
      const { thread_id, kind, ref, dismissed_at } = row.thread;
      return { thread_id, type: kind, node: ref, dismissed_at } as T;
    },
  })) {
    pages.push(page);
  }
  return { items: pages.flatMap(({ items }) => items), total: null, pages };
}
