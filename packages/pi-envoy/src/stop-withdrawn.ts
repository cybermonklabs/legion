import { grownWalk } from "@legion/pi-shared/custom-entry";
import { userMessageTag } from "./untaken-messages";

/** A private transcript entry for Dispatch inputs removed by a successful Stop abort call. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

/** What one entry says of a Stop's withdrawals: the messages a Stop withdrew, or the message a
 *  later typed user turn took (its tag, read once per process: `userMessageTag`). */
type WithdrawalEvent = { readonly withdrew: readonly string[] } | { readonly took: string };

const withdrawalEvents = grownWalk((entry): WithdrawalEvent | undefined => {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (
    entry.type === "custom" &&
    "customType" in entry &&
    entry.customType === STOP_WITHDRAWN_ENTRY &&
    "data" in entry
  ) {
    const data = entry.data;
    if (
      typeof data === "object" &&
      data !== null &&
      "messageIds" in data &&
      Array.isArray(data.messageIds) &&
      data.messageIds.every((id) => typeof id === "string")
    ) {
      return { withdrew: data.messageIds };
    }
  }
  const tag = userMessageTag(entry);
  return tag === undefined ? undefined : { took: tag };
});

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
