import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import { asObject } from "./json.ts";
import { requestMicros } from "./judge-request.ts";
import { isSendingFollowClaim } from "./lifecycle-state.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { judgeActivity, planQueue, recordedJudgeLimits } from "./wake-queue.ts";
import { itemKey, stableRevision, type WakeEntry, type WakeState } from "./wake-state.ts";

export { judgeActivity } from "./wake-queue.ts";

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
    case "verdict_before":
      return "resume";
    case "sending":
    case "sent":
    case "intent":
      return "intent";
    case "next_due":
      return typeof entry.due === "string" && Date.parse(entry.due) <= now ? "overdue" : undefined;
    case "verdict":
      return entry.mode === "decide" && entry.verdict === "act" ? "intent" : undefined;
    default:
      return undefined;
  }
}

function keyForRevision(entry: WakeEntry): string {
  return JSON.stringify([
    entry.kind,
    entry.item,
    stableRevision(entry.revision as JsonValue),
    requestMicros(entry.revision_arrived)?.toString(),
    entry.request_seq,
    ...(entry.last_reply_at == null ? [] : [requestMicros(entry.last_reply_at)?.toString()]),
  ]);
}

function sampleKey(entry: WakeEntry): string {
  return JSON.stringify([entry.kind, entry.item, stableRevision(entry.revision as JsonValue)]);
}

async function confirmedDependency(
  state: WakeState,
  entry: WakeEntry,
  sampleDraws: ReadonlyMap<string, boolean>
): Promise<boolean> {
  const dependency = asObject(entry.depends_on);
  if (typeof dependency?.item !== "string" || dependency.revision === undefined) return false;
  const record = state.latest.get(itemKey(entry.kind, dependency.item));
  if (
    record?.revision === undefined ||
    stableRevision(record.revision as JsonValue) !==
      stableRevision(dependency.revision as JsonValue)
  )
    return false;
  if (record.type === "confirmed") return record.action === "approve";
  if (record.type !== "verdict") return false;

  let reason: string;
  if (record.verdict === "hold") reason = "The dependency was held";
  else if (record.verdict === "cannot_judge") reason = "The dependency ended as cannot_judge";
  else if (record.sample === true || sampleDraws.get(sampleKey(record)))
    reason = "The dependency was sampled";
  else return false;

  const { id: _id, at: _at, ...fields } = entry;
  await state.append({ ...fields, type: "owner_wait", state: "owner_wait", reason });
  return false;
}

export async function listWork(
  state: WakeState,
  eligibleOverdue?: ReadonlySet<string>,
  remainsWithOwner?: (kind: string, item: string) => boolean
) {
  checkWakeDeadline();
  const now = (state.runtime.clock?.() ?? state.runtime.now).getTime();
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const judges = judgeActivity(state.records);
  if (state.runtime.judgeRunning) {
    for (const [session, judge] of judges) {
      checkWakeDeadline();
      if (judge.ended === undefined && !(await state.runtime.judgeRunning(session)))
        judge.ended = now;
    }
  }
  const recordedSlots = new Map<string, string>();
  const sampleDraws = new Map<string, boolean>();
  for (const entry of state.records) {
    if (
      entry.type === "slot_free" &&
      entry.revision !== undefined &&
      typeof entry.free_at === "string"
    ) {
      recordedSlots.set(keyForRevision(entry), entry.free_at);
    }
    if (
      entry.type === "sample_draw" &&
      entry.revision !== undefined &&
      typeof entry.sampled === "boolean"
    ) {
      sampleDraws.set(sampleKey(entry), entry.sampled);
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
  const pendingSamples: Array<{ kind: string; item: string; revision: unknown; reason: string }> =
    [];
  const unreadableScopes = new Set<string>();
  for (const [key, entry] of candidates) {
    checkWakeDeadline();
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
      try {
        if (!(await scope.allowsWork(entry.item, entry.project))) continue;
      } catch (error) {
        if (error instanceof WakeDeadlineExceeded) throw error;
        unreadableScopes.add(entry.kind);
        await state.report({
          type: "source_unreadable",
          kind: entry.kind,
          message: `The ${entry.kind} queued work scope could not be read: ${String(error)}`,
        });
        continue;
      }
    }
    if (entry.type === "verdict") {
      if (mode !== "decide") continue;
      const sampled = sampleDraws.get(sampleKey(entry));
      if (sampled === undefined && state.runtime.config?.sample !== undefined) {
        pendingSamples.push({
          kind: entry.kind,
          item: entry.item,
          revision: entry.revision,
          reason: "Waiting for a durable sample draw for this revision",
        });
        continue;
      }
      if (sampled || entry.sample === true) continue;
      if (entry.depends_on !== undefined && !(await confirmedDependency(state, entry, sampleDraws)))
        continue;
    }
    const freeAt =
      recordedSlots.get(keyForRevision(found)) ??
      (typeof found.free_at === "string" ? found.free_at : null);
    const revisionArrived = entry.revision_arrived ?? found.revision_arrived;
    const requestSequence = entry.request_seq ?? found.request_seq;
    const lastReplyAt = found.last_reply_at;
    const item: WorkItem = {
      kind: entry.kind,
      item: entry.item,
      entry_id: entry.id,
      revision: entry.revision as JsonValue,
      mode,
      arrived,
      ...(typeof revisionArrived === "string" && { revision_arrived: revisionArrived }),
      ...(typeof requestSequence === "number" && { request_seq: requestSequence }),
      ...(lastReplyAt === null || typeof lastReplyAt === "string"
        ? { last_reply_at: lastReplyAt }
        : {}),
      ...(observedAt && { observed_at: observedAt }),
      ...(typeof found.source_observed_at === "string" && {
        source_observed_at: found.source_observed_at,
      }),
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
    if (
      (entry.type === "judging" || entry.type === "verdict_before") &&
      judgeSession &&
      judges.get(judgeSession)?.ended === undefined
    ) {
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
  checkWakeDeadline();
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
      revision_arrived: item.revision_arrived,
      request_seq: item.request_seq,
      ...(item.last_reply_at !== undefined && { last_reply_at: item.last_reply_at }),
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
    pendingSamples,
    running: plan.running,
  };
}
