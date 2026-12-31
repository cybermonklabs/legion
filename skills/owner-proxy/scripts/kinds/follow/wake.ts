import type { ProxyConfig } from "../../lib/config.ts";
import { LedgerConflictError } from "../../lib/ledger.ts";
import type { WakeState } from "../../lib/wake-state.ts";
import { FOLLOW_CLAIM_WINDOW_MS } from "./claims.ts";
import { dueFields, recordedProgress } from "./follow-result.ts";
import {
  currentRevisionEntry,
  followDue,
  followFields,
  followMarker,
  latestDecisionEntries,
  previousDelivery,
} from "./records.ts";
import { nextDue } from "./steps.ts";
import {
  type FollowSources,
  observeGitHubDecisions,
  sources,
  unreadable,
} from "./wake-discovery.ts";

export { observeDispatchDecision } from "./wake-discovery.ts";

export async function prepareFollowWork(
  state: WakeState,
  config: ProxyConfig,
  followSources: FollowSources = sources
): Promise<ReadonlySet<string>> {
  await observeGitHubDecisions(state, config, followSources);
  const eligible = new Set<string>();
  const now = state.runtime.now.getTime();
  for (const { decision, latest } of latestDecisionEntries(state.records)) {
    const source = state.runtime.sources.find((scope) => scope.kind === decision.kind);
    if (!source) continue;
    const mode = source.mode(decision.project);
    if (mode === "off") continue;
    let entry = latest;
    if (!entry || (entry.type === "followed" && entry.next)) {
      const pending = entry ? followDue(entry.next) : nextDue(decision, config.due);
      if (pending.step === "merge") continue;
      entry = await state.append(dueFields(pending, mode));
    }
    if (entry.type !== "next_due" && entry.type !== "follow_claim") continue;
    const pending = followDue(entry.follow);
    if (
      pending.step === "merge" ||
      Date.parse(pending.due) > now ||
      (entry.type === "follow_claim" && now - Date.parse(entry.at) < FOLLOW_CLAIM_WINDOW_MS)
    )
      continue;
    const sending = entry.type === "follow_claim" && entry.state === "sending";
    const key = JSON.stringify([decision.receipt, pending.step]);
    try {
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
      if (entry.type === "follow_claim" && !sending)
        entry = await state.append(dueFields(pending, mode));
      eligible.add(entry.id);
    } catch (error) {
      if (error instanceof LedgerConflictError) continue;
      await unreadable(state, decision.kind, decision.item, key, error);
    }
  }
  return eligible;
}
