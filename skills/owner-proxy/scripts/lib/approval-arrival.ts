import { type dispatchGet, UnreadableDispatchFact } from "./dispatch-ask.ts";
import { readScopedEvents } from "./dispatch-scoped-events.ts";
import { field, stringField } from "./json.ts";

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

export async function approvalArrival(
  scope: readonly [key: "issue" | "artifact", value: string],
  id: string,
  documents: DocumentVersions,
  get: typeof dispatchGet,
  cut?: string
): Promise<{ arrived: string; request_seq: number }> {
  const [key, value] = scope;
  const read = (path: string) => {
    if (cut === undefined) return get(path);
    const url = new URL(path, "http://localhost");
    url.searchParams.delete("as_of");
    return get(`${url.pathname}${url.search}`, cut);
  };
  const events = readScopedEvents(read, key === "issue" ? { issue: value } : { artifact: value }, {
    at: cut,
    descending: true,
    types: requestTypes,
  });
  for await (const event of events) {
    const ask = field(event, "payload");
    if (field(ask, "id") !== id || field(ask, "kind") !== "approval") continue;
    if (!requestsDocuments(field(ask, "approval"), documents)) continue;
    const arrived = stringField(event, "created_at");
    const request_seq = field(event, "seq");
    if (typeof request_seq !== "number" || request_seq < 1)
      throw new UnreadableDispatchFact("The approval request event sequence is unreadable");
    return { arrived, request_seq };
  }
  throw new UnreadableDispatchFact(
    "Dispatch has no approval request event for the named document versions"
  );
}
