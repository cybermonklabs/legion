import type { ProxyEntry } from "./entry.ts";
import { applyDailyEdit } from "./learning-daily-apply.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { type DailyPlan, dailyDraftBatchKey, dailyEditKey } from "./learning-daily-batches.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { hasOwnerSpecApproval } from "./learning-draft-history.ts";
import { readLandedDraftEdit } from "./learning-draft-history-resolution.ts";

const refOf = (edit: DailyEdit) => `dispatch://${edit.project}/artifact/${edit.artifact}`;

export async function partitionSpecEdits(
  choices: DailyEdit[],
  owner: string,
  unavailable: (project: string, ref: string, error: unknown) => void
) {
  const edits: DailyEdit[] = [];
  const drafts: DailyEdit[] = [];
  const history = new Map<string, Promise<boolean>>();
  for (const edit of choices) {
    try {
      if (edit.keep || edit.revert || edit.supersedes) {
        edits.push(edit);
        continue;
      }
      const approved = history.get(edit.artifact) ?? hasOwnerSpecApproval(edit.artifact, owner);
      history.set(edit.artifact, approved);
      ((await approved) ? edits : drafts).push(edit);
    } catch (error) {
      unavailable(edit.project, refOf(edit), error);
    }
  }
  return { edits, drafts };
}

export function editResult(records: readonly ProxyEntry[], key: string) {
  return records.findLast((row) => row.type === "learning_edit" && row.edit_key === key);
}

export function pendingDraftEdits(records: readonly ProxyEntry[], plan: DailyPlan, owner: string) {
  return plan.drafts.some((_, index) => {
    const state = editResult(
      records,
      dailyEditKey(dailyDraftBatchKey(owner, plan.day), index)
    )?.state;
    return !state || state === "sending" || state === "receipt";
  });
}

export async function settleDraftEdits(
  journal: LearningJournal,
  plan: DailyPlan,
  failed: (ref: string, error: unknown) => void,
  blocked: ReadonlySet<string>
) {
  let pending = 0;
  const key = dailyDraftBatchKey(journal.owner, plan.day);
  for (const [index, edit] of plan.drafts.entries()) {
    const state = editResult(journal.records, dailyEditKey(key, index))?.state;
    if (state && state !== "sending" && state !== "receipt") continue;
    if (blocked.has(edit.artifact)) {
      pending++;
      continue;
    }
    try {
      const result = await applyDailyEdit(journal, key, edit, index, { draft: true });
      if (result === undefined) pending++;
      if (result === false) failed(refOf(edit), "Dispatch could not apply the draft Spec edit");
    } catch (error) {
      pending++;
      failed(refOf(edit), error);
    }
  }
  return pending;
}

export async function settleRacedDraft(
  journal: LearningJournal,
  batchKey: string,
  edit: DailyEdit & { keep: NonNullable<DailyEdit["keep"]> },
  index: number,
  selected: boolean,
  stillCurrent: () => Promise<boolean>
) {
  const { records, append } = journal;
  const { key, version, block } = edit.keep;
  if (records.some((row) => row.type === "learning_draft_decision" && row.edit_key === key))
    return true;
  const race = readLandedDraftEdit(editResult(records, key));
  if (
    !race ||
    race.version !== version ||
    race.block !== block ||
    race.artifact !== edit.artifact ||
    race.old !== edit.old ||
    race.text !== edit.text
  ) {
    throw new Error("The keep-or-revert option lacks its exact original draft receipt");
  }
  let state = "kept";
  if (!selected) {
    const outcome = await applyDailyEdit(
      journal,
      batchKey,
      {
        ...edit,
        block: race.block,
        old: edit.text,
        text: edit.old ?? "",
      },
      index,
      { revert: race, stillCurrent }
    );
    if (outcome === undefined) return;
    state = outcome ? "reverted" : "changed";
  } else if (!(await stillCurrent())) {
    return;
  }
  await append({
    type: "learning_draft_decision",
    edit_key: key,
    decision_key: dailyEditKey(batchKey, index),
    state,
  });
  return state !== "changed";
}
