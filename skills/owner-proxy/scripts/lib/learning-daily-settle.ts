import { asObject } from "./json.ts";
import { dailySelection } from "./learning-daily-answer.ts";
import { applyDailyEdit } from "./learning-daily-apply.ts";
import { ensureDailyAsk, type LearningJournal } from "./learning-daily-asks.ts";
import {
  type Batch,
  batchRows,
  type DailyPlan,
  dailyBatches,
  needsProposalDocument,
} from "./learning-daily-batches.ts";
import { settleDraftEdits, settleRacedDraft } from "./learning-daily-drafts.ts";
import {
  ensureFixedProposal,
  fixedProposalVersion,
  verifyFixedProposal,
} from "./learning-daily-proposals.ts";
import { unfinishedBatch } from "./learning-daily-schedule.ts";
import { LearningWriteRefused } from "./learning-dispatch-create.ts";

export async function settleLearningBatches(
  journal: LearningJournal,
  plans: DailyPlan[],
  issue: string,
  failed: (ref: string, error: unknown) => void
) {
  const { records, owner } = journal;
  let pending = 0;
  for (const plan of plans) {
    if (plan.issue !== issue) continue;
    pending += await settleDraftEdits(journal, plan, failed);
    let batches: Batch[] | undefined;
    try {
      for (const [index, edit] of plan.edits.entries()) {
        if (needsProposalDocument(plan.day, owner, edit))
          await ensureFixedProposal(journal, issue, plan.day, edit, index);
      }
      batches = dailyBatches(plan, owner, records);
    } catch (error) {
      failed(`dispatch://${issue}`, error);
    }
    if (!batches) {
      pending++;
      continue;
    }
    for (const batch of batches) {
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
            learning_issue: issue,
            state: "answer",
            answer: selected,
          });
        }
        let unsettled = false;
        for (const [index, edit] of batch.edits.entries()) {
          const option = batch.options[index].label;
          const ticked = selected.selected.includes(option);
          if ((!ticked && !edit.keep) || selected.answer_event_id === null) continue;
          try {
            const proposal = batch.proposals?.[index];
            if (proposal && !(await verifyFixedProposal(issue, proposal, edit)))
              throw new Error(
                `The fixed proposal document no longer proves ${proposal.proposal_slug}@v${fixedProposalVersion}`
              );
            if (typeof opened.ask_ref !== "string")
              throw new Error("The selected edit lacks its attributable answer");
            const selection = {
              ask: opened.ask_ref,
              option,
              answer_event_id: selected.answer_event_id,
            };
            const applied = edit.keep
              ? await settleRacedDraft(
                  journal,
                  write.key,
                  { ...edit, keep: edit.keep },
                  index,
                  ticked
                )
              : await applyDailyEdit(journal, write.key, edit, index, { selection });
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
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            learning_issue: issue,
            state: "closed",
          });
      } catch (error) {
        if (error instanceof LearningWriteRefused) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            learning_issue: issue,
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
