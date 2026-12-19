import { customEntryData } from "@legion/pi-shared/custom-entry";

/** A private transcript entry for Dispatch inputs removed by a successful Stop abort call. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

/** What one branch entry says of Stop withdrawals: the message ids a Stop record withdrew, or the
 *  tag of a user turn, which clears an earlier withdrawal of that id; undefined for any other
 *  entry. The one reading of an entry, which `withdrawnMessages` and the answers reducer's fold
 *  (`answersReducer` in `./session-answers-context`) share. */
export function withdrawalChange(
  entry: unknown
): { readonly withdrawn: readonly string[] } | { readonly delivered: string } | undefined {
  const data = customEntryData(entry, STOP_WITHDRAWN_ENTRY);
  if (
    typeof data === "object" &&
    data !== null &&
    "messageIds" in data &&
    Array.isArray(data.messageIds) &&
    data.messageIds.every((id) => typeof id === "string")
  ) {
    return { withdrawn: data.messageIds };
  }
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const message = entry.message;
  if (
    typeof message === "object" &&
    message !== null &&
    "role" in message &&
    message.role === "user" &&
    "tag" in message &&
    typeof message.tag === "string"
  ) {
    return { delivered: message.tag };
  }
  return undefined;
}

/** The message ids whose latest local event is Stop withdrawal, not a later tagged user turn.
 *  The branch is the durable source, so this set belongs to one decision, never the process. */
export function withdrawnMessages(entries: readonly unknown[]): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  for (const entry of entries) {
    const change = withdrawalChange(entry);
    if (change === undefined) continue;
    if ("delivered" in change) {
      withdrawn.delete(change.delivered);
    } else {
      for (const id of change.withdrawn) withdrawn.add(id);
    }
  }
  return withdrawn;
}
