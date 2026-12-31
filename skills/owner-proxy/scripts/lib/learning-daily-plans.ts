import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import {
  batchRows,
  type DailyPlan,
  dailyBatches,
  dailyDraftBatchKey,
  dailyEditKey,
} from "./learning-daily-batches.ts";
import {
  type DailyEdit,
  projectSpec,
  proposeEdits,
  readSpecText,
} from "./learning-daily-documents.ts";
import { editResult, partitionSpecEdits } from "./learning-daily-drafts.ts";
import { getLearning, learningEventHead } from "./learning-daily-events.ts";
import { dayPlans, pendingDailyAsks, unfinishedBatch } from "./learning-daily-schedule.ts";
import { ownerWords } from "./learning-daily-sources.ts";
import { readLandedDraftEdit } from "./learning-draft-history-resolution.ts";
import { learningReviewAskId } from "./learning-review-ref.ts";
import { dailyRunInput } from "./learning-run-input.ts";

export async function planDailyEdits(
  config: ProxyConfig,
  records: ProxyEntry[],
  day: string,
  startedAt: Date,
  failed: (ref: string, error: unknown) => void
) {
  const owner = config.owner.email.toLowerCase();
  const plans = dayPlans(records, owner);
  const bounds = dailyRunInput(records, owner, startedAt);
  const cursor = bounds.after;
  const seen = new Set(plans.flatMap((plan) => plan.sourceIds));
  const head = await learningEventHead();
  const unreadProjects = new Set<string>();
  const unavailable = (project: string, ref: string, error: unknown) => {
    unreadProjects.add(project);
    failed(ref, error);
  };
  const pendingAsks = new Set<string>();
  const unreadableRoots: string[] = [];
  for await (const pending of pendingDailyAsks(records, owner)) {
    if ("error" in pending) {
      const [root] = pending.roots;
      unavailable(pending.project, root, pending.error);
      unreadableRoots.push(...pending.roots.map((ref) => ref.toLowerCase()));
    } else {
      pendingAsks.add(pending.id);
    }
  }
  const sources =
    +bounds.from < +bounds.to
      ? await ownerWords(
          config,
          records,
          bounds.sourceStart,
          cursor,
          head,
          seen,
          unavailable,
          {
            ids: pendingAsks,
            unreadableRoots,
          },
          { storeFrom: bounds.from, storeTo: bounds.to }
        )
      : { words: [], consumed: new Map<string, string>(), through: cursor, events: [] };
  const { excluded, stale, races } = priorChoices(records, plans, owner, day);
  const renewed = await renewStaleEdits(stale, failed);
  const knownAsks = new Set(pendingAsks);
  for (const row of records) {
    const id = learningReviewAskId(row);
    if (id) knownAsks.add(id);
  }
  const { proposals, direct, protectedBlocks } = await proposeEdits(
    config,
    sources.words,
    { events: sources.events, bounds: { ...bounds, head }, seen },
    knownAsks,
    failed,
    unavailable,
    unreadProjects
  );
  const targets = new Set<string>();
  const choices = [...races, ...renewed, ...proposals].filter((edit) => {
    const location = JSON.stringify([edit.artifact, edit.block ?? edit.text]);
    if (!edit.keep && edit.block !== null && protectedBlocks.get(edit.artifact)?.has(edit.block))
      return false;
    if ((!edit.keep && excluded.has(choiceKey(edit))) || targets.has(location)) return false;
    targets.add(location);
    return true;
  });
  const { edits, drafts } = await partitionSpecEdits(choices, owner, unavailable);
  for (const word of direct) sources.consumed.set(`event:${word.eventId}`, word.project);
  const sourceIds = [...sources.consumed]
    .filter(([, project]) => !unreadProjects.has(project))
    .map(([id]) => id);
  const { checkpoint } = dailyRunInput(records, owner, startedAt, {
    head,
    through: sources.through,
    complete: +bounds.from < +bounds.to && unreadProjects.size === 0,
  });
  return { edits, drafts, sourceCursor: checkpoint?.id, sourceCursorAt: checkpoint?.at, sourceIds };
}

