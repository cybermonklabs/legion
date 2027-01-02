import {
  DISPATCH_AS_OF_ABSENT_HEADER,
  parseAsOfAbsent,
} from "../../packages/contracts/src/dispatch-api-limits";
import {
  compareTime,
  dispatchAsks,
  dispatchLog,
  id,
  matching,
  object,
  type Row,
  required,
  rows,
  SourceError,
  time,
} from "./record-model.ts";

export type DispatchGet = (
  path: string,
  asOf?: string
) => Promise<{ body: unknown; headers: Headers }>;

export interface DispatchSourceEvent extends Row {
  id: number;
  type: string;
  created_at: string;
}

export interface DispatchWaitingAsk extends Row {
  id: string;
  kind: "approval" | "question" | "decision";
  state: "open";
  waiting_on: "human" | "agent";
  waiting_on_person: string;
  last_reply: { created_at: string } | null;
}

function pageItems(page: Row, limit: number, offset: number, empty: boolean, label: string) {
  if (page.limit !== limit || page.offset !== offset) {
    throw new SourceError(`${label} did not confirm its page bounds`);
  }
  const items = page.items === null && empty ? [] : rows(page.items, label);
  if (items.length > limit) throw new SourceError(`${label} exceeded its requested limit`);
  return items;
}

function confirmedCut(headers: Headers, asOf: string | undefined, label: string) {
  if (asOf !== undefined) {
    const echoed = time(headers.get("Dispatch-As-Of"), `${label} historical cut`);
    if (compareTime(echoed, asOf) !== 0) {
      throw new SourceError(`${label} did not confirm the historical cut`);
    }
  }
}

function knownItems(headers: Headers, fields: readonly string[], label: string) {
  const missing = parseAsOfAbsent(headers.get(DISPATCH_AS_OF_ABSENT_HEADER));
  const field = missing.find((path) =>
    fields.some((member) => path === `/items/*/${member}` || path === "/items")
  );
  if (field) throw new SourceError(`${label} omitted ${field} at the cut`);
}

export async function listWaitingAsks(
  get: DispatchGet,
  { waitingOn, asOf }: { waitingOn: string; asOf?: string }
): Promise<{
  items: DispatchWaitingAsk[];
  total: number;
  pages: { items: DispatchWaitingAsk[]; path: string; headers: Headers }[];
}> {
  const limit = 200;
  const pages: { items: DispatchWaitingAsk[]; path: string; headers: Headers }[] = [];
  const result: DispatchWaitingAsk[] = [];
  const seen = new Set<string>();
  let total: number | undefined;
  let cut = asOf;
  for (;;) {
    const offset = result.length;
    const query = new URLSearchParams({
      state: "open",
      waiting_on: waitingOn,
      sort: "created_at",
      limit: String(limit),
      offset: String(offset),
    });
    const label = "Dispatch waiting asks";
    const path = `${dispatchAsks}?${query}`;
    const { body, headers } = await get(path, cut);
    confirmedCut(headers, cut, label);
    const page = object(body, label);
    const pageCut = time(page.as_of, `${label} as_of`);
    if (cut !== undefined && compareTime(pageCut, cut) !== 0) {
      throw new SourceError(`${label} did not match the requested cut`);
    }
    cut = pageCut;
    const pageTotal = id(page.total, `${label} total`);
    if ((total !== undefined && pageTotal !== total) || page.count !== pageTotal) {
      throw new SourceError(`${label} changed its population across pages`);
    }
    total = pageTotal;
    const items = pageItems(page, limit, offset, total === 0, label);
    knownItems(
      headers,
      [
        "id",
        "kind",
        "state",
        "waiting_on",
        "waiting_on_person",
        "last_reply",
        "last_reply/created_at",
      ],
      label
    );
    if (offset + items.length > total || (items.length === 0 && offset < total)) {
      throw new SourceError(`${label} did not enumerate its advertised population`);
    }
    for (const item of items) {
      const key = required(item.id, "Dispatch waiting ask id");
      const person = required(item.waiting_on_person, "Dispatch waiting person");
      if (
        seen.has(key) ||
        (waitingOn !== "me" && !matching(person, waitingOn)) ||
        item.state !== "open" ||
        (item.waiting_on !== "human" && item.waiting_on !== "agent") ||
        (item.kind !== "approval" && item.kind !== "question" && item.kind !== "decision")
      ) {
        throw new SourceError(`${label} returned an unexpected or duplicate ask`);
      }
      const lastReply =
        item.last_reply === null
          ? null
          : {
              created_at: time(
                object(item.last_reply, "Dispatch last reply").created_at,
                "Dispatch last reply time"
              ),
            };
      if (item.kind === "approval" && item.waiting_on === "human") {
        knownItems(
          headers,
          [
            "approval",
            "approval/documents",
            "approval/documents/*/artifact_id",
            "approval/documents/*/requested_version",
          ],
          label
        );
        const documents = rows(
          object(item.approval, "Dispatch approval").documents,
          "Dispatch approval documents"
        );
        if (documents.length === 0)
          throw new SourceError("Dispatch approval returned no documents");
        for (const document of documents) {
          required(document.artifact_id, "Dispatch approval artifact");
          if (id(document.requested_version, "Dispatch requested version") < 1) {
            throw new SourceError("Dispatch requested version was not positive");
          }
        }
      }
      seen.add(key);
      result.push({
        ...item,
        id: key,
        state: item.state,
        kind: item.kind,
        waiting_on: item.waiting_on,
        waiting_on_person: person,
        last_reply: lastReply,
      });
    }
    pages.push({ items: result.slice(offset), path, headers });
    if (result.length === total) return { items: result, total, pages };
  }
}

