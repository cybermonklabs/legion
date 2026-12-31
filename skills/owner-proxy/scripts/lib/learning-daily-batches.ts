import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import type { LearningDispatchCreate } from "./learning-dispatch-create.ts";

export interface Batch {
  write: LearningDispatchCreate;
  artifact: string;
  question: string;
  options: { label: string; description: string }[];
  edits: DailyEdit[];
}

export function dailyBatches(day: string, edits: DailyEdit[], owner: string): Batch[] {
  const groups: Batch[] = [];
  for (let offset = 0; offset < edits.length; ) {
    const { project, artifact } = edits[offset];
    const key = dispatchCreateKey("learning-daily-ask", owner, day, String(groups.length));
    const ref = `dispatch://${project}/artifact/${artifact}`;
    const question = `Which project spec edits do you approve for ${day}? Select every edit to apply.\n\nOwner proxy request key: ${key}`;
    const options: Batch["options"] = [];
    let units = question.length;
    const batch: DailyEdit[] = [];
    for (const edit of edits.slice(offset, offset + 8)) {
      const label = `Edit ${options.length + 1}`;
      const description = `Document ${edit.document} in ${edit.project}\n\nOld: ${edit.old ?? "(new paragraph at the end)"}\n\nNew: ${edit.text}\n\n[Owner's decision](${edit.source})`;
      if (units + label.length + description.length > 32000) {
        if (batch.length === 0)
          throw new Error(
            `A proposed edit of ${edit.document} exceeds the Dispatch ask wording limit`
          );
        break;
      }
      units += label.length + description.length;
      options.push({ label, description });
      batch.push(edit);
    }
    groups.push({
      write: { key, ref, operation: "learning_daily_ask" },
      artifact,
      question,
      options,
      edits: batch,
    });
    offset += batch.length;
  }
  return groups;
}

export function batchRows(records: readonly ProxyEntry[], batch: Batch) {
  return records.filter(
    (row) => row.type === "learning_batch" && row.batch_key === batch.write.key
  );
}

export function dailyEditKey(batchKey: string, index: number) {
  return dispatchCreateKey("learning-daily-edit", batchKey, String(index));
}
