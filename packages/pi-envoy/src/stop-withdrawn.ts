import { userMessageTag } from "./untaken-messages";

/** A private transcript entry for Dispatch inputs removed by a successful Stop abort call. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

/** The message ids whose latest local event is Stop withdrawal, not a later tagged user turn.
 *  The branch is the durable source, so this set belongs to one decision, never the process; each
 *  user turn's tag is read once per process (`userMessageTag`). */
export function withdrawnMessages(entries: readonly unknown[]): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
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
        for (const id of data.messageIds) withdrawn.add(id);
      }
    }
    const tag = userMessageTag(entry);
    if (tag !== undefined) withdrawn.delete(tag);
  }
  return withdrawn;
}
