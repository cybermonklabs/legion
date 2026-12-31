import {
  claimHead,
  type FollowRuntime,
  type FollowSnapshot,
  finishClaim,
  provenUnsentReceipt,
} from "./claims.ts";
import { type FollowRecord, followFields, followMarker } from "./records.ts";
import { followDeadline, progressFields } from "./steps.ts";
import type {
  FollowActionResult,
  FollowDue,
  FollowInspection,
  FollowWitness,
  FollowWrite,
} from "./types.ts";
import { followWriteFields } from "./write-record.ts";

export function recordedProgress(
  pending: FollowDue,
  witness: FollowWitness,
  mode: "shadow" | "decide"
) {
  return {
    ...followFields(pending, mode),
    type: "followed",
    state: "final",
    ...progressFields(pending, witness),
  };
}

export function dueFields(pending: FollowDue, mode: "shadow" | "decide") {
  return {
    ...followFields(pending, mode),
    type: "next_due",
    state: "waiting",
    due: pending.due,
    ...(pending.decision_window_ms && { decision_window_ms: pending.decision_window_ms }),
  };
}

export async function recordFollowStall(
  runtime: FollowRuntime,
  pending: FollowDue,
  claim: string,
  mode: "shadow" | "decide",
  { now, due }: Pick<FollowSnapshot, "now" | "due">,
  {
    observed,
    delivery,
    receipt,
    actionError,
    committedWrite,
  }: {
    observed: FollowInspection;
    delivery: FollowInspection["delivered"];
    receipt: FollowActionResult;
    actionError: string | undefined;
    committedWrite: FollowWrite | undefined;
  }
) {
  const next = {
    ...pending,
    stalls: pending.stalls + 1,
    due: followDeadline(pending.step, now.toISOString(), due),
  };
  const actionReceipt =
    typeof receipt === "object" && receipt.state === "confirmed"
      ? receipt.receipt
      : typeof receipt === "string"
        ? receipt
        : undefined;
  const state = committedWrite ? "committed_unattributed" : "stalled";
  const followed = await finishClaim(runtime, pending, claim, {
    ...followFields(pending, mode),
    type: "followed",
    state,
    stalls: next.stalls,
    next,
    cause: observed.cause ?? { reason: "unresolved", evidence: pending.decision.item },
    ...(committedWrite && followWriteFields(committedWrite)),
    ...(delivery && { delivery }),
    ...(actionReceipt && { action_receipt: actionReceipt }),
    ...(actionError && { action_error: actionError }),
  });
  if (followed) {
    await runtime.append(dueFields(next, mode), followed.id);
    if (committedWrite) {
      const { key, item, operation } = committedWrite;
      try {
        await runtime.reportCommitted?.({ key: `follow-through:${key}`, item, operation });
      } finally {
        await runtime.reportUnknown?.({ key, item, operation });
      }
    }
  }
  return { state: followed ? state : "inactive", entry: followed?.id };
}

export async function recoverUnkeyedFollow(
  runtime: FollowRuntime,
  snapshot: FollowSnapshot,
  entry: FollowRecord,
  pending: FollowDue
) {
  if (!claimHead(snapshot.records, pending, entry.id)) return { state: "inactive" };
  const effective = snapshot.mode(pending.decision);
  const mode = effective === "off" ? (entry.mode === "decide" ? "decide" : "shadow") : effective;
  let observed: FollowInspection = {};
  let readError: string | undefined;
  if (effective !== "off") {
    try {
      observed = await runtime.inspect(pending, followMarker(pending));
    } catch (error) {
      readError = error instanceof Error ? error.message : String(error);
    }
  }
  const receipts = observed.retries
    ?.map((action) => provenUnsentReceipt(entry, action))
    .filter((receipt) => receipt !== undefined);
  const receipt = receipts?.length === 1 ? receipts[0] : undefined;
  const fields = observed.progress
    ? recordedProgress(pending, observed.progress, mode)
    : {
        ...followFields(pending, mode),
        type: "followed",
        state: observed.delivered ? "delivery_found" : receipt ? "delivery_unsent" : "unknown",
        next: pending,
        ...(observed.delivered && { delivery: observed.delivered }),
        ...(receipt && { action_receipt: receipt }),
        ...(observed.cause && { cause: observed.cause }),
        ...(readError && { action_error: readError }),
      };
  const result = await finishClaim(runtime, pending, entry.id, fields);
  if (readError && result) throw new Error(`Follow-through read-back failed: ${readError}`);
  return { state: result ? fields.state : "inactive", entry: result?.id };
}
