import type { ProxyConfig } from "../../lib/config.ts";
import { LedgerConflictError } from "../../lib/ledger.ts";
import { isSendingFollowClaim } from "../../lib/lifecycle-state.ts";
import type { WakeState } from "../../lib/wake-state.ts";
import { FOLLOW_CLAIM_WINDOW_MS } from "./claims.ts";
import { dueFields, recordedProgress } from "./follow-result.ts";
import { recoverKeyedFollow, unknownFollowWrite } from "./keyed-recovery.ts";
import {
  currentRevisionEntry,
  followDue,
  followFields,
  followMarker,
  followReadyAt,
  latestDecisionEntries,
  latestFollowEntries,
  previousDelivery,
} from "./records.ts";
import { currentFollowDeadline, nextDue } from "./steps.ts";
import {
  type FollowSources,
  observeGitHubDecisions,
  sources,
  unreadable,
} from "./wake-discovery.ts";
import { readFollowWrite } from "./write-record.ts";

export { observeDispatchDecision } from "./wake-discovery.ts";

export async function prepareFollowWork(
  state: WakeState,
  config: ProxyConfig,
  followSources: FollowSources = sources
): Promise<ReadonlySet<string>> {
  await observeGitHubDecisions(state, config, followSources);
  const eligible = new Set<string>();
  const now = state.runtime.now.getTime();
  for (const claim of latestFollowEntries(state.records)) {
    if (!isSendingFollowClaim(claim) || now - Date.parse(claim.at) < FOLLOW_CLAIM_WINDOW_MS)
      continue;
    const write = readFollowWrite(claim);
    if (!write) continue;
    const pending = followDue(claim.follow);
    const scope = state.runtime.sources.find((source) => source.kind === pending.decision.kind);
    if (scope && scope.mode(pending.decision.project) !== "off") {
      eligible.add(claim.id);
      continue;
    }
    const snapshot = {
      records: state.records,
      now: state.runtime.now,
      due: config.due,
      mode: () => "off" as const,
    };
    try {
      await recoverKeyedFollow(
        {
          read: async () => snapshot,
          append: async (fields, ifLatest) => {
            try {
              return await state.append(fields, ifLatest);
            } catch (error) {
              if (error instanceof LedgerConflictError) return;
              throw error;
            }
          },
          reportUnknown: (write) => state.report(unknownFollowWrite(write)),
        },
        snapshot,
        claim,
        pending,
        followMarker(pending),
        write
      );
    } catch (error) {
      await unreadable(state, pending.decision.kind, pending.decision.item, write.key, error);
    }
  }
  for (const { decision, latest } of latestDecisionEntries(state.records)) {
    const source = state.runtime.sources.find((scope) => scope.kind === decision.kind);
    if (!source) continue;
    const mode = source.mode(decision.project);
    if (mode === "off") continue;
    let entry = latest;
    if (
      entry &&
      entry.type !== "next_due" &&
      entry.type !== "follow_claim" &&
      !(entry.type === "followed" && entry.next)
    )
      continue;
    const saved = entry
      ? followDue(entry.type === "followed" ? entry.next : entry.follow)
      : nextDue(decision, config.due);
    if (saved.step === "merge") continue;
    if (entry?.type === "follow_claim" && now - Date.parse(entry.at) < FOLLOW_CLAIM_WINDOW_MS)
      continue;
    const sending = entry?.type === "follow_claim" && entry.state === "sending";
    if (entry && sending && readFollowWrite(entry)) continue;
    const pending = { ...saved, due: currentFollowDeadline(saved, config.due) };
    const key = JSON.stringify([decision.receipt, pending.step]);
    try {
      if (!entry || entry.type === "followed" || (!sending && pending.due !== saved.due)) {
        entry = await state.append(
          dueFields(pending, mode),
          currentRevisionEntry(state.records, decision)?.id
        );
      }
      if (!sending && followReadyAt(state.records, pending, config.due) > now) continue;
      const observed = await followSources.inspect(
        pending,
        followMarker(pending),
        config,
        true,
        source.mode.bind(source)
      );
      if (observed.outOfScope) continue;
      if (observed.readFailure)
        await unreadable(state, decision.kind, decision.item, key, observed.readFailure.error);
      if (observed.progress) {
        await state.append(
          {
            ...recordedProgress(pending, observed.progress, mode),
            ...(sending && { claim_id: entry.id }),
          },
          currentRevisionEntry(state.records, decision)?.id ?? entry.id
        );
        continue;
      }
      if (observed.delivered && !previousDelivery(state.records, pending)) {
        await state.append(
          {
            ...followFields(pending, mode),
            type: "followed",
            state: "delivery_found",
            delivery: observed.delivered,
            next: pending,
            ...(sending && { claim_id: entry.id }),
          },
          currentRevisionEntry(state.records, decision)?.id ?? entry.id
        );
        continue;
      }
      if (entry.type === "follow_claim" && !sending) {
        entry = await state.append(
          dueFields(pending, mode),
          currentRevisionEntry(state.records, decision)?.id ?? entry.id
        );
      }
      eligible.add(entry.id);
    } catch (error) {
      if (error instanceof LedgerConflictError) continue;
      await unreadable(state, decision.kind, decision.item, key, error);
    }
  }
  return eligible;
}
