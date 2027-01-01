import type { ProxyEntry } from "./entry.ts";

interface ActCheckpoint {
  entry: ProxyEntry;
  judge?: string;
}

export function isReversingAct(entry?: { type: string; state?: string }): boolean {
  return entry?.type === "stale_caught" && entry.state === "undo_pending";
}

export function recordActCheckpoint(
  acts: Map<string, ActCheckpoint>,
  entry: ProxyEntry,
  judge?: string
) {
  if (
    typeof entry.intent_id === "string" &&
    ["sending", "sent", "stale_caught", "confirmed", "unknown", "cancelled"].includes(entry.type)
  )
    acts.set(entry.intent_id, { entry, judge });
}

export function pendingActCheckpoints(
  acts: ReadonlyMap<string, ActCheckpoint>,
  latestForRevision: (entry: ProxyEntry) => ProxyEntry | undefined
) {
  return [...acts.values()].filter(
    ({ entry }) =>
      (entry.type === "sending" || entry.type === "sent" || isReversingAct(entry)) &&
      latestForRevision(entry)?.id !== entry.id
  );
}
