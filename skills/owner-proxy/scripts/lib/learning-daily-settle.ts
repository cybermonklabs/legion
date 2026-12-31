import { asObject } from "./json.ts";
import { dailySelection } from "./learning-daily-answer.ts";
import {
  applyDailyEdit,
  stopDailyEditOnReadFailure,
  terminalDailyEditRead,
} from "./learning-daily-apply.ts";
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
import { DailyReadFailure, dailyFactReader } from "./learning-daily-history-read.ts";
import {
  ensureFixedProposal,
  fixedProposalVersion,
  proposalKey,
  verifyFixedProposal,
} from "./learning-daily-proposals.ts";
import { unfinishedBatch } from "./learning-daily-schedule.ts";
import { LearningWriteRefused } from "./learning-dispatch-create.ts";

export async function settleLearningBatches(
  journal: LearningJournal,
  plans: DailyPlan[],
  issue: string,
  failed: (ref: string, error: unknown) => void,
  blocked: ReadonlySet<string>,
  askReadFailures: ReadonlyMap<string, DailyReadFailure> = new Map()
) {
  const { records, owner } = journal;
  let pending = 0;
  for (const plan of plans) {
    if (plan.issue !== issue) continue;
    pending += await settleDraftEdits(journal, plan, failed, blocked);
    for (const [index, edit] of plan.edits.entries()) {
      if (!needsProposalDocument(plan.day, owner, edit)) continue;
      const key = proposalKey(owner, plan.day, issue, index);
      const proposal = records.findLast(
        (row) => row.type === "learning_proposal" && row.proposal_key === key
      );
      if (
        proposal?.state === "refused" ||
        records.some(
          (row) => row.type === "verdict" && row.verdict === "cannot_judge" && row.revision === key
        )
      )
        continue;
      try {
        if (!(await ensureFixedProposal(journal, issue, plan.day, edit, index))) pending++;
      } catch (error) {
        if (error instanceof DailyReadFailure && error.terminal) {
          await (journal.failed ?? failed)(error.item, error);
          await journal.append({
            type: "learning_proposal",
            proposal_key: key,
            state: "refused",
            required_read_failed: true,
            write_unconfirmed: records.some(
              (row) =>
                row.type === "learning_proposal" &&
                row.proposal_key === key &&
                row.state === "sending"
            ),
          });
        } else {
          if (!(error instanceof LearningWriteRefused)) pending++;
          failed(`dispatch://${issue}`, error);
        }
      }
    }
    let batches: Batch[] | undefined;
    try {
      batches = dailyBatches(plan, owner, records);
    } catch (error) {
      failed(`dispatch://${issue}`, error);
    }
    if (!batches) continue;
    if (batches.every((batch) => batchRows(records, batch).length === 0)) {
      batches.sort((left, right) => right.options.length - left.options.length);
    }
    for (const batch of batches) {
      const { write } = batch;
      const rows = batchRows(records, batch);
      if (rows.some(({ state }) => state === "refused")) continue;
      const closed = !unfinishedBatch(records, write.key);
      try {
        const priorRead = askReadFailures.get(write.key);
        if (priorRead) throw priorRead;
        const opened =
          rows.findLast(({ state }) => state === "open") ??
          (closed ? undefined : await ensureDailyAsk(journal, batch));
        if (!opened) {
          if (!closed) pending++;
          continue;
        }
        if (
          records.some(
            (row) =>
              row.type === "verdict" &&
              row.verdict === "cannot_judge" &&
              row.item === opened.ask_ref &&
              row.revision === opened.opened_event_id
          )
        )
          continue;
        const selected = await dailySelection(journal, batch, opened);
        if (!selected || "retry" in selected) {
          if (!closed || selected?.retry) pending++;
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
          if (
            state === "applied" ||
            state === "refused" ||
            terminalDailyEditRead(records, key) ||
            (closed && !changed && !recover)
          )
            continue;
          if (blocked.has(edit.artifact)) {
            unsettled = true;
            continue;
          }
          try {
            if (typeof opened.ask_ref !== "string")
              throw new Error("The selected edit lacks its attributable answer");
            if (recover) {
              await applyDailyEdit(journal, write.key, edit, index, {
                recoveryOnly: true,
                ask: opened.ask_ref,
              });
              continue;
            }
            const proposal = batch.proposals?.[index];
            if (
              proposal &&
              !(await verifyFixedProposal(
                issue,
                proposal,
                edit,
                dailyFactReader(journal.readConfig, {
                  kind: "proxy",
                  item: opened.ask_ref,
                  project: issue.split("-")[0],
                  revision: key,
                  arrived: null,
                })
              ))
            )
              throw new Error(
                `The fixed proposal document no longer proves ${
                  proposal.proposal_ref ?? `${proposal.proposal_slug}@v${fixedProposalVersion}`
                }`
              );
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
                  selected.stillCurrent,
                  opened.ask_ref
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
            if (!(await stopDailyEditOnReadFailure(journal, write.key, index, error, failed))) {
              unsettled = true;
              failed(`dispatch://${edit.project}/artifact/${edit.artifact}`, error);
            }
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
        if (error instanceof DailyReadFailure && error.terminal) {
          await (journal.failed ?? failed)(error.item, error);
          const saved = batchRows(records, batch);
          await journal.append({
            type: "learning_batch",
            batch_key: write.key,
            learning_issue: issue,
            state: "refused",
            required_read_failed: true,
            write_unconfirmed:
              saved.some(({ state }) => state === "asking") &&
              !saved.some(({ state }) => state === "open"),
          });
        } else {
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
  }
  return pending;
}
