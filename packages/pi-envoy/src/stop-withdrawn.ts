import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { storedTag } from "@legion/pi-shared/read-once";

export const STOP_WITHDRAWN_ENTRY = "envoy-stop-withdrawn";

export interface StopWithdrawn {
  readonly turnId: string;
  readonly messageIds: readonly string[];
  readonly at: number;
}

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

export function readWithdrawalsAhead(entries: readonly unknown[]): Promise<void> {
  return withdrawalEvents.advance(entries);
}

export function withdrawnMessages(entries: readonly unknown[]): ReadonlySet<string> {
  const withdrawn = new Set<string>();
  for (const event of withdrawalEvents(entries)) {
    if ("took" in event) withdrawn.delete(event.took);
    else for (const id of event.withdrew) withdrawn.add(id);
  }
  return withdrawn;
}
