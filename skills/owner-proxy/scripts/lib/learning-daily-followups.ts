import type { ProxyEntry } from "./entry.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { readNoticePlan } from "./learning-daily-followups-entries.ts";
import { approvalFollowupKey, specApproval, specRef } from "./learning-daily-followups-native.ts";
import {
  noticeFollowupKey,
  specNotice,
  specNoticeTargets,
} from "./learning-daily-followups-notices.ts";
import { deliverSpecFollowup, followupSettled } from "./learning-daily-followups-send.ts";

export interface AppliedSpecEdit {
  artifact: string;
  project: string;
  document: string;
  slug: string;
  version: number;
  block: string;
  old: string | null;
  text: string;
  source: string;
  editKey: string;
}

function editsByDocument(edits: readonly AppliedSpecEdit[]) {
  const documents = new Map<string, AppliedSpecEdit[]>();
  for (const edit of edits) {
    const changes = documents.get(edit.artifact) ?? [];
    changes.push(edit);
    documents.set(edit.artifact, changes);
  }
  for (const changes of documents.values())
    changes.sort((left, right) => right.version - left.version);
  return documents.values();
}

function savedPlan(records: readonly ProxyEntry[], edit: AppliedSpecEdit) {
  const row = records.findLast(
    (row) => row.type === "learning_spec_notice_plan" && row.edit_key === edit.editKey
  );
  return row && readNoticePlan(row);
}

function pendingCount(records: readonly ProxyEntry[], edits: readonly AppliedSpecEdit[]) {
  let pending = 0;
  for (const [latest] of editsByDocument(edits)) {
    if (latest && !followupSettled(records, approvalFollowupKey(latest))) pending++;
  }
  const existing = new Map(
    edits.filter(({ old }) => old !== null).map((edit) => [edit.editKey, edit])
  );
  for (const edit of existing.values()) {
    const plan = savedPlan(records, edit);
    if (!plan?.complete) pending++;
    for (const target of plan?.targets ?? []) {
      if (!followupSettled(records, noticeFollowupKey(edit, target))) pending++;
    }
  }
  return pending;
}

export function pendingDailySpecFollowups(
  records: readonly ProxyEntry[],
  edits: readonly AppliedSpecEdit[]
) {
  return pendingCount(records, edits) > 0;
}

export async function followUpDailySpecEdits(
  journal: LearningJournal,
  edits: readonly AppliedSpecEdit[],
  failed: (ref: string, error: unknown) => void
): Promise<number> {
  const { records, append, beforeWrite } = journal;
  for (const changes of editsByDocument(edits)) {
    const latest = changes[0];
    if (!latest || followupSettled(records, approvalFollowupKey(latest))) continue;
    const previous = changes.find((edit) => followupSettled(records, approvalFollowupKey(edit)));
    const newChanges = previous
      ? changes.filter(({ version }) => version > previous.version)
      : changes;
    try {
      await deliverSpecFollowup(journal, specApproval(latest, newChanges));
    } catch (error) {
      failed(specRef(latest), error);
    }
  }

  for (const edit of edits) {
    if (edit.old === null) continue;
    let plan = savedPlan(records, edit);
    if (!plan?.complete) {
      try {
        const resolved = await specNoticeTargets(edit, plan?.targets ?? [], failed);
        if (!plan || resolved.complete || plan.targets.length !== resolved.targets.length) {
          await beforeWrite();
          await append({ type: "learning_spec_notice_plan", edit_key: edit.editKey, ...resolved });
          plan = resolved;
        }
      } catch (error) {
        failed(specRef(edit), error);
      }
    }
    for (const target of plan?.targets ?? []) {
      try {
        await deliverSpecFollowup(journal, specNotice(edit, target));
      } catch (error) {
        failed(`dispatch://${target.issue}`, error);
      }
    }
  }
  return pendingCount(records, edits);
}
