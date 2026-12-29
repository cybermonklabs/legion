import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import { type JudgeActivity, planQueue, VERDICT_AFTER_ARRIVAL_MS, VERDICT_AFTER_FREE_MS } from "./wake-queue.ts";
import { itemKey, lastOf, stableRevision, type WakeEntry, type WakeState } from "./wake-state.ts";

function workReason(entry: WakeEntry, found: WakeEntry, now: number): WorkItem["reason"] | undefined {
  switch (entry.type) {
    case "found": return found.reason === "changed" ? "changed" : "new";
    case "cancelled":
    case "stale_caught": return "changed";
    case "retry":
    case "judging": return "resume";
    case "sending":
    case "sent":
    case "intent": return "intent";
    case "next_due": return typeof entry.due === "string" && Date.parse(entry.due) <= now ? "overdue" : undefined;
    case "verdict": return entry.mode === "decide" && entry.verdict === "act" && !entry.sample ? "intent" : undefined;
    default: return undefined;
  }
}

function currentJudges(state: WakeState): Map<string, JudgeActivity> {
  const judges = new Map<string, JudgeActivity>();
  const claimedByItem = new Map<string, string>();
  for (const entry of state.records) {
    if (typeof entry.item !== "string" || entry.revision === undefined) continue;
    const key = itemKey(entry.kind, entry.item) + stableRevision(entry.revision as JsonValue);
    const session = typeof entry.judge_session === "string" ? entry.judge_session : claimedByItem.get(key);
    if (!session) continue;
    if (entry.type === "judging") {
      const started = Date.parse(typeof entry.started === "string" ? entry.started : entry.at);
      if (!Number.isFinite(started)) continue;
      judges.set(session, { kind: entry.kind, started, slot: typeof entry.slot === "number" ? entry.slot : undefined });
      claimedByItem.set(key, session);
    } else if (entry.type === "retry" || entry.type === "verdict" || entry.type === "cancelled") {
      const judge = judges.get(session);
      if (judge?.ended === undefined && judge) judge.ended = Date.parse(typeof entry.finished === "string" ? entry.finished : entry.at);
    }
  }
  if (state.runtime.judgeRunning) {
    for (const [session, judge] of judges) {
      if (judge.ended === undefined && !state.runtime.judgeRunning(session)) judge.ended = state.runtime.now.getTime();
    }
  }
  return judges;
}

function keyForRevision(entry: WakeEntry): string {
  return JSON.stringify([entry.kind, entry.item, stableRevision(entry.revision as JsonValue)]);
}

