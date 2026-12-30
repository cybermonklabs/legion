import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import { isSendingFollowClaim } from "./lifecycle-state.ts";
import { type JudgeActivity, planQueue, recordedJudgeLimits } from "./wake-queue.ts";
import { itemKey, stableRevision, type WakeEntry, type WakeState } from "./wake-state.ts";

function workReason(
  entry: WakeEntry,
  found: WakeEntry,
  now: number
): WorkItem["reason"] | undefined {
  switch (entry.type) {
    case "found":
      return found.reason === "changed" ? "changed" : "new";
    case "cancelled":
    case "stale_caught":
      return "changed";
    case "retry":
    case "judging":
      return "resume";
    case "sending":
    case "sent":
    case "intent":
      return "intent";
    case "next_due":
      return typeof entry.due === "string" && Date.parse(entry.due) <= now ? "overdue" : undefined;
    case "verdict":
      return entry.mode === "decide" && entry.verdict === "act" && !entry.sample
        ? "intent"
        : undefined;
    default:
      return undefined;
  }
}

export function judgeActivity(records: readonly WakeEntry[]): Map<string, JudgeActivity> {
  const judges = new Map<string, JudgeActivity>();
  const claimedByItem = new Map<string, string>();
  for (const entry of records) {
    if (typeof entry.item !== "string" || entry.revision === undefined) continue;
    const key = itemKey(entry.kind, entry.item) + stableRevision(entry.revision as JsonValue);
    const session =
      typeof entry.judge_session === "string" ? entry.judge_session : claimedByItem.get(key);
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
    } else if (entry.type === "retry" || entry.type === "verdict" || entry.type === "cancelled") {
      const judge = judges.get(session);
      if (judge?.ended === undefined && judge)
        judge.ended = Date.parse(typeof entry.finished === "string" ? entry.finished : entry.at);
    }
  }
  return judges;
}

function keyForRevision(entry: WakeEntry): string {
  return JSON.stringify([entry.kind, entry.item, stableRevision(entry.revision as JsonValue)]);
}

export async function listWork(
  state: WakeState,
  eligibleOverdue?: ReadonlySet<string>,
  remainsWithOwner?: (kind: string, item: string) => boolean
) {
  const now = (state.runtime.clock?.() ?? state.runtime.now).getTime();
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const judges = judgeActivity(state.records);
  if (state.runtime.judgeRunning) {
    for (const [session, judge] of judges) {
      if (judge.ended === undefined && !state.runtime.judgeRunning(session)) judge.ended = now;
    }
  }
  const recordedSlots = new Map<string, string>();
  for (const entry of state.records) {
    if (
      entry.type === "slot_free" &&
      entry.revision !== undefined &&
      typeof entry.free_at === "string"
    ) {
      recordedSlots.set(keyForRevision(entry), entry.free_at);
    }
  }
  const candidates = [...state.latest];
  if (eligibleOverdue?.size) {
    for (const due of state.records) {
      if (
        (due.type !== "next_due" && !isSendingFollowClaim(due)) ||
        typeof due.item !== "string" ||
        !eligibleOverdue.has(due.id)
      )
        continue;
      const key = itemKey(due.kind, due.item);
      if (state.latest.get(key)?.id !== due.id) candidates.push([key, due]);
    }
  }
  const work = new Map<string, WorkItem>();
  const inFlight: WorkItem[] = [];
  const followThrough: WorkItem[] = [];
  const queue = [];
  const unreadableScopes = new Set<string>();
  for (const [key, entry] of candidates) {
    if (
      typeof entry.item !== "string" ||
      typeof entry.project !== "string" ||
      entry.revision === undefined
    )
      continue;
    if (remainsWithOwner?.(entry.kind, entry.item)) continue;
    const found =
      entry.type === "next_due" || isSendingFollowClaim(entry)
        ? entry
        : (state.found.get(key) ?? entry);
    const scope = scopes.get(entry.kind);
    const mode = scope?.mode(entry.project);
    if (!scope || !mode || mode === "off") continue;
    const arrived =
      found.arrived === null || typeof found.arrived === "string" ? found.arrived : found.at;
    const observedAt = typeof found.observed_at === "string" ? found.observed_at : undefined;
    const time = arrived ?? observedAt;
    if (time === undefined) continue;
    const reason =
      eligibleOverdue?.has(entry.id) && isSendingFollowClaim(entry)
        ? "overdue"
        : workReason(entry, found, now);
    const judgeSession = typeof entry.judge_session === "string" ? entry.judge_session : undefined;
    if (!reason || (reason === "overdue" && eligibleOverdue && !eligibleOverdue.has(entry.id)))
      continue;
    if (scope.allowsWork) {
      if (unreadableScopes.has(entry.kind)) continue;
      let allowed: boolean;
      try {
        allowed = await scope.allowsWork(entry.item, entry.project);
      } catch (error) {
        unreadableScopes.add(entry.kind);
        state.sourceFailures.recordRead(
          entry.kind,
          "queue_scope",
          (state.runtime.clock?.() ?? state.runtime.now).toISOString(),
          { cause: String(error), read: `The ${entry.kind} queued work scope` }
        );
        continue;
      }
      state.sourceFailures.recordRead(
        entry.kind,
        "queue_scope",
        (state.runtime.clock?.() ?? state.runtime.now).toISOString()
      );
      if (!allowed) continue;
    }
    const freeAt =
      recordedSlots.get(keyForRevision(entry)) ??
      (typeof found.free_at === "string" ? found.free_at : null);
    const item: WorkItem = {
      kind: entry.kind,
      item: entry.item,
      entry_id: entry.id,
      revision: entry.revision as JsonValue,
      mode,
      arrived,
      ...(observedAt && { observed_at: observedAt }),
      ...(typeof found.observation_source === "string" && {
        observation_source: found.observation_source,
      }),
      free_at: freeAt,
      reason,
      project: entry.project,
      judge_session: judgeSession,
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
      id: key,
      kind: entry.kind,
      arrived: Date.parse(time),
      freeAt: freeAt ? Date.parse(freeAt) : undefined,
      verdictDueMs: scope.verdictDueMs,
      cap: scope.cap,
    });
  }
  const limits = recordedJudgeLimits(state.records);
  const plan = planQueue(queue, [...judges.values()], now, limits.at(-1)?.limit, limits);
  for (const { id, slot, freeAt } of plan.ready) {
    const item = work.get(id);
    if (!item) continue;
    item.slot = slot;
    if (item.free_at !== null) continue;
    item.free_at = new Date(freeAt).toISOString();
    await state.append({
      kind: item.kind,
      type: "slot_free",
      item: item.item,
      project: item.project,
      revision: item.revision,
      mode: item.mode,
      free_at: item.free_at,
      slot,
    });
  }
  return {
    work: [
      ...plan.work.flatMap(({ id }) => {
        const item = work.get(id);
        return item ? [item] : [];
      }),
      ...followThrough,
    ],
    in_flight: inFlight,
    limit: plan.limit,
    running: plan.running,
  };
}
