import {
  claimHead,
  type FollowRuntime,
  type FollowSnapshot,
  finishClaim,
  provenUnsentReceipt,
} from "./claims.ts";
import { type FollowRecord, followFields, followMarker } from "./records.ts";
import { progressFields } from "./steps.ts";
import type { FollowDue, FollowInspection, FollowWitness } from "./types.ts";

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
