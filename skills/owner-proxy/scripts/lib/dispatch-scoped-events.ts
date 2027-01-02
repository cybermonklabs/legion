import { omittedMember } from "./command-answers.ts";
import {
  dispatchOmissions,
  dispatchReadCut,
  requireDispatchCut,
  UnreadableDispatchFact,
} from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

type EventScope = { issue: string } | { artifact: string };

interface EventReadOptions {
  at?: string;
  descending?: boolean;
  limit?: number;
  afterSeq?: number;
  types?: readonly string[];
}

const eventsPath = "/api/v2/events";
const eventFields = [
  "/items/*/id",
  "/items/*/seq",
  "/items/*/type",
  "/items/*/issue_key",
  "/items/*/artifact_id",
  "/items/*/created_at",
  "/items/*/payload",
];

function eventPosition(value: string | undefined): number | undefined {
  if (!value || !/^[1-9]\d*$/.test(value)) return;
  const position = Number(value);
  if (Number.isSafeInteger(position)) return position;
}

function eventContinuation(
  path: string,
  next: string,
  filters: URLSearchParams,
  cursor: "before" | "after",
  bounds: { id: number; seq?: number; hasRows: boolean }
) {
  if (!next.startsWith(`${eventsPath}?`) || /[#\s]/.test(next))
    throw new UnreadableDispatchFact("Dispatch changed the scoped event continuation route");
  const params = new URLSearchParams(next.slice(eventsPath.length + 1));
  const ids = params.getAll(cursor);
  const tokens = params.getAll("page_token");
  const sequences = params.getAll("after_seq");
  const current = new URLSearchParams(path.slice(eventsPath.length + 1));
  const id = eventPosition(ids[0]);
  const seq = eventPosition(sequences[0]);
  const advancesSequence =
    sequences[0] !== undefined &&
    sequences[0] !== filters.get("after_seq") &&
    sequences[0] !== current.get("after_seq");
  const idMoves =
    id !== undefined &&
    (bounds.hasRows ? id === bounds.id : cursor === "before" ? id < bounds.id : id > bounds.id);
  const seqMoves =
    seq !== undefined &&
    cursor === "after" &&
    (bounds.hasRows ? seq === bounds.seq : seq > (bounds.seq ?? 0));
  if (
    ids.length + tokens.length > 1 ||
    (ids.length && !idMoves) ||
    (tokens.length && (!tokens[0] || tokens[0] === current.get("page_token"))) ||
    sequences.length > 1 ||
    (advancesSequence && !seqMoves) ||
    (!ids.length && !tokens.length && !advancesSequence)
  ) {
    throw new UnreadableDispatchFact(
      "Dispatch returned an invalid scoped event continuation position"
    );
  }
  params.delete(cursor);
  params.delete("page_token");
  params.delete("after_seq");
  const nextLimit = params.get("limit");
  if (nextLimit !== null && !filters.has("limit")) {
    const count = Number(nextLimit);
    if (
      params.getAll("limit").length !== 1 ||
      !Number.isSafeInteger(count) ||
      count < 1 ||
      count > 1000
    )
      throw new UnreadableDispatchFact("Dispatch changed the scoped event continuation limit");
    params.delete("limit");
  }
  if (!params.has("sort")) params.set("sort", cursor === "before" && ids.length ? "-id" : "id");
  const foundCut = params.get("as_of");
  const wantedCut = filters.get("as_of");
  if (wantedCut !== null) {
    if (
      foundCut === null ||
      params.getAll("as_of").length !== 1 ||
      timestampMicros(foundCut) !== timestampMicros(wantedCut)
    ) {
      throw new UnreadableDispatchFact("The scoped event continuation changed its scope or cut");
    }
    params.set("as_of", wantedCut);
  }
  params.sort();
  const expected = new URLSearchParams(filters);
  expected.delete("after_seq");
  expected.sort();
  if (params.toString() !== expected.toString())
    throw new UnreadableDispatchFact("Dispatch changed the scoped event continuation filters");
  return { path: next, id, seq: advancesSequence ? seq : undefined };
}

export async function* readScopedEvents(
  read: (path: string) => Promise<unknown>,
  scope: EventScope,
  { at, descending = false, limit, types, afterSeq }: EventReadOptions = {}
): AsyncGenerator<Record<string, unknown>> {
  let observedCut = at;
  let cutoff = timestampMicros(at);
  if (at !== undefined && cutoff === undefined)
    throw new UnreadableDispatchFact("The scoped Dispatch event cutoff is unreadable");
  const issue = "issue" in scope;
  if (afterSeq !== undefined && (descending || !Number.isSafeInteger(afterSeq) || afterSeq < 0))
    throw new UnreadableDispatchFact("A scoped event sequence requires a forward read");
  if (limit !== undefined && (!Number.isSafeInteger(limit) || limit < 1 || limit > 1000))
    throw new UnreadableDispatchFact("The scoped event page limit is invalid");
  const name = issue ? "issue" : "artifact";
  const target = issue ? scope.issue : scope.artifact;
  if (!target) throw new UnreadableDispatchFact("A scoped Dispatch event read needs a target");
  const filters = new URLSearchParams({ [name]: target, sort: descending ? "-id" : "id" });
  if (types?.length) filters.set("types", types.join(","));
  if (limit !== undefined) filters.set("limit", String(limit));
  if (afterSeq !== undefined) filters.set("after_seq", String(afterSeq));
  if (at !== undefined) filters.set("as_of", at);
  let path: string | null = `${eventsPath}?${filters}`;
  const seen = new Set<string>();
  let previousId = descending ? Infinity : 0;
  let previousSeq = afterSeq;
  while (path !== null) {
    if (seen.has(path))
      throw new UnreadableDispatchFact("The scoped Dispatch event log did not advance");
    seen.add(path);
    const page = await read(path);
    if (seen.size === 1 && observedCut === undefined) {
      observedCut = dispatchReadCut(page);
      cutoff = timestampMicros(observedCut);
      if (observedCut !== undefined) filters.set("as_of", observedCut);
    }
    if (observedCut !== undefined) requireDispatchCut(page, observedCut, path);
    else if (dispatchReadCut(page) !== undefined)
      throw new UnreadableDispatchFact("Dispatch added a cutoff during the scoped event read");
    const omitted = omittedMember(dispatchOmissions(page), eventFields);
    if (omitted) throw new UnreadableDispatchFact(`Dispatch left out ${omitted} at ${path}`);
    const items = field(page, "items");
    const next = field(page, "next");
    if (
      !Array.isArray(items) ||
      items.length > (limit ?? 1000) ||
      (next !== null && typeof next !== "string")
    )
      throw new UnreadableDispatchFact(`Dispatch did not return a complete event page at ${path}`);
    const checked = [];
    for (const item of items) {
      const row = asObject(item);
      if (!row || field(row, issue ? "issue_key" : "artifact_id") !== target)
        throw new UnreadableDispatchFact(
          `Dispatch returned an event outside the event scope at ${path}`
        );
      const eventAt = timestampMicros(stringField(row, "created_at"));
      const { id, seq, type } = row;
      if (
        typeof id !== "number" ||
        !Number.isSafeInteger(id) ||
        id < 1 ||
        (descending ? id >= previousId : id <= previousId) ||
        typeof seq !== "number" ||
        !Number.isSafeInteger(seq) ||
        seq < 0 ||
        (previousSeq !== undefined && seq <= previousSeq) ||
        typeof type !== "string" ||
        !type ||
        (types?.length && !types.includes(type)) ||
        eventAt === undefined ||
        (cutoff !== undefined && eventAt > cutoff)
      ) {
        throw new UnreadableDispatchFact(`Dispatch returned an unreadable scoped event at ${path}`);
      }
      previousId = id;
      if (!descending) previousSeq = seq;
      checked.push(row);
    }
    if (next !== null) {
      const continuation = eventContinuation(path, next, filters, descending ? "before" : "after", {
        id: previousId,
        seq: previousSeq,
        hasRows: checked.length > 0,
      });
      path = continuation.path;
      previousId = continuation.id ?? previousId;
      previousSeq = continuation.seq ?? previousSeq;
    } else {
      path = null;
    }
    for (const row of checked) yield row;
  }
}
