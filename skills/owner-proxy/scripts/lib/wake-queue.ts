import type { JsonValue } from "../kinds/registry.ts";
import { itemKey, stableRevision, type WakeEntry } from "./wake-state.ts";

export const JUDGE_TIMEOUT_MS = 20 * 60_000;
export const VERDICT_AFTER_FREE_MS = 30 * 60_000;
export const VERDICT_AFTER_ARRIVAL_MS = 60 * 60_000;

export const DEFAULT_LIMIT = 4;
const RAISED_LIMIT = 12;

export interface QueueItem {
  id: string;
  kind: string;
  arrived: number;
  freeAt?: number;
  cap?: number;
  verdictDueMs?: number;
}

export interface JudgeActivity {
  kind: string;
  started: number;
  ended?: number;
  slot?: number;
}

export function judgeActivity(records: readonly WakeEntry[]): Map<string, JudgeActivity> {
  const judges = new Map<string, JudgeActivity>();
  const claimedByItem = new Map<string, string>();
  for (const entry of records) {
    if (typeof entry.item !== "string" || entry.revision === undefined) continue;
    const key = itemKey(entry.kind, entry.item) + stableRevision(entry.revision as JsonValue);
    const session =
      entry.type === "owner_wait" || typeof entry.judge_session !== "string"
        ? claimedByItem.get(key)
        : entry.judge_session;
    if (!session) continue;
    if (entry.type === "judging") {
      const started = Date.parse(typeof entry.started === "string" ? entry.started : entry.at);
      if (!Number.isFinite(started)) continue;
      judges.set(session, {
        kind: entry.kind,
        started,
        slot: typeof entry.slot === "number" ? entry.slot : undefined,
      });
      claimedByItem.set(key, session);
    } else if (
      entry.type === "retry" ||
      entry.type === "verdict" ||
      entry.type === "cancelled" ||
      entry.type === "owner_wait"
    ) {
      const judge = judges.get(session);
      if (judge?.ended === undefined && judge)
        judge.ended = Date.parse(typeof entry.finished === "string" ? entry.finished : entry.at);
    }
  }
  return judges;
}

export interface CapacityChange {
  at: number;
  limit?: number;
  kind?: string;
  occupied?: number;
}

type JudgeLimit = { at: number; limit: number };

export function recordedJudgeLimits(records: readonly WakeEntry[]): JudgeLimit[] {
  let active = false;
  return records.flatMap(({ type, at, limit }) => {
    if (type === "start" || type === "stop") {
      active = type === "start";
      return [{ at: Date.parse(at), limit: active ? DEFAULT_LIMIT : 0 }];
    }
    return active && type === "wake" && typeof limit === "number"
      ? [{ at: Date.parse(at), limit }]
      : [];
  });
}

export function capacityHistory(
  limits: readonly JudgeLimit[],
  activity: Iterable<JudgeActivity>
): CapacityChange[] {
  const changes: CapacityChange[] = [...limits];
  for (const { kind, started, ended } of activity) {
    changes.push({ at: started, kind, occupied: 1 });
    if (ended !== undefined && Number.isFinite(ended)) {
      changes.push({ at: ended, kind, occupied: -1 });
    }
  }
  return changes.sort((a, b) => a.at - b.at);
}

export function firstFreeAt(
  changes: readonly CapacityChange[],
  scope: { kind: string; cap?: number },
  arrived: number,
  discovered: number
): number {
  let time = arrived;
  let limit = 0;
  let running = 0;
  let kindRunning = 0;
  const cap = scope.cap ?? Infinity;
  for (const change of changes) {
    if (change.at > discovered) break;
    if (change.at > time) {
      if (running < limit && kindRunning < cap) return time;
      time = change.at;
    }
    limit = change.limit ?? limit;
    running += change.occupied ?? 0;
    if (change.kind === scope.kind) kindRunning += change.occupied ?? 0;
  }
  return running < limit && kindRunning < cap ? time : Infinity;
}

