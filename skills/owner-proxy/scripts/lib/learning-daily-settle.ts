import { asObject } from "./json.ts";
import { dailySelection } from "./learning-daily-answer.ts";
import { applyDailyEdit } from "./learning-daily-apply.ts";
import { ensureDailyAsk, type LearningJournal } from "./learning-daily-asks.ts";
import { batchRows, dailyBatches } from "./learning-daily-batches.ts";
import { type dayPlans, unfinishedBatch } from "./learning-daily-schedule.ts";
import { LearningWriteRefused } from "./learning-dispatch-create.ts";

export async function settleLearningBatches(
  journal: LearningJournal,
  plans: ReturnType<typeof dayPlans>,
  failed: (ref: string, error: unknown) => void
) {
  const { records, owner } = journal;
  let pending = 0;
  for (const plan of plans) {
    for (const batch of dailyBatches(plan.day, plan.edits, owner)) {
      const { write } = batch;
      if (!unfinishedBatch(records, write.key)) continue;
      try {
        const rows = batchRows(records, batch);
        const opened =
          rows.findLast(({ state }) => state === "open") ?? (await ensureDailyAsk(journal, batch));
        if (!opened) {
          pending++;
          continue;
        }
        const selected = await dailySelection(journal, batch, opened);
        if (!selected) {
          pending++;
          continue;
        }
        const savedAnswer = asObject(rows.findLast(({ state }) => state === "answer")?.answer);
        if (!savedAnswer || savedAnswer.answer_event_id !== selected.answer_event_id) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            state: "answer",
            answer: selected,
          });
        }
        let unsettled = false;
        for (const [index, edit] of batch.edits.entries()) {
          if (!selected.selected.includes(batch.options[index].label)) continue;
          try {
            const applied = await applyDailyEdit(journal, write.key, edit, index);
            if (applied === undefined) unsettled = true;
            if (applied === false)
              failed(
                `dispatch://${edit.project}/artifact/${edit.artifact}`,
                "Dispatch could not apply the approved spec edit"
              );
          } catch (error) {
            unsettled = true;
            failed(`dispatch://${edit.project}/artifact/${edit.artifact}`, error);
          }
        }
        if (unsettled) pending++;
        else
          await journal.append({ type: "learning_batch", batch_key: write.key, state: "closed" });
      } catch (error) {
        if (error instanceof LearningWriteRefused) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            state: "refused",
            code: error.code,
          });
        } else pending++;
        failed(write.ref, error);
      }
    }
  }
  return pending;
}
