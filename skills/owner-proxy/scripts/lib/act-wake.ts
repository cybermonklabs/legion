import { unhandledLinkedAsks } from "./act-linked.ts";
import { isSendingFollowClaim } from "./lifecycle-state.ts";
import { itemKey, type WakeEntry, type WakeState } from "./wake-state.ts";

function addActCandidates(records: readonly WakeEntry[], candidates: [string, WakeEntry][]) {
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

export function workCandidates(state: WakeState, eligibleOverdue?: ReadonlySet<string>) {
  const candidates = [...state.latest];
  const pendingLinks = addActCandidates(state.records, candidates);
  if (eligibleOverdue?.size) {
    const candidateIds = new Set(candidates.map(([, entry]) => entry.id));
    for (const due of state.records) {
      if (
        (due.type !== "next_due" && !isSendingFollowClaim(due)) ||
        typeof due.item !== "string" ||
        !eligibleOverdue.has(due.id)
      )
        continue;
      const key = itemKey(due.kind, due.item);
      if (!candidateIds.has(due.id)) candidates.push([key, due]);
    }
  }
  return { candidates, pendingLinks };
}
