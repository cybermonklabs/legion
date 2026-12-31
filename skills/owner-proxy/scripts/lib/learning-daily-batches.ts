import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import type { DailyEdit } from "./learning-daily-documents.ts";
import { MAX_ASK_OPTIONS, MAX_ASK_WORDING, packLearningChoices } from "./learning-daily-packing.ts";
import {
  fixedProposal,
  fixedProposalVersion,
  learningTarget,
  proposalKey,
} from "./learning-daily-proposals.ts";
import type { LearningDispatchCreate } from "./learning-dispatch-create.ts";
import {
  encodePublicLearningKeepOption,
  encodePublicLearningOption,
} from "./learning-public-receipt.ts";
import { publicLearningProposalRef } from "./learning-public-receipt-format.ts";

export interface DailyPlan {
  day: string;
  issue?: string;
  edits: DailyEdit[];
  drafts: DailyEdit[];
  cursor?: number;
  sourceIds: string[];
}

export type Batch = {
  write: LearningDispatchCreate;
  question: string;
  options: { label: string; description: string }[];
  edits: DailyEdit[];
  proposals?: (ProxyEntry | undefined)[];
} & ({ issue: string; artifact?: never } | { issue?: never; artifact: string });

function askQuestion(day: string, key: string) {
  return `Which project spec edits do you approve for ${day}? Select every edit to apply.\n\nOwner proxy request key: ${key}`;
}

function inlineDescription(edit: DailyEdit, proposal?: string) {
  if (edit.baseVersion !== undefined) {
    const publicEdit = {
      ...edit,
      baseVersion: edit.baseVersion,
      revert: edit.revert !== undefined,
    };
    return edit.keep
      ? encodePublicLearningKeepOption(publicEdit, edit.keep.version, edit.keep.block, proposal)
      : encodePublicLearningOption(publicEdit, proposal);
  }
  if (proposal)
    return `Document ${edit.document} in ${edit.project}\n\n[Exact proposed edit](${proposal})`;
  return `Document ${edit.document} in ${edit.project}\n\nTarget: ${learningTarget(edit)}\n\nOld: ${edit.old ?? "(new paragraph at the end)"}\n\nNew: ${edit.text}\n\n[Owner's decision](${edit.source})`;
}

function dailyAskKey(owner: string, day: string, index: number) {
  return dispatchCreateKey("learning-daily-ask", owner, day, String(index));
}

export function needsProposalDocument(day: string, owner: string, edit: DailyEdit) {
  return (
    askQuestion(day, dailyAskKey(owner, day, 0)).length +
      "Edit 1".length +
      inlineDescription(edit).length >
    MAX_ASK_WORDING
  );
}

export function dailyBatches(plan: DailyPlan, owner: string, records: readonly ProxyEntry[]) {
  const { day, edits, issue } = plan;
  if (!issue) return legacyBatches(day, edits, owner);
  const ref = `dispatch://${issue}`;
  const descriptions: string[] = [];
  const proposals: (ProxyEntry | undefined)[] = [];
  for (const [index, edit] of edits.entries()) {
    const oversized = needsProposalDocument(day, owner, edit);
    const fixed = oversized
      ? fixedProposal(records, proposalKey(owner, day, issue, index))
      : undefined;
    if (oversized && !fixed) return;
    proposals.push(fixed);
    const pin = fixed?.proposal_ref;
    if (
      pin !== undefined &&
      (typeof fixed?.proposal_id !== "string" ||
        pin !== publicLearningProposalRef(fixed.proposal_id, fixedProposalVersion))
    )
      throw new Error("The fixed proposal's version link does not identify its saved artifact");
    const proposal = fixed
      ? (pin ?? `${ref}/artifact/${fixed.proposal_slug}@v${fixedProposalVersion}`)
      : undefined;
    descriptions.push(inlineDescription(edit, proposal));
  }
  const capacity = MAX_ASK_WORDING - askQuestion(day, dailyAskKey(owner, day, 0)).length;
  const units = descriptions.map((description) => "Edit 1".length + description.length);
  if (units.some((size) => size > capacity))
    throw new Error("A learning option exceeds the ask limit");
  return packLearningChoices(units, capacity).map((indexes, index): Batch => {
    const key = dailyAskKey(owner, day, index);
    return {
      write: { key, ref, operation: "learning_daily_ask" },
      issue,
      question: askQuestion(day, key),
      options: indexes.map((position, choice) => ({
        label: `Edit ${choice + 1}`,
        description: descriptions[position],
      })),
      edits: indexes.map((position) => edits[position]),
      proposals: indexes.map((position) => proposals[position]),
    };
  });
}

function legacyBatches(day: string, edits: DailyEdit[], owner: string): Batch[] {
  const groups: Batch[] = [];
  for (let offset = 0; offset < edits.length; ) {
    const { project, artifact } = edits[offset];
    const key = dailyAskKey(owner, day, groups.length);
    const ref = `dispatch://${project}/artifact/${artifact}`;
    const question = askQuestion(day, key);
    const options: Batch["options"] = [];
    let units = question.length;
    const batch: DailyEdit[] = [];
    for (const edit of edits.slice(offset, offset + MAX_ASK_OPTIONS)) {
      const label = `Edit ${options.length + 1}`;
      const description = `Document ${edit.document} in ${edit.project}\n\nOld: ${edit.old ?? "(new paragraph at the end)"}\n\nNew: ${edit.text}\n\n[Owner's decision](${edit.source})`;
      if (units + label.length + description.length > MAX_ASK_WORDING) {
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

export function dailyDraftBatchKey(owner: string, day: string) {
  return dispatchCreateKey("learning-daily-drafts", owner, day);
}
