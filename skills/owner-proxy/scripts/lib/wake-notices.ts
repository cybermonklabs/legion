import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import { actNotice, hasOwnerNoticeReceipt } from "./failure-notice.ts";
import {
  type CapacityChange,
  capacityHistory,
  firstFreeAt,
  recordedJudgeLimits,
  VERDICT_AFTER_ARRIVAL_MS,
  VERDICT_AFTER_FREE_MS,
} from "./wake-queue.ts";
import { sendWakeReport } from "./wake-reports.ts";
import { itemKey, stableRevision, type WakeEntry, type WakeState } from "./wake-state.ts";
import { judgeActivity } from "./wake-work.ts";

export { isActNotice } from "./failure-notice.ts";

export function* unreportedActNotices(records: readonly WakeEntry[]) {
  const attempted = new Map<string, WakeEntry>();
  for (const row of records) {
    if (row.type !== "report") continue;
    if (typeof row.attempted_key === "string") attempted.set(row.attempted_key, row);
    if (typeof row.failure_key === "string") attempted.set(row.failure_key, row);
  }
  for (const entry of records) {
    const failure = actNotice(entry);
    if (!failure?.key) continue;
    const latest = attempted.get(failure.key);
    if (
      !latest ||
      (!hasOwnerNoticeReceipt(latest) &&
        !(Array.isArray(latest.delivery_pending) && latest.delivery_pending.length > 0))
    )
      yield failure;
  }
}

export async function reportActNotices(state: WakeState): Promise<void> {
  for (const failure of unreportedActNotices(state.records)) {
    if (state.runtime.reportNotice) await sendWakeReport(state, failure);
    else await state.report(failure);
  }
}

export async function reportJudgmentFailures(state: WakeState): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  for (const entry of state.records) {
    if (typeof entry.item !== "string" || typeof entry.project !== "string") continue;
    const mode = scopes.get(entry.kind)?.mode(entry.project);
    if (!mode || mode === "off") continue;
    const fields = { kind: entry.kind, item: entry.item };
    if (
      entry.type === "verdict" &&
      entry.verdict === "cannot_judge" &&
      typeof entry.cannot_judge_reason === "string"
    ) {
      await state.report({
        ...fields,
        type: "cannot_judge",
        key: `cannot_judge:${entry.id}`,
        message: entry.cannot_judge_reason,
      });
    }
    if (entry.type === "retry" && entry.attempts === 3) {
      await state.report({
        ...fields,
        type: "judge_failed",
        key: `judge_failed:${entry.id}`,
        message: `Judgement failed three times: ${String(entry.reason ?? "No error was recorded")}`,
      });
    }
    if (entry.type === "unknown") {
      await state.report({
        ...fields,
        type: "unknown_write",
        key: `unknown_write:${entry.id}`,
        message: `The write for ${entry.item} has no confirmed source receipt.`,
      });
    }
  }
}

type DeadlineItem = Pick<WorkItem, "kind" | "item" | "arrived" | "observed_at" | "free_at">;

type ItemRecord = WakeEntry & { item: string; project: string; revision: JsonValue };

function itemRecord(entry: WakeEntry): entry is ItemRecord {
  return (
    typeof entry.item === "string" &&
    typeof entry.project === "string" &&
    entry.revision !== undefined
  );
}

async function reportItemDeadline(
  state: WakeState,
  item: DeadlineItem,
  key: string,
  due: number | undefined,
  recoveryAt: number | undefined,
  written?: string
): Promise<void> {
  const clock = item.arrived ?? item.observed_at;
  if (!clock) return;
  const arrived = Date.parse(clock);
  const freeAt = item.free_at === null ? undefined : Date.parse(item.free_at);
  const at = (state.runtime.clock?.() ?? state.runtime.now).toISOString();
  const now = Date.parse(at);
  const queueWait = (freeAt ?? (written ? arrived : now)) - arrived;
  if (due === undefined && queueWait > VERDICT_AFTER_FREE_MS) {
    const minutes = Math.floor(queueWait / 60_000);
    await state.report({
      type: "queue_wait",
      key: `queue_wait:${key}`,
      kind: item.kind,
      item: item.item,
      at,
      message:
        item.arrived === null
          ? `${item.item} was observed waiting for at least ${minutes} minutes before a judging slot.`
          : `${item.item} waited ${minutes} minutes for a judging slot.`,
    });
  }
  const deadline =
    due !== undefined
      ? arrived + due
      : recoveryAt !== undefined
        ? recoveryAt + VERDICT_AFTER_FREE_MS
        : Math.min(
            arrived + VERDICT_AFTER_ARRIVAL_MS,
            (freeAt ?? Infinity) + VERDICT_AFTER_FREE_MS
          );
  if (written === undefined ? now >= deadline : Date.parse(written) > deadline) {
    const dueAt = new Date(deadline).toISOString();
    const message = written
      ? `${item.item} received its verdict at ${written}, after its deadline ${dueAt}.`
      : `${item.item} has no verdict at its deadline ${dueAt}.`;
    await state.report({
      type: "verdict_late",
      key: `verdict_late:${key}`,
      kind: item.kind,
      item: item.item,
      at,
      message:
        item.arrived === null
          ? `${message} The deadline uses first observation since arrival is unknown.`
          : message,
    });
  }
}

