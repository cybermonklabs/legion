import type { ProxyEntry } from "./entry.ts";
import {
  type DailyPlan,
  dailyBatches,
  dailyDraftBatchKey,
  dailyEditKey,
} from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { editResult } from "./learning-daily-drafts.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";

export function dailyPublications(
  records: readonly ProxyEntry[],
  owner: string,
  plans: DailyPlan[]
) {
  const publications: AppliedSpecEdit[] = [];
  function include(edit: DailyEdit, key: string, row: ProxyEntry | undefined) {
    if (typeof row?.version === "number" && typeof row.block === "string") {
      publications.push({ ...edit, version: row.version, block: row.block, editKey: key });
    }
  }
  for (const plan of plans) {
    if (!plan.issue) continue;
    for (const [index, edit] of plan.drafts.entries()) {
      const key = dailyEditKey(dailyDraftBatchKey(owner, plan.day), index);
      const row = editResult(records, key);
      if (row?.state === "applied") include(edit, key, row);
    }
    for (const batch of dailyBatches(plan, owner, records) ?? []) {
      for (const [index, edit] of batch.edits.entries()) {
        const key = dailyEditKey(batch.write.key, index);
        const row = editResult(records, key);
        if (!edit.keep) {
          if (row?.state === "applied") include(edit, key, row);
          continue;
        }
        const raceKey = edit.keep.key;
        const decision = records.findLast(
          (entry) =>
            entry.type === "learning_draft_decision" &&
            entry.edit_key === raceKey &&
            entry.decision_key === key
        );
        if (decision?.state === "kept") include(edit, key, editResult(records, raceKey));
        if (decision?.state === "reverted" && row?.state === "applied")
          include({ ...edit, old: edit.text, text: edit.old ?? "" }, key, row);
      }
    }
  }
  return publications;
}
