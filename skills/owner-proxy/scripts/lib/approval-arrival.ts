import { type dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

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

export async function approvalArrival(
  path: string,
  id: string,
  documents: DocumentVersions,
  get: typeof dispatchGet
): Promise<{ arrived: string; request_seq: number }> {
  let before: number | undefined;
  for (;;) {
    const page = await get(`${path}?sort=-seq${before === undefined ? "" : `&before=${before}`}`);
    const events = field(page, "items");
    const total = field(page, "total");
    if (!Array.isArray(events) || typeof total !== "number")
      throw new UnreadableDispatchFact("The approval request event log is unreadable");
    for (const event of events) {
      const type = field(event, "type");
      if (
        type !== "ask.opened" &&
        type !== "ask.handed_back" &&
        type !== "ask.edited" &&
        type !== "ask.asked_of"
      )
        continue;
      const ask = field(event, "payload");
      if (field(ask, "id") !== id || field(ask, "kind") !== "approval") continue;
      if (!requestsDocuments(field(ask, "approval"), documents)) continue;
      const arrived = stringField(event, "created_at");
      if (timestampMicros(arrived) === undefined)
        throw new UnreadableDispatchFact("The arrival time is unreadable");
      const request_seq = field(event, "seq");
      if (typeof request_seq !== "number" || !Number.isSafeInteger(request_seq) || request_seq < 1)
        throw new UnreadableDispatchFact("The approval request event sequence is unreadable");
      return { arrived, request_seq };
    }
    if (events.length === total) break;
    const cursor = field(events.at(-1), "seq");
    if (typeof cursor !== "number" || (before !== undefined && cursor >= before))
      throw new UnreadableDispatchFact("The approval request event log did not advance");
    before = cursor;
  }
  throw new UnreadableDispatchFact(
    "Dispatch has no approval request event for the named document versions"
  );
}