export async function listWork(state: WakeState, eligibleOverdue?: ReadonlySet<string>, remainsWithOwner?: (kind: string, item: string) => boolean) {
  const now = state.runtime.now.getTime();
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const judges = currentJudges(state);
  const recordedSlots = new Map<string, string>();
  for (const entry of state.records) {
    if (entry.type === "slot_free" && entry.revision !== undefined && typeof entry.free_at === "string") {
      recordedSlots.set(keyForRevision(entry), entry.free_at);
    }
  }
  const candidates = new Map(state.latest);
  if (eligibleOverdue?.size) {
    for (const due of state.records) {
      if (due.type !== "next_due" || typeof due.item !== "string" || !eligibleOverdue.has(due.id)) continue;
      const key = itemKey(due.kind, due.item);
      const current = candidates.get(key);
      if (!current || ["next_due", "owner_answer", "handled", "followed"].includes(current.type)) candidates.set(key, due);
    }
  }
  const work = new Map<string, WorkItem>();
  const inFlight: WorkItem[] = [];
  const followThrough: WorkItem[] = [];
  const queue = [];
  for (const [key, entry] of candidates) {
    if (typeof entry.item !== "string" || typeof entry.project !== "string" || entry.revision === undefined) continue;
    if (remainsWithOwner?.(entry.kind, entry.item)) continue;
    const found = state.found.get(key) ?? entry;
    const scope = scopes.get(entry.kind);
    const mode = scope?.mode(entry.project);
    if (!scope || !mode || mode === "off") continue;
    const arrived = typeof found.arrived === "string" ? found.arrived : found.at;
    const reason = workReason(entry, found, now);
    const judgeSession = typeof entry.judge_session === "string" ? entry.judge_session : undefined;
    if (!reason || (reason === "overdue" && eligibleOverdue && !eligibleOverdue.has(entry.id))) continue;
    const freeAt = recordedSlots.get(keyForRevision(entry)) ?? (typeof found.free_at === "string" ? found.free_at : null);
    const item: WorkItem = {
      kind: entry.kind, item: entry.item, entry_id: entry.id, revision: entry.revision as JsonValue,
      mode, arrived, free_at: freeAt, reason, project: entry.project, judge_session: judgeSession,
    };
    if (reason === "overdue" || reason === "intent") {
      followThrough.push(item);
      continue;
    }
    if (entry.type === "judging" && judgeSession && judges.get(judgeSession)?.ended === undefined) {
      inFlight.push(item);
      continue;
    }
    work.set(key, item);
    queue.push({
      id: key, kind: entry.kind, arrived: Date.parse(arrived), freeAt: freeAt ? Date.parse(freeAt) : undefined,
      verdictDueMs: scope.verdictDueMs, cap: scope.cap,
    });
  }
  const previous = lastOf(state.records, "wake")?.limit;
  const plan = planQueue(queue, [...judges.values()], now, typeof previous === "number" ? previous : undefined);
  for (const { id, slot, freeAt } of plan.ready) {
    const item = work.get(id);
    if (!item) continue;
    item.slot = slot;
    if (item.free_at !== null) continue;
    item.free_at = new Date(freeAt).toISOString();
    await state.append({
      kind: item.kind, type: "slot_free", item: item.item, project: item.project,
      revision: item.revision, mode: item.mode, free_at: item.free_at, slot,
    });
  }
  return {
    work: [...plan.work.flatMap(({ id }) => {
      const item = work.get(id);
      return item ? [item] : [];
    }), ...followThrough],
    in_flight: inFlight,
    limit: plan.limit,
    running: plan.running,
  };
}

export async function reportDeadlines(state: WakeState, work: readonly WorkItem[]): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const now = state.runtime.now.getTime();
  for (const item of work) {
    if (!["new", "changed", "resume"].includes(item.reason)) continue;
    const found = state.found.get(itemKey(item.kind, item.item));
    const arrived = Date.parse(item.arrived);
    const freeAt = item.free_at === null ? undefined : Date.parse(item.free_at);
    const discoveredLate = (found?.found_by === "reconcile" && typeof found.found_at === "string")
      ? Date.parse(found.found_at) : undefined;
    const due = scopes.get(item.kind)?.verdictDueMs;
    const key = JSON.stringify([item.kind, item.item, stableRevision(item.revision)]);
    const queueWait = (freeAt ?? now) - arrived;
    if (due === undefined && queueWait > VERDICT_AFTER_FREE_MS) {
      await state.report({
        type: "queue_wait",
        key: `queue_wait:${key}`,
        kind: item.kind,
        item: item.item,
        message: `${item.item} waited ${Math.floor(queueWait / 60_000)} minutes for a judging slot.`,
      });
    }
    const deadline = due !== undefined ? arrived + due
      : discoveredLate !== undefined ? discoveredLate + VERDICT_AFTER_FREE_MS
      : Math.min(arrived + VERDICT_AFTER_ARRIVAL_MS, (freeAt ?? Infinity) + VERDICT_AFTER_FREE_MS);
    if (now >= deadline) {
      await state.report({
        type: "verdict_late",
        key: `verdict_late:${key}`,
        kind: item.kind,
        item: item.item,
        message: `${item.item} has no verdict at its deadline ${new Date(deadline).toISOString()}.`,
      });
    }
  }
}
