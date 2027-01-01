import type { ProxyConfig } from "../../lib/config.ts";
import { lifecycleState } from "../../lib/lifecycle-state.ts";
import type { ReadPath } from "./dispatch-source.ts";
import { sameAttribution } from "./identity.ts";
import {
  currentRevisionEntry,
  type FollowRecord,
  followDue,
  followFields,
  followReadyAt,
  latestDecisionEntries,
} from "./records.ts";
import type {
  FollowAction,
  FollowDecision,
  FollowDue,
  FollowInspection,
  FollowWrite,
} from "./types.ts";
import { readActionReceipt, readFollowAttribution } from "./write-record.ts";

export const FOLLOW_CLAIM_WINDOW_MS = 20 * 60_000;

export interface FollowSnapshot {
  records: readonly FollowRecord[];
  due: ProxyConfig["due"];
  now: Date;
  mode(decision: FollowDecision): "off" | "shadow" | "decide";
}

export interface FollowRuntime {
  read(): Promise<FollowSnapshot>;
  inspect(due: FollowDue, mark: string): Promise<FollowInspection>;
  readDispatch?: ReadPath;
  append(
    fields: { kind: string; type: string; [key: string]: unknown },
    ifLatest?: string
  ): Promise<FollowRecord | undefined>;
  reportCommitted?(fields: FollowWrite, at: string): Promise<void>;
  reportUnknown?(fields: FollowWrite): Promise<void>;
  reportReadFailure?(pending: FollowDue, error: unknown): Promise<void>;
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
  return {
    mode,
    latest: currentRevisionEntry(snapshot.records, pending.decision)?.id,
    ready: followReadyAt(snapshot.records, pending, snapshot.due) <= snapshot.now.getTime(),
  };
}

export function claimHead(records: readonly FollowRecord[], pending: FollowDue, id: string) {
  const claim = records.findLast(
    (entry) => entry.follow && followDue(entry.follow).decision.receipt === pending.decision.receipt
  );
  if (claim?.id === id) return currentRevisionEntry(records, pending.decision)?.id;
}

export async function finishClaim(
  runtime: Pick<FollowRuntime, "read" | "append">,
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

export async function cancelFollowClaim(
  runtime: FollowRuntime,
  pending: FollowDue,
  claim: FollowRecord
) {
  const mode = claim.mode === "decide" ? "decide" : "shadow";
  await finishClaim(runtime, pending, claim.id, {
    ...followFields(pending, mode),
    type: "followed",
    state: "cancelled",
    next: pending,
    cancelled_claim: claim.id,
  });
  return { state: "inactive" };
}

export function provenUnsentReceipt(claim: FollowRecord, action: FollowAction) {
  const source = action.retrySource;
  const previous = claim.action_retry_of;
  if (!source || typeof previous !== "string" || claim.action_comment !== source.comment) return;
  const prefix = `${source.comment}#delivery-attempt-`;
  const attempt = previous === source.comment ? 1 : Number(previous.slice(prefix.length));
  if (
    action.type === "notify" &&
    claim.action_type === "notify" &&
    claim.action_target === action.target &&
    (previous === source.comment || previous === `${prefix}${attempt}`) &&
    Number.isSafeInteger(attempt) &&
    attempt > 0 &&
    action.retryOf === `${prefix}${attempt + 1}` &&
    sameAttribution(readFollowAttribution(claim.action_writer), source.attribution) &&
    source.attribution
  )
    return { ref: action.retryOf, ...source.attribution };
}

function canSendFollowAction(
  records: readonly FollowRecord[],
  pending: FollowDue,
  action: FollowAction
) {
  if (
    action.write &&
    records.some((entry) => {
      if (entry.type !== "followed" || entry.action_outcome !== "unknown" || !entry.follow)
        return false;
      const prior = followDue(entry.follow);
      return prior.decision.receipt === pending.decision.receipt && prior.step === pending.step;
    })
  )
    return false;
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
    if (prior.step !== pending.step || prior.decision.receipt !== pending.decision.receipt)
      return false;
    if (deploymentRecipient && prior.decision.kind === "deployments") {
      return (
        typeof entry.action_target === "string" &&
        mention.exec(entry.action_target)?.[1]?.toLowerCase() === deploymentRecipient
      );
    }
    return entry.action_target === action.target;
  });
  if (!action.retryOf) return sending === undefined;
  if (!sending) return false;
  const dispatch = pending.decision.kind === "approvals" || pending.decision.kind === "questions";
  return records.some((entry) => {
    if (entry.type !== "followed" || entry.claim_id !== sending.id) return false;
    if (!dispatch) return entry.action_receipt === action.retryOf;
    const receipt =
      readActionReceipt(entry.action_receipt) ??
      (entry.action_receipt === undefined ? provenUnsentReceipt(sending, action) : undefined);
    return (
      receipt?.ref === action.retryOf && sameAttribution(receipt, action.retrySource?.attribution)
    );
  });
}

export function selectFollowAction(
  records: readonly FollowRecord[],
  pending: FollowDue,
  observed: FollowInspection,
  sending?: string,
  replay?: FollowWrite
) {
  const candidates = observed.retries ?? (observed.action ? [observed.action] : []);
  const eligible = candidates.filter((action) =>
    replay
      ? action.write?.key === replay.key &&
        action.write.item === replay.item &&
        action.write.operation === replay.operation
      : canSendFollowAction(
          sending ? records.filter((entry) => entry.id !== sending) : records,
          pending,
          action
        )
  );
  if (eligible.length === 1) return eligible[0];
}
