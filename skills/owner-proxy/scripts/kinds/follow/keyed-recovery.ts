import { dispatchCreateKey } from "../../lib/commands.ts";
import { asObject } from "../../lib/json.ts";
import { claimHead, type FollowRuntime, type FollowSnapshot, finishClaim } from "./claims.ts";
import { dispatchNotificationText } from "./dispatch-delivery.ts";
import {
  confirmFollowComment,
  confirmFollowDelivery,
  deliveryAttemptRef,
} from "./dispatch-receipt.ts";
import { type ReadPath, scopeOf } from "./dispatch-source.ts";
import { recordedProgress } from "./follow-result.ts";
import { type FollowRecord, followFields } from "./records.ts";
import { followDeadline } from "./steps.ts";
import type { FollowActionReceipt, FollowDue, FollowInspection, FollowWrite } from "./types.ts";
import { followWriteFields, readFollowAttribution } from "./write-record.ts";

export function unknownFollowWrite({ key, item }: FollowWrite) {
  return {
    type: "unknown_write",
    key: `unknown_write:follow-through:${key}`,
    item,
    message: `The outcome of the Dispatch follow-through write for ${item} could not be verified.`,
  };
}

export function followWriters(records: readonly FollowRecord[], write: FollowWrite) {
  return records.flatMap((row) => {
    const writer =
      row.type === "follow_claim" &&
      row.state === "sending" &&
      row.action_key === write.key &&
      row.action_item === write.item &&
      row.action_operation === write.operation &&
      readFollowAttribution(row.action_writer);
    return writer ? [writer] : [];
  });
}

function readReceipt(
  read: ReadPath,
  records: readonly FollowRecord[],
  claim: FollowRecord,
  pending: FollowDue,
  mark: string,
  write: FollowWrite
) {
  const target = claim.action_target;
  const writers = followWriters(records, write);
  if (!writers.length || typeof target !== "string" || claim.mark !== mark) return;
  const scope = scopeOf(pending);
  const body = asObject(claim.action_body);
  if (write.operation === "follow_comment") {
    const path = `${scope.path}/comments`;
    if (
      write.item !== scope.item ||
      dispatchCreateKey("follow-through", mark, path, target, "initial") !== write.key
    )
      return;
    const text = body?.body ?? dispatchNotificationText(pending.step, scope.item, mark, target);
    if (typeof text !== "string") return;
    return confirmFollowComment(
      read,
      pending,
      { scope, since: pending.since, target, body: text },
      writers
    );
  }

  const ref = write.item;
  const id = ref.slice(ref.lastIndexOf("/") + 1);
  if (ref !== claim.action_comment || ref !== scope.commentRef(id)) return;
  const prior = claim.action_retry_of;
  if (typeof prior !== "string") return;
  const attempt = prior === ref ? 1 : Number(prior.slice(`${ref}#delivery-attempt-`.length));
  const path = `/api/v1/comments/${id}/deliveries`;
  if (
    !Number.isSafeInteger(attempt) ||
    attempt < 1 ||
    prior !== deliveryAttemptRef(ref, attempt) ||
    dispatchCreateKey("follow-through", mark, path, target, String(attempt)) !== write.key
  )
    return;
  const mode = body?.delivery;
  if (body && (body.target !== target || typeof mode !== "string")) return;
  return confirmFollowDelivery(
    read,
    { scope, id, ref, target, attempt, mode: typeof mode === "string" ? mode : undefined, mark },
    writers
  );
}

export async function recoverKeyedFollow(
  runtime: Pick<FollowRuntime, "read" | "append" | "readDispatch" | "reportUnknown">,
  snapshot: FollowSnapshot,
  claim: FollowRecord,
  pending: FollowDue,
  mark: string,
  write: FollowWrite,
  observed?: FollowInspection
) {
  if (!claimHead(snapshot.records, pending, claim.id)) return { state: "inactive" };
  const effective = snapshot.mode(pending.decision);
  const mode = effective === "off" ? (claim.mode === "decide" ? "decide" : "shadow") : effective;
  let receipt: FollowActionReceipt | undefined;
  let readError: string | undefined;
  if (effective !== "off" && runtime.readDispatch) {
    try {
      receipt = await readReceipt(
        runtime.readDispatch,
        snapshot.records,
        claim,
        pending,
        mark,
        write
      );
    } catch (error) {
      readError = error instanceof Error ? error.message : String(error);
    }
  }
  const state = receipt ? "stalled" : "unknown";
  const next = {
    ...pending,
    stalls: pending.stalls + 1,
    due: followDeadline(pending.step, snapshot.now.toISOString(), snapshot.due),
  };
  const settled = await finishClaim(runtime, pending, claim.id, {
    ...(observed?.progress
      ? recordedProgress(pending, observed.progress, mode)
      : {
          ...followFields(pending, mode),
          type: "followed",
          state,
          stalls: next.stalls,
          next,
          ...(observed?.delivered && { delivery: observed.delivered }),
          cause: observed?.cause ?? { reason: "unresolved", evidence: pending.decision.item },
        }),
    ...followWriteFields(write),
    ...(!receipt && { action_outcome: "unknown" }),
    ...(receipt && { action_receipt: receipt }),
    ...(readError && { action_error: readError }),
  });
  if (settled && !receipt) await runtime.reportUnknown?.(write);
  return {
    state: settled ? (observed?.progress ? "advanced" : state) : "inactive",
    entry: settled?.id,
  };
}