function firstEnabledSlotAt(
  limits: readonly JudgeLimit[],
  slot: number,
  from: number,
  now: number
): number {
  let time = from;
  let enabled = false;
  for (const { at, limit } of limits) {
    if (at > now) break;
    if (at > time) {
      if (enabled) return time;
      time = at;
    }
    enabled = slot < limit;
  }
  return enabled ? time : Math.max(from, now);
}

interface Slot {
  released: number;
  running?: JudgeActivity;
}

interface Allocation {
  id: string;
  slot: number;
  freeAt: number;
}

interface Projection {
  slot: number;
  available: number;
}

function timeline(activity: readonly JudgeActivity[]): Slot[] {
  const slots: Slot[] = Array.from({ length: RAISED_LIMIT }, () => ({ released: -Infinity }));
  const chronological = [...activity].sort((a, b) => a.started - b.started);
  for (const judge of chronological) {
    const slot =
      judge.slot === undefined
        ? slots.find((candidate) => !candidate.running && candidate.released <= judge.started)
        : slots[judge.slot];
    if (!slot) continue;
    if (judge.ended === undefined) {
      slot.running = judge;
    } else {
      slot.released = Math.max(slot.released, judge.ended);
    }
  }
  return slots;
}

function threatensDeadline(
  work: readonly QueueItem[],
  slots: readonly Slot[],
  now: number
): boolean {
  const baseline = slots.slice(0, DEFAULT_LIMIT);
  const projection = baseline.map(
    ({ running }, slot): Projection => ({
      slot,
      available: running ? Math.max(now, running.started + JUDGE_TIMEOUT_MS) : now,
    })
  );
  for (const { running } of slots.slice(DEFAULT_LIMIT)) {
    if (!running) continue;
    projection.sort((a, b) => a.available - b.available || a.slot - b.slot);
    const earliest = projection.find(({ available }) => available === now);
    if (earliest) earliest.available = Math.max(now, running.started + JUDGE_TIMEOUT_MS);
  }
  for (const item of work) {
    if (item.verdictDueMs !== undefined) continue;
    projection.sort((a, b) => a.available - b.available || a.slot - b.slot);
    const earliest = projection[0];
    if (!earliest) break;
    earliest.available += JUDGE_TIMEOUT_MS;
    if (earliest.available > item.arrived + VERDICT_AFTER_ARRIVAL_MS) return true;
  }
  return false;
}

export function planQueue(
  items: readonly QueueItem[],
  activity: readonly JudgeActivity[],
  now: number,
  previousLimit = DEFAULT_LIMIT,
  recordedLimits: readonly JudgeLimit[] = []
) {
  const work = [...items].sort(
    (a, b) =>
      Number(a.kind === "graph_items") - Number(b.kind === "graph_items") ||
      a.arrived - b.arrived ||
      a.id.localeCompare(b.id)
  );
  const slots = timeline(activity);
  const limit = threatensDeadline(work, slots, now) ? RAISED_LIMIT : DEFAULT_LIMIT;
  const running = activity.filter(({ ended }) => ended === undefined);
  const perKind = new Map<string, number>();
  for (const { kind } of running) perKind.set(kind, (perKind.get(kind) ?? 0) + 1);
  const available = slots
    .slice(0, limit)
    .flatMap(({ running, released }, slot) =>
      running ? [] : [{ slot, available: slot < previousLimit ? released : now }]
    )
    .sort((a, b) => a.available - b.available || a.slot - b.slot);
  const ready: Allocation[] = [];
  for (const item of work) {
    if (running.length + ready.length >= limit) break;
    const occupied = perKind.get(item.kind) ?? 0;
    if (item.cap !== undefined && occupied >= item.cap) continue;
    const slot = available.shift();
    if (!slot) break;
    const from = Math.max(item.arrived, slot.available);
    ready.push({
      id: item.id,
      slot: slot.slot,
      freeAt:
        item.freeAt ??
        (recordedLimits.length ? firstEnabledSlotAt(recordedLimits, slot.slot, from, now) : from),
    });
    perKind.set(item.kind, occupied + 1);
  }
  return { work, ready, running: running.length, limit };
}
