import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { projectSpec } from "./learning-daily-documents.ts";
import { getLearning } from "./learning-daily-events.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import { FollowupVersionChanged, type FollowupWrite } from "./learning-daily-followups-send.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

export function approvalFollowupKey({ artifact, version }: AppliedSpecEdit) {
  return dispatchCreateKey("learning-spec-approval", artifact, String(version));
}

export function specRef({ project, slug }: AppliedSpecEdit) {
  return `dispatch://${project}/artifact/${slug}`;
}

function approvalAsk(value: unknown, edit: AppliedSpecEdit, message: string) {
  const ask = asObject(value);
  const approval = asObject(ask?.approval);
  const documents = approval?.documents;
  if (
    ask?.kind !== "approval" ||
    ask.artifact_id !== edit.artifact ||
    ask.issue_key !== null ||
    typeof ask.id !== "string" ||
    !followupID.test(ask.id) ||
    typeof ask.question !== "string" ||
    !ask.question.endsWith(` ${message}`) ||
    !Array.isArray(documents)
  )
    return;
  const named = documents.map(asObject).filter((doc) => doc?.artifact_id === edit.artifact);
  if (
    named.length !== 1 ||
    named[0]?.version !== edit.version ||
    named[0].requested_version !== edit.version
  )
    return;
  return {
    id: ask.id,
    openedEvent: positiveFollowupNumber(ask.opened_event_id) ? ask.opened_event_id : undefined,
  };
}

export function specApproval(
  edit: AppliedSpecEdit,
  changes: readonly AppliedSpecEdit[]
): FollowupWrite {
  const ref = specRef(edit);
  const root = `/api/v1/artifacts/${edit.artifact}`;
  const key = approvalFollowupKey(edit);
  const marker = `Owner proxy request key: ${key}`;
  const seen = new Set<string>();
  const lines: string[] = [];
  for (const change of changes) {
    if (seen.has(change.block)) continue;
    seen.add(change.block);
    const line = change.text.trim();
    lines.push(/[.!?]$/.test(line) ? line : `${line}.`);
  }
  const details = lines.join("\n\n");
  const available = 760 - marker.length - 2;
  const summary =
    details.length <= available
      ? details
      : `${details
          .slice(0, available - 1)
          .replace(/[\uD800-\uDBFF]$/u, "")
          .trimEnd()}…`;
  return {
    write: { key, ref, operation: "learning_daily_approval" },
    root,
    route: `${root}/approval-requests`,
    message: `${summary}\n\n${marker}`,
    payload: (summary) => ({ summary }),
    async beforePost() {
      const metadata = asObject(await getLearning(root));
      const doc = projectSpec(metadata, edit.project);
      if (
        doc?.artifact !== edit.artifact ||
        doc.slug !== edit.slug ||
        !Array.isArray(metadata?.versions)
      )
        throw new Error(`Dispatch did not identify ${ref} and its versions`);
      const versions = metadata.versions.map((value) => asObject(value)?.number);
      if (!versions.length || !versions.every(positiveFollowupNumber))
        throw new Error(`Dispatch did not return settled versions for ${ref}`);
      const latest = versions.reduce((head, version) => Math.max(head, version), 0);
      if (latest !== edit.version)
        throw new FollowupVersionChanged(
          `${ref} is at version ${latest}. The verified edit wrote version ${edit.version}.`
        );
    },
    receipt(value, message) {
      const result = asObject(value);
      if (result?.artifact_id !== edit.artifact || result.version !== edit.version) return;
      const approval = asObject(result.approval);
      if (
        result.ask === null &&
        approval?.state === "approved" &&
        approval.latest_version === edit.version
      )
        return "already_approved";
      return approvalAsk(result.ask, edit, message);
    },
    event(event, message, session) {
      if (
        event.artifact_id !== edit.artifact ||
        event.issue_key !== null ||
        event.project !== edit.project ||
        (event.type !== "ask.opened" && event.type !== "ask.handed_back")
      )
        return;
      const payload = asObject(event.payload);
      if (
        payload?.restored === true ||
        (event.type === "ask.opened" && !learningWriter(payload?.author, session))
      )
        return;
      return approvalAsk(payload, edit, message)?.id;
    },
  };
}