export async function readEventPage(
  get: DispatchGet,
  {
    after,
    sort,
    limit,
    issue,
    ids,
    asOf,
  }: {
    after?: number;
    sort?: "id" | "-id";
    limit: number;
    issue?: string;
    ids?: readonly number[];
    asOf?: string;
  }
): Promise<{ items: DispatchSourceEvent[]; path: string; headers: Headers; next: string | null }> {
  const label = "Dispatch event page";
  const query = new URLSearchParams({ limit: String(limit) });
  if (after !== undefined) query.set("after", String(after));
  if (sort !== undefined) query.set("sort", sort);
  if (issue !== undefined) query.set("issue", issue);
  if (ids !== undefined) query.set("ids", ids.join(","));
  const path = `${dispatchLog}?${query}`;
  const { body, headers } = await get(path, asOf);
  confirmedCut(headers, asOf, label);
  const page = object(body, label);
  const next = page.next;
  const basic =
    next === undefined && issue === undefined && ids === undefined && asOf === undefined;
  if (
    (!basic &&
      next !== null &&
      (typeof next !== "string" || !next.startsWith(`${dispatchLog}?`))) ||
    (page.total !== undefined && page.total !== null)
  ) {
    throw new SourceError(`${label} lacked the event log continuation envelope`);
  }
  const items = basic
    ? pageItems(page, limit, 0, true, label)
    : page.items === null
      ? []
      : rows(page.items, label);
  if (items.length > limit) throw new SourceError(`${label} exceeded its requested limit`);
  knownItems(headers, ["id", "type", "created_at", "actor", "payload"], label);
  let previous: number | undefined;
  const events = items.map((row) => {
    const current = id(row.id, "Dispatch event id");
    if (
      current <= (after ?? 0) ||
      (previous !== undefined && (sort === "-id" ? current >= previous : current <= previous))
    ) {
      throw new SourceError("Dispatch event ids did not advance in source order");
    }
    previous = current;
    return {
      ...row,
      id: current,
      type: required(row.type, "Dispatch event type"),
      created_at: time(row.created_at, "Dispatch event time"),
    };
  });
  return { items: events, path, headers, next: typeof next === "string" ? next : null };
}
