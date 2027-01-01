import type { ProxyEntry } from "./entry.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { savedSpecNoticePlan } from "./learning-daily-followups-entries.ts";
import { approvalFollowupKey, specApproval, specRef } from "./learning-daily-followups-native.ts";
import {
  noticeFollowupKey,
  noticeIndexUnavailable,
  specNotice,
  specNoticeTargets,
} from "./learning-daily-followups-notices.ts";
import {
  deliverSpecFollowup,
  followupComplete,
  followupSettled,
} from "./learning-daily-followups-send.ts";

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

function pendingCount(records: readonly ProxyEntry[], edits: readonly AppliedSpecEdit[]) {
  let pending = 0;
  for (const [latest] of editsByDocument(edits)) {
    if (latest && !followupComplete(records, approvalFollowupKey(latest))) pending++;
  }
  const existing = new Map(
    edits.filter(({ old }) => old !== null).map((edit) => [edit.editKey, edit])
  );
  for (const edit of existing.values()) {
    const plan = savedSpecNoticePlan(records, edit.editKey);
    if (!plan?.complete && !noticeIndexUnavailable(records, edit)) pending++;
    for (const target of plan?.targets ?? []) {
      if (!followupComplete(records, noticeFollowupKey(edit, target))) pending++;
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
  const reportFailure = journal.failed ?? failed;
  for (const changes of editsByDocument(edits)) {
    const latest = changes[0];
    if (!latest || followupComplete(records, approvalFollowupKey(latest))) continue;
    const previous = changes.find((edit) => followupSettled(records, approvalFollowupKey(edit)));
    const newChanges = previous
      ? changes.filter(({ version }) => version > previous.version)
      : changes;
    try {
      await deliverSpecFollowup(journal, specApproval(latest, newChanges));
    } catch (error) {
      await reportFailure(specRef(latest), error);
    }
  }

  for (const edit of edits) {
    if (edit.old === null) continue;
    let plan = savedSpecNoticePlan(records, edit.editKey);
    if (!plan?.complete && !noticeIndexUnavailable(records, edit)) {
      try {
        const resolved = await specNoticeTargets(edit, {
          known: plan?.targets,
          failed: reportFailure,
          records,
          ...(edit.text === ""
            ? { pinned: { config: journal.readConfig, version: edit.version - 1 } }
            : { current: { config: journal.readConfig, version: edit.version } }),
        });
        if (!plan || resolved.complete || plan.targets.length !== resolved.targets.length) {
          await beforeWrite();
          await append({ type: "learning_spec_notice_plan", edit_key: edit.editKey, ...resolved });
          plan = resolved;
        }
      } catch (error) {
        await reportFailure(specRef(edit), error);
      }
    }
    for (const target of plan?.targets ?? []) {
      try {
        await deliverSpecFollowup(journal, specNotice(edit, target));
      } catch (error) {
        await reportFailure(`dispatch://${target.issue}`, error);
      }
    }
  }
  return pendingCount(records, edits);
}