function choiceKey({ artifact, block, words }: DailyEdit) {
  return JSON.stringify([artifact, block, words]);
}

function priorChoices(records: ProxyEntry[], plans: DailyPlan[], owner: string, day: string) {
  const excluded = new Set<string>();
  const stale = new Map<string, DailyEdit>();
  const superseded = new Set(plans.flatMap(({ edits }) => edits.map((edit) => edit.supersedes)));
  const editStates = new Map(
    records
      .filter((row) => row.type === "learning_edit")
      .map((row) => [row.edit_key, row.state] as const)
  );
  const pendingKeeps = new Set<string>();
  const finishedKeeps = new Set(
    records.filter((row) => row.type === "learning_draft_decision").map((row) => row.edit_key)
  );
  for (const plan of plans) {
    const batches = dailyBatches(plan, owner, records);
    if (!batches) {
      for (const edit of plan.edits) excluded.add(choiceKey(edit));
      for (const edit of plan.edits) if (edit.keep) pendingKeeps.add(edit.keep.key);
      continue;
    }
    for (const batch of batches) {
      const answer = asObject(
        batchRows(records, batch).findLast(({ state }) => state === "answer")?.answer
      );
      const selected =
        typeof answer?.answer_event_id === "number" && isStrings(answer.selected)
          ? new Set(answer.selected)
          : undefined;
      const pending = unfinishedBatch(records, batch.write.key);
      for (const [index, edit] of batch.edits.entries()) {
        if (edit.keep) {
          if (pending) pendingKeeps.add(edit.keep.key);
          continue;
        }
        const key = dailyEditKey(batch.write.key, index);
        const state = editStates.get(key);
        if (selected && !selected.has(batch.options[index].label)) {
          excluded.add(choiceKey(edit));
        } else if (selected && state === "stale" && plan.day < day && !superseded.has(key)) {
          stale.set(key, edit);
        } else if (pending && (!state || state === "sending" || state === "receipt")) {
          excluded.add(choiceKey(edit));
        }
      }
    }
  }
  const races: DailyEdit[] = [];
  for (const plan of plans) {
    const batchKey = dailyDraftBatchKey(owner, plan.day);
    for (const [index, edit] of plan.drafts.entries()) {
      const key = dailyEditKey(batchKey, index);
      const row = editResult(records, key);
      if (!row || row.state === "sending" || row.state === "receipt") {
        excluded.add(choiceKey(edit));
      } else if (row.state === "requires_approval" && plan.day < day && !superseded.has(key)) {
        stale.set(key, edit);
      } else if (
        row.state === "landed_after_approval" &&
        plan.day < day &&
        !pendingKeeps.has(key) &&
        !finishedKeeps.has(key)
      ) {
        const race = readLandedDraftEdit(row);
        if (race)
          races.push({
            ...edit,
            baseVersion: edit.baseVersion ?? race.base_version,
            keep: { key, version: race.version, block: race.block },
          });
      }
    }
  }
  return { excluded, stale, races };
}

async function renewStaleEdits(
  stale: ReadonlyMap<string, DailyEdit>,
  failed: (ref: string, error: unknown) => void
) {
  const renewed: DailyEdit[] = [];
  for (const [supersedes, edit] of stale) {
    const ref = `dispatch://${edit.project}/artifact/${edit.artifact}`;
    try {
      const spec = projectSpec(
        await getLearning(`/api/v1/artifacts/${edit.artifact}`),
        edit.project
      );
      if (!spec) continue;
      const current = await readSpecText(edit.artifact);
      if ([...current.paragraphs.values()].includes(edit.text)) continue;
      const old = edit.block === null ? null : current.paragraphs.get(edit.block);
      if (old === undefined) continue;
      renewed.push({
        ...edit,
        ...spec,
        old,
        baseVersion: current.version ?? undefined,
        supersedes,
      });
    } catch (error) {
      failed(ref, error);
    }
  }
  return renewed;
}
