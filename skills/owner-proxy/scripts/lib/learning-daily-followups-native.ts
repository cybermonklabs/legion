import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import { projectSpec } from "./learning-daily-documents.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { followupID, positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import {
  type FollowupEvent,
  FollowupVersionChanged,
  type FollowupWrite,
} from "./learning-daily-followups-send.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

type ApprovalTarget = Pick<AppliedSpecEdit, "artifact" | "project" | "version">;

export function approvalFollowupKey({
  artifact,
  version,
}: Pick<AppliedSpecEdit, "artifact" | "version">) {
  return dispatchCreateKey("learning-spec-approval", artifact, String(version));
}

export function specRef({ project, slug }: Pick<AppliedSpecEdit, "project" | "slug">) {
  return `dispatch://${project}/artifact/${slug}`;
}

function approvalAsk(value: unknown, edit: ApprovalTarget) {
  const ask = asObject(value);
  const approval = asObject(ask?.approval);
  const documents = approval?.documents;
  if (
    ask?.kind !== "approval" ||
    ask.artifact_id !== edit.artifact ||
    ask.issue_key !== null ||
    typeof ask.id !== "string" ||
    !followupID.test(ask.id) ||
    !Array.isArray(documents) ||
    documents.length !== 1
  )
    return;
  const document = asObject(documents[0]);
  if (
    document?.artifact_id !== edit.artifact ||
    document.version !== edit.version ||
    document.requested_version !== edit.version
  )
    return;
  return {
    id: ask.id,
    openedEvent: positiveFollowupNumber(ask.opened_event_id) ? ask.opened_event_id : undefined,
  };
}

export function approvalFollowupEvent(event: FollowupEvent, edit: ApprovalTarget, session: string) {
  if (
    event.artifact_id !== edit.artifact ||
    event.issue_key !== null ||
    event.project !== edit.project ||
    (event.type !== "ask.opened" && event.type !== "ask.handed_back") ||
    !learningWriter(event.actor, session)
  )
    return;
  const payload = asObject(event.payload);
  if (
    payload?.restored === true ||
    (event.type === "ask.opened" && !learningWriter(payload?.author, session))
  )
    return;
  return approvalAsk(payload, edit)?.id;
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
    const line =
      change.text === "" && change.old !== null
        ? `Removed paragraph: ${change.old.trim()}`
        : change.text.trim();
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
    project: edit.project,
    approvalVersion: edit.version,
    root,
    route: `${root}/approval-requests`,
    message: `${summary}\n\n${marker}`,
    payload: (summary) => ({ summary }),
    async beforePost(read) {
      const latest = await read(root, (value) => {
        const metadata = asObject(value);
        const doc = projectSpec(metadata, edit.project);
        if (
          doc?.artifact !== edit.artifact ||
          doc.slug !== edit.slug ||
          !Array.isArray(metadata?.versions)
        )
          throw new UnreadableDispatchFact(`Dispatch did not identify ${ref} and its versions`);
        const versions = metadata.versions.map((version) => asObject(version)?.number);
        if (!versions.length || !versions.every(positiveFollowupNumber))
          throw new UnreadableDispatchFact(`Dispatch did not return settled versions for ${ref}`);
        return versions.reduce((head, version) => Math.max(head, version), 0);
      });
      if (latest !== edit.version)
        throw new FollowupVersionChanged(
          `${ref} is at version ${latest}. The verified edit wrote version ${edit.version}.`
        );
    },
    receipt(value) {
      const result = asObject(value);
      if (result?.artifact_id !== edit.artifact || result.version !== edit.version) return;
      const approval = asObject(result.approval);
      if (
        result.ask === null &&
        approval?.state === "approved" &&
        approval.latest_version === edit.version
      )
        return "already_approved";
      return approvalAsk(result.ask, edit);
    },
    event: (event, _message, session) => approvalFollowupEvent(event, edit, session),
  };
}
