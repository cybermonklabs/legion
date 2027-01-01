import { isDeepStrictEqual } from "node:util";
import { asObject } from "../../lib/json.ts";
import {
  activeEntry,
  cancelFollowClaim,
  FOLLOW_CLAIM_WINDOW_MS,
  type FollowRuntime,
  type FollowSnapshot,
  finishClaim,
  selectFollowAction,
} from "./claims.ts";
import { recordedProgress, recordFollowStall, recoverUnkeyedFollow } from "./follow-result.ts";
import { followWriters, recoverKeyedFollow } from "./keyed-recovery.ts";
import {
  type FollowRecord,
  followDue,
  followFields,
  followMarker,
  previousDelivery,
} from "./records.ts";
import { currentFollowDeadline } from "./steps.ts";
import type { FollowActionResult, FollowDue, FollowInspection, FollowWrite } from "./types.ts";
import { followWriteFields, readFollowWrite } from "./write-record.ts";

export type { FollowRuntime } from "./claims.ts";
export { dueFields, recordedProgress } from "./follow-result.ts";

async function actOnClaim(
  runtime: FollowRuntime,
  pending: FollowDue,
  claim: FollowRecord,
  mark: string,
  replay?: FollowWrite
) {
  const recover = async (entry: FollowRecord, observed?: FollowInspection) => {
    if (!replay) return { state: "inactive" };
    const result = await recoverKeyedFollow(
      runtime,
      await runtime.read(),
      entry,
      pending,
      mark,
      replay,
      observed
    );
    if (result.entry && observed?.readFailure)
      await runtime.reportReadFailure?.(pending, observed.readFailure.error);
    return result;
  };
  const release = (entry: FollowRecord, observed?: FollowInspection) =>
    replay ? recover(entry, observed) : cancelFollowClaim(runtime, pending, entry);
  const pause = (entry: FollowRecord) =>
    replay ? { state: "pending", entry: entry.id } : release(entry);
  const inspect = async (): Promise<FollowInspection> => {
    try {
      return await runtime.inspect(pending, mark);
    } catch (error) {
      return { readFailure: { error } };
    }
  };
  let current = await runtime.read();
  const initial = activeEntry(current, claim.id, pending);
  if (!initial) return release(claim);
  if (!initial.ready) return pause(claim);
  let observed = await inspect();
  if (observed.outOfScope) return recover(claim);
  if (observed.readFailure && !replay)
    await runtime.reportReadFailure?.(pending, observed.readFailure.error);
  current = await runtime.read();
  const active = activeEntry(current, claim.id, pending);
  if (!active) return release(claim, observed);
  if (!active.ready) return pause(claim);
  const recordedDelivery = previousDelivery(current.records, pending);
  const action = selectFollowAction(current.records, pending, observed, undefined, replay);
  const requestBody = replay ? (asObject(claim.action_body) ?? undefined) : undefined;
  if (
    replay &&
    (!action ||
      !requestBody ||
      !isDeepStrictEqual(requestBody, action.write?.body) ||
      observed.progress ||
      observed.readFailure ||
      observed.delivered ||
      recordedDelivery)
  )
    return recover(claim, observed);
  let closingClaim = claim.id;
  let receipt: FollowActionResult;
  let actionError: string | undefined;
  let committedWrite: FollowWrite | undefined;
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
        ...(write && {
          ...followWriteFields(write),
          action_writer: writer,
          action_body: requestBody ?? write.body,
        }),
      },
      active.latest
    );
    if (!leaving) return { state: "inactive" };
    closingClaim = leaving.id;
    let waitingForDeadline = false;
    const readyToSend = (latest: FollowSnapshot) => {
      const authority = activeEntry(latest, leaving.id, pending);
      waitingForDeadline = authority?.ready === false;
      return authority?.ready === true;
    };
    if (!readyToSend(await runtime.read()))
      return waitingForDeadline ? pause(leaving) : release(leaving);
    const beforeWrite = async () => {
      const latest = await runtime.read();
      if (!readyToSend(latest)) return false;
      observed = await inspect();
      if (observed.readFailure && !replay)
        await runtime.reportReadFailure?.(pending, observed.readFailure.error);
      if (observed.outOfScope || observed.progress || observed.delivered || observed.readFailure)
        return false;
      const eligible = selectFollowAction(latest.records, pending, observed, leaving.id, replay);
      return (
        eligible?.type === action.type &&
        eligible.target === action.target &&
        eligible.retryOf === action.retryOf &&
        eligible.write?.key === write?.key &&
        isDeepStrictEqual(eligible.write?.body, write?.body) &&
        readyToSend(await runtime.read())
      );
    };
    const writers = writer && write && [writer, ...followWriters(current.records, write)];
    try {
      receipt = await action.send(mark, beforeWrite, writers, requestBody);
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
    if (typeof receipt === "object" && receipt.state === "committed_unattributed")
      committedWrite = write;
    if (
      !actionError &&
      receipt === undefined &&
      (replay || (!observed.progress && !observed.delivered))
    )
      return waitingForDeadline ? pause(leaving) : release(leaving, observed);
  }
  if (observed.progress) {
    const progress = recordedProgress(pending, observed.progress, active.mode);
    const completed = await finishClaim(runtime, pending, closingClaim, progress);
    return { state: completed ? "advanced" : "inactive", entry: completed?.id };
  }

  const result = await recordFollowStall(runtime, pending, closingClaim, active.mode, {
    observed,
    delivery: observed.delivered ?? recordedDelivery,
    receipt,
    actionError,
    committedWrite,
  });
  if (actionError)
    throw new Error(`Follow-through operation has no confirmed response: ${actionError}`);
  return result;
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
  if (!scope?.ready) return { state: "inactive" };
  const scheduled = { ...pending, due: currentFollowDeadline(pending, snapshot.due) };
  const claim = await runtime.append(
    { ...followFields(scheduled, scope.mode), type: "follow_claim", state: "checking", mark },
    scope.latest
  );
  return claim ? actOnClaim(runtime, scheduled, claim, mark) : { state: "inactive" };
}
