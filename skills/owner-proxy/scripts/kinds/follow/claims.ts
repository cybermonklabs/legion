import type { ProxyConfig } from "../../lib/config.ts";
import { lifecycleState } from "../../lib/lifecycle-state.ts";
import {
  currentRevisionEntry,
  type FollowRecord,
  followDue,
  followFields,
  latestDecisionEntries,
} from "./records.ts";
import type { FollowAction, FollowDecision, FollowDue, FollowInspection } from "./types.ts";

export interface FollowSnapshot {
  records: readonly FollowRecord[];
  due: ProxyConfig["due"];
  now: Date;
  mode(decision: FollowDecision): "off" | "shadow" | "decide";
}

export interface FollowRuntime {
  read(): Promise<FollowSnapshot>;
  inspect(due: FollowDue, mark: string): Promise<FollowInspection>;
  append(
    fields: { kind: string; type: string; [key: string]: unknown },
    ifLatest?: string
  ): Promise<FollowRecord | undefined>;
}

export function activeEntry(snapshot: FollowSnapshot, id: string, pending: FollowDue) {
  const lifecycle = lifecycleState(snapshot.records);
  if (lifecycle.stop && !lifecycle.active) return;
  const mode = snapshot.mode(pending.decision);
  if (mode === "off") return;
  const current = latestDecisionEntries(snapshot.records).find(
    ({ decision }) => decision.receipt === pending.decision.receipt
  );
  if (current?.latest?.id !== id) return;
  return { mode, latest: currentRevisionEntry(snapshot.records, pending.decision)?.id };
}

export function claimHead(records: readonly FollowRecord[], pending: FollowDue, id: string) {
  const claim = records.findLast(
    (entry) => entry.follow && followDue(entry.follow).decision.receipt === pending.decision.receipt
  );
  if (claim?.id === id) return currentRevisionEntry(records, pending.decision)?.id;
}

export async function finishClaim(
  runtime: FollowRuntime,
  pending: FollowDue,
  id: string,
  fields: Parameters<FollowRuntime["append"]>[0]
) {
  for (let attempt = 0; attempt < 5; attempt++) {
    const latest = claimHead((await runtime.read()).records, pending, id);
    if (!latest) return;
    const result = await runtime.append({ ...fields, claim_id: id }, latest);
    if (result) return result;
  }
  throw new Error(`Could not finish follow-through claim ${id} after concurrent ledger changes`);
}

export async function cancelSending(
  runtime: FollowRuntime,
  pending: FollowDue,
  id: string,
  mode: "shadow" | "decide"
) {
  await finishClaim(runtime, pending, id, {
    ...followFields(pending, mode),
    type: "followed",
    state: "cancelled",
    next: pending,
    cancelled_claim: id,
  });
  return { state: "inactive" };
}

export function provenUnsentReceipt(claim: FollowRecord, action: FollowAction) {
  const source = action.retrySource;
  if (
    action.type === "notify" &&
    claim.action_type === "notify" &&
    claim.action_target === action.target &&
    source &&
    (claim.action_comment === source.comment ||
      (claim.action_comment === undefined && source.author && claim.session === source.author))
  )
    return action.retryOf;
}

function canSendFollowAction(
  records: readonly FollowRecord[],
  pending: FollowDue,
  action: FollowAction
) {
  const cancelled = new Set(
    records.flatMap((entry) =>
      entry.type === "followed" && typeof entry.cancelled_claim === "string"
        ? [entry.cancelled_claim]
        : []
    )
  );
  const mention = / @([a-z\d-]+)$/i;
  const deploymentRecipient =
    pending.decision.kind === "deployments" && action.type === "notify"
      ? mention.exec(action.target)?.[1]?.toLowerCase()
      : undefined;
  const sending = records.findLast((entry) => {
    if (
      entry.type !== "follow_claim" ||
      entry.state !== "sending" ||
      cancelled.has(entry.id) ||
      entry.action_type !== action.type
    )
      return false;
    const prior = followDue(entry.follow);
    if (prior.step !== pending.step) return false;
    if (deploymentRecipient && prior.decision.kind === "deployments") {
      return (
        prior.decision.item === pending.decision.item &&
        typeof entry.action_target === "string" &&
        mention.exec(entry.action_target)?.[1]?.toLowerCase() === deploymentRecipient
      );
    }
    return (
      entry.action_target === action.target && prior.decision.receipt === pending.decision.receipt
    );
  });
  if (!action.retryOf) return sending === undefined;
  if (!sending) return false;
  const provenUnsent = provenUnsentReceipt(sending, action);
  return records.some(
    (entry) =>
      entry.type === "followed" &&
      entry.claim_id === sending.id &&
      (entry.action_receipt === action.retryOf ||
        (entry.action_receipt === undefined && provenUnsent !== undefined))
  );
}

export function selectFollowAction(
  records: readonly FollowRecord[],
  pending: FollowDue,
  observed: FollowInspection
) {
  const candidates = observed.retries ?? (observed.action ? [observed.action] : []);
  const eligible = candidates.filter((action) => canSendFollowAction(records, pending, action));
  if (eligible.length === 1) return eligible[0];
}
