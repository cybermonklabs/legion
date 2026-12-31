import {
  activeEntry,
  cancelSending,
  FOLLOW_CLAIM_WINDOW_MS,
  type FollowRuntime,
  type FollowSnapshot,
  finishClaim,
  selectFollowAction,
} from "./claims.ts";
import { dueFields, recordedProgress, recoverUnkeyedFollow } from "./follow-result.ts";
import {
  type FollowRecord,
  followDue,
  followFields,
  followMarker,
  previousDelivery,
} from "./records.ts";
import { followDeadline } from "./steps.ts";
import type { FollowActionResult, FollowDue, FollowWrite } from "./types.ts";
import { followWriteFields, readFollowAttribution, readFollowWrite } from "./write-record.ts";

export type { FollowRuntime } from "./claims.ts";
export { dueFields, recordedProgress } from "./follow-result.ts";

async function actOnClaim(
  runtime: FollowRuntime,
  pending: FollowDue,
  claim: FollowRecord,
  mark: string,
  replay?: FollowWrite
) {
  let current = await runtime.read();
  if (!activeEntry(current, claim.id, pending)) return { state: "inactive" };
  let observed = await runtime.inspect(pending, mark);
  if (observed.outOfScope) return { state: "inactive" };
  if (observed.readFailure) await runtime.reportReadFailure?.(pending, observed.readFailure.error);
  current = await runtime.read();
  const active = activeEntry(current, claim.id, pending);
  if (!active) return { state: "inactive" };
  const recordedDelivery = previousDelivery(current.records, pending);
  const action = selectFollowAction(current.records, pending, observed, undefined, replay);
  let closingClaim = claim.id;
  let receipt: FollowActionResult;
  let actionError: string | undefined;
  if (
    !observed.progress &&
    !observed.readFailure &&
    !observed.delivered &&
    action &&
    (action.type !== "notify" || !recordedDelivery)
  ) {
    const write = action.write;
    const writer = await write?.identify();
    const leaving = await runtime.append(
      {
        ...followFields(pending, active.mode),
        type: "follow_claim",
        state: "sending",
        mark,
        action_type: action.type,
        action_target: action.target,
        ...(action.retrySource && { action_comment: action.retrySource.comment }),
        ...(action.retryOf && { action_retry_of: action.retryOf }),
        ...(write && { ...followWriteFields(write), action_writer: writer }),
      },
      active.latest
    );
    if (!leaving) return { state: "inactive" };
    closingClaim = leaving.id;
    if (!activeEntry(await runtime.read(), leaving.id, pending)) {
      return replay
        ? { state: "pending", entry: leaving.id }
        : cancelSending(runtime, pending, leaving.id, active.mode);
    }
    const beforeWrite = async () => {
      const latest = await runtime.read();
      if (!activeEntry(latest, leaving.id, pending)) return false;
      observed = await runtime.inspect(pending, mark);
      if (observed.readFailure)
        await runtime.reportReadFailure?.(pending, observed.readFailure.error);
      if (observed.outOfScope || observed.progress || observed.delivered || observed.readFailure)
        return false;
      const eligible = selectFollowAction(latest.records, pending, observed, leaving.id, replay);
      return (
        eligible?.type === action.type &&
        eligible.target === action.target &&
        eligible.retryOf === action.retryOf &&
        eligible.write?.key === write?.key &&
        !!activeEntry(await runtime.read(), leaving.id, pending)
      );
    };
    const writers = writer && [
      writer,
      ...current.records.flatMap((row) => {
        const prior = row.action_key === write?.key && readFollowAttribution(row.action_writer);
        return prior ? [prior] : [];
      }),
    ];
    try {
      receipt = await action.send(mark, beforeWrite, writers);
    } catch (error) {
      actionError = error instanceof Error ? error.message : String(error);
    }
    if (
      typeof receipt === "object" &&
      (receipt.state === "pending" || receipt.state === "unknown")
    ) {
      if (receipt.state === "unknown" && write) {
        const { key, item, operation } = write;
        await runtime.reportUnknown?.({ key, item, operation });
      }
      return { state: "pending", entry: leaving.id };
    }
    if (typeof receipt === "object" && receipt.state === "committed_unattributed" && write) {
      const settled = await finishClaim(runtime, pending, leaving.id, {
        ...followFields(pending, active.mode),
        ...followWriteFields(write),
        type: "followed",
        state: "committed_unattributed",
      });
      if (settled)
        await runtime.reportCommitted?.({ ...write, key: `follow-through:${write.key}` });
      return { state: settled ? "committed_unattributed" : "inactive", entry: settled?.id };
    }
    if (!actionError && receipt === undefined && !observed.progress && !observed.delivered) {
      return replay
        ? { state: "pending", entry: leaving.id }
        : cancelSending(runtime, pending, leaving.id, active.mode);
    }
  } else if (replay && !observed.progress && !observed.delivered && !recordedDelivery) {
    return { state: "pending", entry: claim.id };
  }
  if (observed.progress) {
    const progress = recordedProgress(pending, observed.progress, active.mode);
    const completed = await finishClaim(runtime, pending, closingClaim, progress);
    return { state: completed ? "advanced" : "inactive", entry: completed?.id };
  }

  const next = {
    ...pending,
    stalls: pending.stalls + 1,
    due: followDeadline(pending.step, current.now.toISOString(), current.due),
  };
  const delivery = observed.delivered ?? recordedDelivery;
  const actionReceipt =
    typeof receipt === "object" && receipt.state === "confirmed"
      ? receipt.receipt
      : typeof receipt === "string"
        ? receipt
        : undefined;
  const followed = await finishClaim(runtime, pending, closingClaim, {
    ...followFields(pending, active.mode),
    type: "followed",
    state: "stalled",
    stalls: next.stalls,
    next,
    cause: observed.cause ?? { reason: "unresolved", evidence: pending.decision.item },
    ...(delivery && { delivery }),
    ...(actionReceipt && { action_receipt: actionReceipt }),
    ...(actionError && { action_error: actionError }),
  });
  if (followed) await runtime.append(dueFields(next, active.mode), followed.id);
  if (actionError)
    throw new Error(`Follow-through operation has no confirmed response: ${actionError}`);
  return { state: followed ? "stalled" : "inactive", entry: followed?.id };
}

