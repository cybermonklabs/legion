import type { ProxyConfig } from "../../lib/config.ts";
import { lifecycleState } from "../../lib/lifecycle-state.ts";
import {
  actionMayHaveLeft,
  currentRevisionEntry,
  type FollowRecord,
  followDue,
  followFields,
  followMarker,
  latestDecisionEntries,
  previousDelivery,
} from "./records.ts";
import { followDeadline, progressFields } from "./steps.ts";
import type { FollowDecision, FollowDue, FollowInspection, FollowWitness } from "./types.ts";

interface Snapshot {
  records: readonly FollowRecord[];
  due: ProxyConfig["due"];
  now: Date;
  mode(decision: FollowDecision): "off" | "shadow" | "decide";
}

export interface FollowRuntime {
  read(): Promise<Snapshot>;
  inspect(due: FollowDue, mark: string): Promise<FollowInspection>;
  append(
    fields: { kind: string; type: string; [key: string]: unknown },
    ifLatest?: string
  ): Promise<FollowRecord | undefined>;
}

function activeEntry(snapshot: Snapshot, id: string, pending: FollowDue) {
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

function claimHead(records: readonly FollowRecord[], pending: FollowDue, id: string) {
  const claim = records.findLast(
    (entry) => entry.follow && followDue(entry.follow).decision.receipt === pending.decision.receipt
  );
  if (claim?.id === id) return currentRevisionEntry(records, pending.decision)?.id;
}

async function finishClaim(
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

async function cancelSending(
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

async function recoverFollow(
  runtime: FollowRuntime,
  snapshot: Snapshot,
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
  const fields = observed.progress
    ? recordedProgress(pending, observed.progress, mode)
    : {
        ...followFields(pending, mode),
        type: "followed",
        state: observed.delivered ? "delivery_found" : "unknown",
        next: pending,
        ...(observed.delivered && { delivery: observed.delivered }),
        ...(readError && { action_error: readError }),
      };
  const result = await finishClaim(runtime, pending, entry.id, fields);
  if (readError && result) throw new Error(`Follow-through read-back failed: ${readError}`);
  return { state: result ? fields.state : "inactive", entry: result?.id };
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
  if (entry.type === "follow_claim") return recoverFollow(runtime, snapshot, entry, pending);
  const scope = activeEntry(snapshot, id, pending);
  if (!scope || Date.parse(pending.due) > snapshot.now.getTime()) return { state: "inactive" };
  const mark = followMarker(pending);
  const claim = await runtime.append(
    { ...followFields(pending, scope.mode), type: "follow_claim", state: "checking", mark },
    scope.latest
  );
  if (!claim) return { state: "inactive" };
  let current = await runtime.read();
  if (!activeEntry(current, claim.id, pending)) return { state: "inactive" };
  let observed = await runtime.inspect(pending, mark);
  if (observed.outOfScope) return { state: "inactive" };
  current = await runtime.read();
  let active = activeEntry(current, claim.id, pending);
  if (!active) return { state: "inactive" };
  let actionResult: string | undefined;
  let actionError: string | undefined;
  let closingClaim = claim.id;
  const proposed = observed.action;
  const recordedDelivery = previousDelivery(current.records, pending);
  if (
    !observed.progress &&
    !observed.delivered &&
    proposed &&
    (proposed.type !== "notify" || !recordedDelivery) &&
    !actionMayHaveLeft(current.records, pending, proposed.type, proposed.target)
  ) {
    observed = await runtime.inspect(pending, mark);
    if (observed.outOfScope) return { state: "inactive" };
    current = await runtime.read();
    active = activeEntry(current, claim.id, pending);
    if (!active) return { state: "inactive" };
    const action = observed.action;
    if (
      !observed.progress &&
      !observed.delivered &&
      action?.type === proposed.type &&
      action.target === proposed.target
    ) {
      const leaving = await runtime.append(
        {
          ...followFields(pending, active.mode),
          type: "follow_claim",
          state: "sending",
          mark,
          action_type: action.type,
          action_target: action.target,
        },
        active.latest
      );
      if (!leaving) return { state: "inactive" };
      closingClaim = leaving.id;
      const beforeWrite = async () => !!activeEntry(await runtime.read(), leaving.id, pending);
      if (!(await beforeWrite())) return cancelSending(runtime, pending, leaving.id, active.mode);
      try {
        actionResult = await action.send(mark, beforeWrite);
      } catch (error) {
        actionError = error instanceof Error ? error.message : String(error);
      }
      if (!actionError && actionResult === undefined)
        return cancelSending(runtime, pending, leaving.id, active.mode);
    }
  }
  if (observed.progress) {
    const progress = recordedProgress(pending, observed.progress, active.mode);
    const completed = await finishClaim(runtime, pending, closingClaim, progress);
    return { state: completed ? "advanced" : "inactive", entry: completed?.id };
  }

  const at = current.now.toISOString();
  const next = {
    ...pending,
    stalls: pending.stalls + 1,
    due: followDeadline(pending.step, at, current.due),
  };
  const delivery = observed.delivered ?? recordedDelivery;
  const followed = await finishClaim(runtime, pending, closingClaim, {
    ...followFields(pending, active.mode),
    type: "followed",
    state: "stalled",
    stalls: next.stalls,
    next,
    cause: observed.cause ?? { reason: "unresolved", evidence: pending.decision.item },
    ...(delivery && { delivery }),
    ...(actionResult && { action_receipt: actionResult }),
    ...(actionError && { action_error: actionError }),
  });
  if (followed) await runtime.append(dueFields(next, active.mode), followed.id);
  if (actionError)
    throw new Error(`Follow-through operation has no confirmed response: ${actionError}`);
  return { state: followed ? "stalled" : "inactive", entry: followed?.id };
}