export async function reportDeadlines(state: WakeState, work: readonly WorkItem[]): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const found = new Map<string, ItemRecord>();
  const free = new Map<string, string>();
  const completed = new Map<string, ItemRecord>();
  const recovery = new Map<string, number>();
  const reported = new Set<unknown>();
  let history: CapacityChange[] | undefined;
  for (const entry of state.records) {
    if (entry.type === "report") reported.add(entry.key).add(entry.failure_key);
    if (!["found", "slot_free", "verdict"].includes(entry.type) || !itemRecord(entry)) continue;
    const revision = stableRevision(entry.revision);
    const identity = JSON.stringify([entry.kind, entry.item, entry.project, revision]);
    if (entry.type === "slot_free" && typeof entry.free_at === "string") {
      free.set(identity, entry.free_at);
    }
    if (entry.type === "verdict" && !completed.has(identity)) completed.set(identity, entry);
    if (entry.type !== "found" || found.has(identity)) continue;
    found.set(identity, entry);
  }
  for (const [identity, entry] of found) {
    if (typeof entry.found_at !== "string") continue;
    const discovered = Date.parse(entry.found_at);
    if (entry.found_by === "reconcile") recovery.set(identity, discovered);
    if (typeof entry.arrived !== "string") continue;
    const scope = scopes.get(entry.kind);
    if (!scope || scope.mode(entry.project) === "off") continue;
    const arrived = Date.parse(entry.arrived);
    let deadline = arrived + (scope.verdictDueMs ?? VERDICT_AFTER_ARRIVAL_MS);
    if (
      scope.verdictDueMs === undefined &&
      discovered >= arrived + VERDICT_AFTER_FREE_MS &&
      discovered < deadline
    ) {
      history ??= capacityHistory(
        recordedJudgeLimits(state.records),
        judgeActivity(state.records).values()
      );
      deadline = Math.min(
        deadline,
        firstFreeAt(history, scope, arrived, discovered) + VERDICT_AFTER_FREE_MS
      );
    }
    if (discovered >= deadline) {
      recovery.set(identity, discovered);
      const key = `late_discovery:${JSON.stringify([itemKey(entry.kind, entry.item), stableRevision(entry.revision)])}`;
      if (reported.has(key)) continue;
      await state.report({
        type: "late_discovery",
        key,
        kind: entry.kind,
        item: entry.item,
        at: entry.found_at,
        message: `${entry.item} arrived at ${entry.arrived} and was first found at ${entry.found_at}, after its verdict deadline.`,
      });
    }
  }
  for (const item of work) {
    if (!["new", "changed", "resume"].includes(item.reason)) continue;
    const revision = stableRevision(item.revision);
    const identity = JSON.stringify([item.kind, item.item, item.project, revision]);
    const key = JSON.stringify([item.kind, item.item, revision]);
    await reportItemDeadline(
      state,
      item,
      key,
      scopes.get(item.kind)?.verdictDueMs,
      recovery.get(identity)
    );
  }
  for (const [identity, entry] of completed) {
    const scope = scopes.get(entry.kind);
    if (!scope || scope.mode(entry.project) === "off") continue;
    const discovery = found.get(identity);
    const arrived = discovery?.arrived === undefined ? entry.arrived : discovery.arrived;
    const observedAt = discovery?.observed_at ?? entry.observed_at;
    const freeAt = free.get(identity) ?? entry.free_at ?? discovery?.free_at;
    const key = JSON.stringify([entry.kind, entry.item, stableRevision(entry.revision)]);
    await reportItemDeadline(
      state,
      {
        ...entry,
        arrived: typeof arrived === "string" ? arrived : null,
        observed_at: typeof observedAt === "string" ? observedAt : undefined,
        free_at: typeof freeAt === "string" ? freeAt : null,
      },
      key,
      scope.verdictDueMs,
      recovery.get(identity),
      entry.at
    );
  }
}
