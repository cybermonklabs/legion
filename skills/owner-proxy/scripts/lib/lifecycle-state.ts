import type { JsonValue } from "../kinds/registry.ts";
import { isReversingAct, pendingActCheckpoints, recordActCheckpoint } from "./act-lifecycle.ts";
import type { ProxyEntry } from "./entry.ts";
import { stableRevision } from "./wake-state.ts";

export interface LifecycleFields {
  type: string;
  kind: string;
  [field: string]: unknown;
}

interface StopLedger {
  read(): Promise<readonly ProxyEntry[]>;
  append(fields: LifecycleFields, ifLatest?: string): Promise<ProxyEntry | null>;
}

export function lifecycleState<T extends { type: string; kind: string }>(records: readonly T[]) {
  let start: T | undefined;
  let stop: T | undefined;
  let active = false;
  for (const entry of records) {
    if (entry.kind !== "proxy") continue;
    if (entry.type === "start") {
      start = entry;
      active = true;
    } else if (entry.type === "stop") {
      stop = entry;
      active = false;
    }
  }
  return { active, start, stop };
}

export function isSendingFollowClaim(entry: { type: string; state?: unknown }): boolean {
  return entry.type === "follow_claim" && entry.state === "sending";
}

export function stopAction(entry?: {
  type: string;
  state?: string;
}): "stop" | "cancel" | "read_back" {
  if (isReversingAct(entry)) return "read_back";
  switch (entry?.type) {
    case "intent":
      return "cancel";
    case "sending":
    case "sent":
      return "read_back";
    case "follow_claim":
      return isSendingFollowClaim(entry) ? "read_back" : "stop";
    default:
      return "stop";
  }
}

const ITEM_PHASES = [
  "found",
  "judging",
  "verdict",
  "retry",
  "owner_wait",
  "intent",
  "sending",
  "sent",
  "confirmed",
  "unknown",
  "cancelled",
  "stale_caught",
  "next_due",
  "followed",
  "owner_answer",
  "handled",
  "follow_claim",
];

function revisionKey(entry: ProxyEntry): string {
  return JSON.stringify([
    entry.kind,
    entry.item,
    entry.revision === undefined ? null : stableRevision(entry.revision as JsonValue),
  ]);
}

export function itemPhases(records: readonly ProxyEntry[]) {
  const revisions = new Map<string, { entry: ProxyEntry; judge?: string }>();
  const acts = new Map<string, { entry: ProxyEntry; judge?: string }>();
  const sending = new Map<string, { entry: ProxyEntry; judge?: string }>();
  const sendingIdsByKey = new Map<string, string>();
  for (const entry of records) {
    if (!entry.item || !ITEM_PHASES.includes(entry.type)) continue;
    if (entry.type === "handled" && entry.state !== "closed") continue;
    const key = revisionKey(entry);
    const prior = revisions.get(key);
    const judge = typeof entry.judge_session === "string" ? entry.judge_session : prior?.judge;
    recordActCheckpoint(acts, entry, judge);
    if (isSendingFollowClaim(entry)) {
      if (typeof entry.action_key === "string" && entry.action_key) {
        const operation = JSON.stringify([key, entry.action_key]);
        const superseded = sendingIdsByKey.get(operation);
        if (superseded) sending.delete(superseded);
        sendingIdsByKey.set(operation, entry.id);
      }
      sending.set(entry.id, { entry, judge });
    }
    if (entry.type === "followed" && typeof entry.claim_id === "string") {
      const claim = sending.get(entry.claim_id);
      if (claim && revisionKey(claim.entry) === key) sending.delete(entry.claim_id);
    }
    revisions.set(key, { entry, judge });
  }
  const latest = [...revisions.values()];
  for (const claim of sending.values()) {
    if (revisions.get(revisionKey(claim.entry))?.entry.id !== claim.entry.id) latest.push(claim);
  }
  latest.push(...pendingActCheckpoints(acts, (entry) => revisions.get(revisionKey(entry))?.entry));
  return latest;
}

export function stopWork(records: readonly ProxyEntry[]) {
  return itemPhases(records)
    .filter(({ entry }) => entry.type === "judging" || stopAction(entry) !== "stop")
    .map(({ entry, judge }) => ({
      kind: entry.kind,
      item: entry.item,
      ...(entry.revision === undefined ? {} : { revision: entry.revision }),
      phase: entry.type,
      ...(judge === undefined ? {} : { judge_session: judge }),
      ...(entry.type === "follow_claim" && { worker_session: entry.session }),
      action: stopAction(entry),
      entry_id: entry.id,
    }));
}

export async function stopLifecycle(store: StopLedger, reason: string) {
  const before = await store.read();
  const state = lifecycleState(before);
  const stop =
    !state.active && state.stop
      ? state.stop
      : await store.append({
          type: "stop",
          kind: "proxy",
          state: "stopped",
          reason,
          work: stopWork(before),
        });
  if (!stop) throw new Error("The stop record was not written");
  for (const { entry, judge } of itemPhases(await store.read())) {
    if (stopAction(entry) !== "cancel") continue;
    await store.append(
      {
        kind: entry.kind,
        type: "cancelled",
        state: "cancelled",
        item: entry.item,
        project: entry.project,
        revision: entry.revision,
        arrived: entry.arrived,
        revision_arrived: entry.revision_arrived,
        request_seq: entry.request_seq,
        mode: entry.mode,
        intent_id: entry.id,
        judge_session: judge,
        stop_id: stop.id,
        reason,
      },
      entry.id
    );
  }
  return stopWork(await store.read());
}
