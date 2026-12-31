import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { PersistentJudgeReadFailure, UnreadableDispatchFact } from "./judge-read-failures.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import {
  approvalFollowupEvent,
  approvalFollowupKey,
  specRef,
} from "./learning-daily-followups-native.ts";
import { DailyReadFailure, dailyFactReader, dailyReadKey } from "./learning-daily-history-read.ts";
import { dailyWriteEvents } from "./learning-daily-write-recovery.ts";
import { reviewAskId } from "./learning-review-ref.ts";
import type { WakeState } from "./wake-state.ts";

export async function holdDailyApprovals(
  records: readonly ProxyEntry[],
  publications: () => readonly AppliedSpecEdit[],
  state: WakeState
) {
  const approvalScope = state.runtime.sources.find(({ kind }) => kind === "approvals");
  const config = state.runtime.config;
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
    const project = candidates.values().next().value;
    if (!ref || !project) continue;
    const item = ref;

    const root = `/api/v1/artifacts/${artifact}`;
    const owner = config?.owner.email.toLowerCase();
    const terminal = state.records.find(
      (row) =>
        owner &&
        row.type === "verdict" &&
        row.kind === "proxy" &&
        row.verdict === "cannot_judge" &&
        row.item === item &&
        row.revision === key &&
        typeof row.required_read === "string" &&
        row.required_read.startsWith(`${root}/events?`) &&
        row.failure_key === dailyReadKey(owner, item, key, row.required_read)
    );
    if (terminal) {
      for (const id of candidates.keys()) held.add(id);
      await state.report({
        type: "cannot_judge",
        kind: "approvals",
        key: String(terminal.failure_key),
        item,
        message: String(terminal.cannot_judge_reason),
      });
      continue;
    }

    const after = Math.min(...attempts.map((attempt) => attempt.after));
    const openedEvent = rows.findLast((row) => row.state === "receipt")?.opened_event_id;
    try {
      if (!config) throw new Error("The wake has no configuration for approval attribution");
      const read = dailyFactReader(config, {
        kind: "proxy",
        item,
        project,
        revision: key,
        arrived: null,
      });
      const events = dailyWriteEvents(root, after, read, (event) => {
        if (event.artifact_id !== artifact)
          throw new UnreadableDispatchFact(`Dispatch returned an approval event outside ${item}`);
        if (
          (event.type === "ask.opened" || event.type === "ask.handed_back") &&
          (typeof event.project !== "string" ||
            !asObject(event.payload) ||
            typeof asObject(event.actor)?.id !== "string")
        )
          throw new UnreadableDispatchFact(
            `Dispatch returned an incomplete approval event for ${item}`
          );
      });
      for await (const event of events) {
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
      if (owner && error instanceof DailyReadFailure && error.terminal) {
        const failureKey = dailyReadKey(owner, item, key, error.read);
        const { cause } = error;
        await state.append({
          type: "verdict",
          kind: "proxy",
          state: "verdict",
          mode: "shadow",
          item,
          project,
          revision: key,
          verdict: "cannot_judge",
          cannot_judge_reason: error.message,
          failure_key: failureKey,
          required_read: error.read,
          ...(cause instanceof PersistentJudgeReadFailure && {
            first_failure_at: cause.firstFailureAt,
            last_failure_at: cause.lastFailureAt,
          }),
        });
        await state.report({
          type: "cannot_judge",
          kind: "approvals",
          key: failureKey,
          item,
          message: error.message,
        });
        continue;
      }
      await state.report({
        type: "source_unreadable",
        kind: "approvals",
        key: `learning-approval:${key}`,
        item,
        message: `Could not verify the daily learning approval: ${String(error)}`,
      });
    }
  }
}