async function resumeFollow(
  runtime: FollowRuntime,
  snapshot: FollowSnapshot,
  entry: FollowRecord,
  pending: FollowDue,
  mark: string
) {
  const replay = readFollowWrite(entry);
  if (!replay) return recoverUnkeyedFollow(runtime, snapshot, entry, pending);
  if (snapshot.now.getTime() - Date.parse(entry.at) < FOLLOW_CLAIM_WINDOW_MS)
    return { state: "pending", entry: entry.id };
  return actOnClaim(runtime, pending, entry, mark, replay);
}

export async function followWorker(runtime: FollowRuntime, id: string) {
  const snapshot = await runtime.read();
  const entry = snapshot.records.find(
    (record) =>
      record.id === id &&
      (record.type === "next_due" || (record.type === "follow_claim" && record.state === "sending"))
  );
  if (!entry) throw new Error(`No follow-through due entry or sending claim ${id}`);
  const pending = followDue(entry.follow);
  if (pending.step === "merge") return { state: "inactive" };
  const mark = followMarker(pending);
  if (entry.type === "follow_claim") return resumeFollow(runtime, snapshot, entry, pending, mark);
  const scope = activeEntry(snapshot, id, pending);
  if (!scope || Date.parse(pending.due) > snapshot.now.getTime()) return { state: "inactive" };
  const claim = await runtime.append(
    { ...followFields(pending, scope.mode), type: "follow_claim", state: "checking", mark },
    scope.latest
  );
  return claim ? actOnClaim(runtime, pending, claim, mark) : { state: "inactive" };
}
