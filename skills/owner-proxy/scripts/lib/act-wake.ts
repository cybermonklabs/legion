import type { WorkItem } from "../kinds/registry.ts";
import { deploymentDependency } from "./act-dependency.ts";
import { unhandledLinkedAsks } from "./act-linked.ts";
import { itemKey, type WakeEntry } from "./wake-state.ts";

export function addActCandidates(records: readonly WakeEntry[], candidates: [string, WakeEntry][]) {
  const intents = new Map<string, WakeEntry>();
  for (const entry of records) {
    if (typeof entry.intent_id === "string") intents.set(entry.intent_id, entry);
  }
  for (const entry of intents.values()) {
    if (
      typeof entry.item === "string" &&
      (["intent", "sending", "sent"].includes(entry.type) || entry.state === "undo_pending")
    ) {
      const key = itemKey(entry.kind, entry.item);
      const index = candidates.findIndex(
        ([candidate, row]) => candidate === key && row.type !== "next_due"
      );
      if (index === -1) candidates.push([key, entry]);
      else candidates[index] = [key, entry];
    }
  }
  const pendingLinks = new Set<string>();
  for (const entry of records) {
    if (unhandledLinkedAsks(entry, records).length === 0) continue;
    pendingLinks.add(entry.id);
    candidates.push([entry.id, entry]);
  }
  return pendingLinks;
}

export function actWorkReason(
  entry: WakeEntry,
  records: readonly WakeEntry[],
  pendingLinks: ReadonlySet<string>,
  reason: WorkItem["reason"] | undefined
): WorkItem["reason"] | undefined {
  if (pendingLinks.has(entry.id)) return "intent";
  if (entry.state === "waiting_dependency")
    return deploymentDependency(entry, records) === "ready" ? "changed" : undefined;
  if (entry.type !== "cancelled" && entry.type !== "stale_caught") return reason;
  if (entry.state === "undo_pending") return "intent";
  if (entry.state === "retry" || entry.stop_id || (!entry.intent_id && !entry.blocked_dependency))
    return "changed";
  return undefined;
}
