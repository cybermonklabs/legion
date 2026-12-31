import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import {
  approvalFollowupEvent,
  approvalFollowupKey,
  specRef,
} from "./learning-daily-followups-native.ts";
import { dailyWriteEvents } from "./learning-daily-write-recovery.ts";
import { reviewAskId } from "./learning-review-ref.ts";
import type { WakeState } from "./wake-state.ts";

export async function holdDailyApprovals(
  records: readonly ProxyEntry[],
  publications: () => readonly AppliedSpecEdit[],
  state: WakeState
) {
  const approvalScope = state.runtime.sources.find(({ kind }) => kind === "approvals");
  if (!approvalScope) return;
  const followups = records.filter((row) => row.type === "learning_spec_followup");
  if (!followups.length) return;

  const edits = new Map(publications().map((edit) => [approvalFollowupKey(edit), edit]));
  const held = new Set<string>();
  const pending = new Map<string, ProxyEntry[]>();
  for (const row of followups) {
    if (typeof row.followup_key !== "string") continue;
    const key = row.followup_key;
    const edit = edits.get(key);
    if (row.write_operation === "learning_daily_approval") {
      if (
        typeof row.artifact_id !== "string" ||
        !followupID.test(row.artifact_id) ||
        (edit && row.artifact_id !== edit.artifact) ||
        (row.approval_version !== undefined &&
          (!positiveFollowupNumber(row.approval_version) ||
            approvalFollowupKey({ artifact: row.artifact_id, version: row.approval_version }) !==
              key))
      )
        continue;
    } else if (row.write_operation !== undefined || !edit) {
      continue;
    }
    const group = pending.get(key) ?? [];
    group.push(row);
    pending.set(key, group);
    if (
      (row.state === "receipt" || row.state === "delivered") &&
      typeof row.receipt_id === "string" &&
      followupID.test(row.receipt_id)
    )
      held.add(row.receipt_id.toLowerCase());
  }
  state.ownerHolds.push((kind, ref) => kind === "approvals" && held.has(reviewAskId(ref) ?? ""));

  for (const [key, rows] of pending) {
    if (
      rows.some(
        (row) =>
          row.state === "already_approved" ||
          row.state === "refused" ||
          ((row.state === "receipt" || row.state === "delivered") &&
            typeof row.receipt_id === "string" &&
            held.has(row.receipt_id.toLowerCase()))
      )
    )
      continue;
    const edit = edits.get(key);
    const stamped = rows.findLast((row) => positiveFollowupNumber(row.approval_version));
    const artifact = edit?.artifact ?? stamped?.artifact_id;
    const version = edit?.version ?? stamped?.approval_version;
    if (typeof artifact !== "string" || !positiveFollowupNumber(version)) continue;
    const attempts = rows.flatMap((row) =>
      row.state === "sending" && (row.after_seq === 0 || positiveFollowupNumber(row.after_seq))
        ? [{ after: row.after_seq, session: row.session }]
        : []
    );
    if (!attempts.length) continue;

    const candidates = new Map<string, string>();
    let ref = edit && specRef(edit);
    for (const entry of state.latest.values()) {
      if (
        entry.kind !== "approvals" ||
        typeof entry.project !== "string" ||
        (edit && entry.project !== edit.project) ||
        approvalScope.mode(entry.project) === "off" ||
        entry.type === "handled" ||
        entry.type === "owner_answer"
      )
        continue;
      const id = reviewAskId(entry.item);
      const root = `dispatch://${entry.project}/artifact/${artifact}`;
      if (!id || held.has(id) || entry.item !== `${root}/ask/${id}`) continue;
      const documents = asObject(entry.revision)?.documents;
      if (!Array.isArray(documents) || documents.length !== 1) continue;
      const document = asObject(documents[0]);
      if (
        document?.artifact_id === artifact &&
        positiveFollowupNumber(document.version) &&
        document.version >= version
      ) {
        candidates.set(id, entry.project);
        ref ??= root;
      }
    }
    if (!candidates.size) continue;

    const after = Math.min(...attempts.map((attempt) => attempt.after));
    const openedEvent = rows.findLast((row) => row.state === "receipt")?.opened_event_id;
    try {
      for await (const event of dailyWriteEvents(`/api/v1/artifacts/${artifact}`, after)) {
        if (
          typeof event.project !== "string" ||
          (event.type === "ask.opened" &&
            positiveFollowupNumber(openedEvent) &&
            event.id !== openedEvent)
        )
          continue;
        for (const attempt of attempts) {
          if (event.seq <= attempt.after) continue;
          const id = approvalFollowupEvent(
            event,
            { artifact, project: event.project, version },
            attempt.session
          )?.toLowerCase();
          if (id && candidates.get(id) === event.project) {
            held.add(id);
            candidates.delete(id);
          }
        }
        if (!candidates.size) break;
      }
    } catch (error) {
      for (const id of candidates.keys()) held.add(id);
      await state.report({
        type: "source_unreadable",
        kind: "approvals",
        key: `learning-approval:${key}`,
        item: ref,
        message: `Could not verify the daily learning approval: ${String(error)}`,
      });
    }
  }
}
