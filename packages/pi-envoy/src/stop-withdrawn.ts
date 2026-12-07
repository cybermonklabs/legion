/** A private transcript entry for Dispatch inputs a Stop withdrew: the inputs taken from Oh My
 *  Pi's queue or the plugin's handoff, written once the abort call returns successfully, and the
 *  person's Sends withdrawn while their accept was open, written with their withdrawal record
 *  whatever the abort does. */
export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

/** The message ids whose latest local event is Stop withdrawal, not a later tagged user turn.
 *  The branch is the durable source, so this set belongs to one decision, never the process. */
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
    if (entry.type !== "message" || !("message" in entry)) continue;
    const message = entry.message;
    if (
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "user" &&
      "tag" in message &&
      typeof message.tag === "string"
    ) {
      withdrawn.delete(message.tag);
    }
  }
  return withdrawn;
}
