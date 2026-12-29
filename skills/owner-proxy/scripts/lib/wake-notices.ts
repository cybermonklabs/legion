import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyEntry } from "./entry.ts";
import { liveGrants } from "./lifecycle-status.ts";
import { VERDICT_AFTER_ARRIVAL_MS, VERDICT_AFTER_FREE_MS } from "./wake-queue.ts";
import { itemKey, stableRevision, type WakeState } from "./wake-state.ts";

const DAY_MS = 24 * 60 * 60_000;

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

export async function reportGrantExpiry(state: WakeState, start: ProxyEntry): Promise<void> {
  const status = await liveGrants(start);
  if (!status.grants) return;
  const latest = new Map<string, { id: string; at: number; expires: string }>();
  for (const { secret, grant_id, expires_at } of status.grants) {
    if (typeof expires_at !== "string") continue;
    const at = Date.parse(expires_at);
    if (Number.isFinite(at) && (latest.get(secret)?.at ?? -Infinity) < at) {
      latest.set(secret, { id: grant_id, at, expires: expires_at });
    }
  }
  for (const [secret, grant] of latest) {
    if (grant.at - state.runtime.now.getTime() >= DAY_MS) continue;
    await state.report({
      type: "grant_expiring",
      key: `grant_expiring:${grant.id}`,
      message: `The grant for ${secret} expires at ${grant.expires}.`,
    });
  }
}

export async function reportDeadlines(state: WakeState, work: readonly WorkItem[]): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  const now = state.runtime.now.getTime();
  for (const item of work) {
    if (!["new", "changed", "resume"].includes(item.reason)) continue;
    const found = state.found.get(itemKey(item.kind, item.item));
    const arrived = Date.parse(item.arrived);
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
        message: `${item.item} waited ${Math.floor(queueWait / 60_000)} minutes for a judging slot.`,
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
        message: `${item.item} has no verdict at its deadline ${new Date(deadline).toISOString()}.`,
      });
    }
  }
}
