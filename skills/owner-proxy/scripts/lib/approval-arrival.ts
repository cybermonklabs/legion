import { type dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

const eventPath = "/api/v2/events";
const requestTypes = ["ask.opened", "ask.handed_back", "ask.edited", "ask.asked_of"];

type DocumentVersions = readonly { artifact_id: string; version: number }[];

function requestsDocuments(approval: unknown, documents: DocumentVersions): boolean {
  const listed = field(approval, "documents");
  const bindings = listed === undefined ? [approval] : listed;
  return (
    Array.isArray(bindings) &&
    bindings.length === documents.length &&
    documents.every(({ artifact_id, version }) =>
      bindings.some((binding) => {
        const requested = field(binding, "requested_version");
        return (
          field(binding, "artifact_id") === artifact_id &&
          field(binding, "version") === version &&
          (requested === version || (listed === undefined && requested === undefined))
        );
      })
    )
  );
}

function nextEventPage(next: string, filters: URLSearchParams, cut: bigint | undefined): string {
  const prefix = `${eventPath}?`;
  if (!next.startsWith(prefix))
    throw new UnreadableDispatchFact("The approval request event log changed its route");
  const query = new URLSearchParams(next.slice(prefix.length));
  for (const [name, value] of filters) {
    const values = query.getAll(name);
    if (values.length !== 1 || values[0] !== value)
      throw new UnreadableDispatchFact("The approval request event log changed its filters");
  }
  const asOf = query.getAll("as_of");
  const sameCut =
    cut === undefined ? asOf.length === 0 : asOf.length === 1 && timestampMicros(asOf[0]) === cut;
  if (!sameCut || (query.has("issue") && query.has("artifact"))) {
    throw new UnreadableDispatchFact("The approval request event log changed its scope or cut");
  }
  query.delete("as_of");
  return `${prefix}${query}`;
}

export async function approvalArrival(
  scope: readonly [key: "issue" | "artifact", value: string],
  id: string,
  documents: DocumentVersions,
  get: typeof dispatchGet,
  cut?: string
): Promise<{ arrived: string; request_seq: number }> {
  const cutoff = timestampMicros(cut);
  if (cut !== undefined && cutoff === undefined)
    throw new UnreadableDispatchFact("The approval request event cutoff is unreadable");
  const [key, value] = scope;
  const filters = new URLSearchParams({
    [key]: value,
    sort: "-id",
    types: requestTypes.join(","),
  });
  const seen = new Set<string>();
  let path: string | null = `${eventPath}?${filters}`;
  while (path !== null) {
    if (seen.has(path))
      throw new UnreadableDispatchFact("The approval request event log did not advance");
    seen.add(path);
    const page = await get(path, cut);
    const events = field(page, "items");
    const next = field(page, "next");
    if (!Array.isArray(events) || (next !== null && typeof next !== "string"))
      throw new UnreadableDispatchFact("The approval request event log is unreadable");
    for (const event of events) {
      if (!requestTypes.includes(stringField(event, "type"))) continue;
      const ask = field(event, "payload");
      if (field(ask, "id") !== id || field(ask, "kind") !== "approval") continue;
      if (!requestsDocuments(field(ask, "approval"), documents)) continue;
      const arrived = stringField(event, "created_at");
      const at = timestampMicros(arrived);
      if (at === undefined) throw new UnreadableDispatchFact("The arrival time is unreadable");
      if (cutoff !== undefined && at > cutoff) continue;
      const request_seq = field(event, "seq");
      if (typeof request_seq !== "number" || !Number.isSafeInteger(request_seq) || request_seq < 1)
        throw new UnreadableDispatchFact("The approval request event sequence is unreadable");
      return { arrived, request_seq };
    }
    path = next === null ? null : nextEventPage(next, filters, cutoff);
  }
  throw new UnreadableDispatchFact(
    "Dispatch has no approval request event for the named document versions"
  );
}
