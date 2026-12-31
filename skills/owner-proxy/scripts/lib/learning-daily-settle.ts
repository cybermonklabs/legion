import { asObject } from "./json.ts";
import { dailySelection } from "./learning-daily-answer.ts";
import { applyDailyEdit } from "./learning-daily-apply.ts";
import { ensureDailyAsk, type LearningJournal } from "./learning-daily-asks.ts";
import {
  type Batch,
  batchRows,
  type DailyPlan,
  dailyBatches,
  dailyEditKey,
  needsProposalDocument,
} from "./learning-daily-batches.ts";
import { editResult, settleDraftEdits, settleRacedDraft } from "./learning-daily-drafts.ts";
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
  failed: (ref: string, error: unknown) => void,
  blocked: ReadonlySet<string>
) {
  const { records, owner } = journal;
  let pending = 0;
  for (const plan of plans) {
    if (plan.issue !== issue) continue;
    pending += await settleDraftEdits(journal, plan, failed, blocked);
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
    if (batches.every((batch) => batchRows(records, batch).length === 0)) {
      batches.sort((left, right) => right.options.length - left.options.length);
    }
    for (const batch of batches) {
      const { write } = batch;
      const rows = batchRows(records, batch);
      if (rows.some(({ state }) => state === "refused")) continue;
      const closed = !unfinishedBatch(records, write.key);
      try {
        const opened =
          rows.findLast(({ state }) => state === "open") ??
          (closed ? undefined : await ensureDailyAsk(journal, batch));
        if (!opened) {
          if (!closed) pending++;
          continue;
        }
        const selected = await dailySelection(journal, batch, opened);
        if (!selected) {
          if (!closed) pending++;
          continue;
        }
        const savedAnswer = asObject(rows.findLast(({ state }) => state === "answer")?.answer);
        const changed = !savedAnswer || savedAnswer.answer_event_id !== selected.answer_event_id;
        if (changed) {
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            learning_issue: issue,
            state: "answer",
            answer: { selected: selected.selected, answer_event_id: selected.answer_event_id },
          });
        }
        let unsettled = false;
        for (const [index, edit] of batch.edits.entries()) {
          const option = batch.options[index].label;
          const ticked = selected.selected.includes(option);
          if (selected.answer_event_id === null) continue;
          const key = dailyEditKey(write.key, index);
          const state = editResult(records, key)?.state;
          const recover = !ticked && !edit.keep && (state === "sending" || state === "receipt");
          if (!ticked && !edit.keep && !recover) continue;
          if (state === "applied" || (closed && !changed && !recover)) continue;
          if (blocked.has(edit.artifact)) {
            unsettled = true;
            continue;
          }
          try {
            if (recover) {
              await applyDailyEdit(journal, write.key, edit, index, { recoveryOnly: true });
              continue;
            }
            const proposal = batch.proposals?.[index];
            if (proposal && !(await verifyFixedProposal(issue, proposal, edit)))
              throw new Error(
                `The fixed proposal document no longer proves ${
                  proposal.proposal_ref ?? `${proposal.proposal_slug}@v${fixedProposalVersion}`
                }`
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
                  ticked,
                  selected.stillCurrent
                )
              : await applyDailyEdit(journal, write.key, edit, index, {
                  selection,
                  stillCurrent: selected.stillCurrent,
                });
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
        else if (!closed || changed)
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
