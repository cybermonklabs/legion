import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { stringField } from "./json.ts";
import { VERDICT_AFTER_ARRIVAL_MS, VERDICT_AFTER_FREE_MS } from "./wake-queue.ts";
import { itemKey, stableRevision, type WakeState } from "./wake-state.ts";

export function isActNotice({ type }: ProxyFailure) {
  return type === "unknown_write" || type === "stale_caught" || type === "pre_send_failure";
}

export async function reportActNotices(state: WakeState): Promise<void> {
  const attempted = new Set(
    state.records
      .filter(({ type }) => type === "report")
      .flatMap((row) => [row.attempted_key, row.failure_key])
  );
  for (const entry of state.records) {
    const item = stringField(entry, "item");
    if (!item) continue;
    const type =
      entry.type === "unknown"
        ? "unknown_write"
        : entry.type === "stale_caught" && entry.state !== "undo_pending"
          ? "stale_caught"
          : entry.act_failure === "pre_send_failure"
            ? "pre_send_failure"
            : undefined;
    if (!type) continue;
    const key = `${type}:${entry.id}`;
    if (attempted.has(key)) continue;
    const message = [
      stringField(entry, "reason") || `The write for ${item} has no confirmed source receipt.`,
      type === "stale_caught" && stringField(entry, "undo_state"),
    ]
      .filter(Boolean)
      .join(". ");
    await state.report({
      type,
      key,
      message,
      at: entry.at,
      item,
      kind: entry.kind,
      session: stringField(entry, "judge_session") || undefined,
    });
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
  }
}

export async function reportDeadlines(state: WakeState, work: readonly WorkItem[]): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const now = state.runtime.now.getTime();
  for (const item of work) {
    if (!["new", "changed", "resume"].includes(item.reason)) continue;
    const found = state.found.get(itemKey(item.kind, item.item));
    const clock = item.arrived ?? item.observed_at;
    if (!clock) continue;
    const arrived = Date.parse(clock);
    const freeAt = item.free_at === null ? undefined : Date.parse(item.free_at);
    const discoveredLate =
      found?.found_by === "reconcile" && typeof found.found_at === "string"
        ? Date.parse(found.found_at)
        : undefined;
    const due = scopes.get(item.kind)?.verdictDueMs;
    const key = JSON.stringify([item.kind, item.item, stableRevision(item.revision)]);
    const queueWait = (freeAt ?? now) - arrived;
    if (due === undefined && queueWait > VERDICT_AFTER_FREE_MS) {
      await state.report({
        type: "queue_wait",
        key: `queue_wait:${key}`,
        kind: item.kind,
        item: item.item,
        message:
          item.arrived === null
            ? `${item.item} was observed waiting for at least ${Math.floor(queueWait / 60_000)} minutes before a judging slot.`
            : `${item.item} waited ${Math.floor(queueWait / 60_000)} minutes for a judging slot.`,
      });
    }
    const deadline =
      due !== undefined
        ? arrived + due
        : discoveredLate !== undefined
          ? discoveredLate + VERDICT_AFTER_FREE_MS
          : Math.min(
              arrived + VERDICT_AFTER_ARRIVAL_MS,
              (freeAt ?? Infinity) + VERDICT_AFTER_FREE_MS
            );
    if (now >= deadline) {
      await state.report({
        type: "verdict_late",
        key: `verdict_late:${key}`,
        kind: item.kind,
        item: item.item,
        message:
          item.arrived === null
            ? `${item.item} has no verdict by ${new Date(deadline).toISOString()}, based on when it was first observed pending. The gate arrival time is unknown.`
            : `${item.item} has no verdict at its deadline ${new Date(deadline).toISOString()}.`,
      });
    }
  }
}
