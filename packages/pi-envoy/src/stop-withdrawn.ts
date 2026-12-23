import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { storedTag } from "@legion/pi-shared/read-once";

/** A private transcript entry for Dispatch inputs removed by a successful Stop abort call. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

/** What one entry says of a Stop's withdrawals: the messages a Stop withdrew, or the message a
 *  later typed user turn took (its tag, read once per process: `storedTag`). */
type WithdrawalEvent = { readonly withdrew: readonly string[] } | { readonly took: string };

const withdrawalEvents = grownWalk((entry): WithdrawalEvent | undefined => {
  const data = customData(entry, STOP_WITHDRAWN_ENTRY);
  if (
    typeof data === "object" &&
    data !== null &&
    "messageIds" in data &&
    Array.isArray(data.messageIds) &&
    data.messageIds.every((id) => typeof id === "string")
  ) {
    return { withdrew: data.messageIds };
  }
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const message = entry.message;
  if (typeof message !== "object" || message === null) return undefined;
  if (!("role" in message) || message.role !== "user") return undefined;
  const tag = storedTag(message);
  return tag === undefined ? undefined : { took: tag };
});

/** Folds what `entries`, a session's branch, gained into the walk the next `withdrawnMessages`
 *  over it takes up, a slice of the event loop at a time (`GrownFold.advance`). */
export function readWithdrawalsAhead(entries: readonly unknown[]): Promise<void> {
  return withdrawalEvents.advance(entries);
}

/** The message ids whose latest local event is Stop withdrawal, not a later tagged user turn.
 *  The branch is the durable source, so this set belongs to one decision, never the process; the
 *  branch's events are walked once as it grows (`grownWalk`). */
export function withdrawnMessages(entries: readonly unknown[]): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  for (const event of withdrawalEvents(entries)) {
    if ("took" in event) withdrawn.delete(event.took);
    else for (const id of event.withdrew) withdrawn.add(id);
  }
  return withdrawn;
}
