import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { batchRows, dailyBatches, dailyEditKey } from "./learning-daily-batches.ts";
import {
  type DailyEdit,
  projectSpec,
  proposeEdits,
  readSpecText,
} from "./learning-daily-documents.ts";
import { getLearning, learningEventHead } from "./learning-daily-events.ts";
import { dayPlans, pendingDailyAsks, unfinishedBatch } from "./learning-daily-schedule.ts";
import { ownerWords } from "./learning-daily-sources.ts";

export async function planDailyEdits(
  config: ProxyConfig,
  records: ProxyEntry[],
  day: string,
  from: Date,
  failed: (ref: string, error: unknown) => void
) {
  const owner = config.owner.email.toLowerCase();
  const plans = dayPlans(records, owner);
  const cursor = plans.findLast((plan) => plan.cursor !== undefined)?.cursor;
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
      unavailable(root.split("/")[2], root, pending.error);
      unreadableRoots.push(...pending.roots.map((ref) => ref.toLowerCase()));
    } else {
      pendingAsks.add(pending.id);
    }
  }
  const sources = await ownerWords(config, records, from, cursor, head, seen, unavailable, {
    ids: pendingAsks,
    unreadableRoots,
  });
  const { excluded, stale } = priorChoices(records, plans, owner, day);
  const renewed = await renewStaleEdits(stale, failed);
  const proposals = await proposeEdits(config, sources.words, failed, unavailable);
  const targets = new Set<string>();
  const edits = [...renewed, ...proposals].filter((edit) => {
    const location = JSON.stringify([edit.artifact, edit.block ?? edit.text]);
    if (excluded.has(choiceKey(edit)) || targets.has(location)) return false;
    try {
      dailyBatches(day, [edit], owner);
      targets.add(location);
      return true;
    } catch (error) {
      failed(`dispatch://${edit.project}/artifact/${edit.artifact}`, error);
      return false;
    }
  });
  const sourceIds = [...sources.consumed]
    .filter(([, project]) => !unreadProjects.has(project))
    .map(([id]) => id);
  return { edits, sourceCursor: unreadProjects.size ? cursor : head, sourceIds };
}

function choiceKey({ artifact, block, words }: DailyEdit) {
  return JSON.stringify([artifact, block, words]);
}

function priorChoices(
  records: ProxyEntry[],
  plans: ReturnType<typeof dayPlans>,
  owner: string,
  day: string
) {
  const excluded = new Set<string>();
  const stale = new Map<string, DailyEdit>();
  const superseded = new Set(plans.flatMap(({ edits }) => edits.map((edit) => edit.supersedes)));
  const editStates = new Map(
    records
      .filter((row) => row.type === "learning_edit")
      .map((row) => [row.edit_key, row.state] as const)
  );
  for (const plan of plans) {
    for (const batch of dailyBatches(plan.day, plan.edits, owner)) {
      const answer = asObject(
        batchRows(records, batch).findLast(({ state }) => state === "answer")?.answer
      );
      const selected =
        typeof answer?.answer_event_id === "number" && isStrings(answer.selected)
          ? new Set(answer.selected)
          : undefined;
      const pending = unfinishedBatch(records, batch.write.key);
      for (const [index, edit] of batch.edits.entries()) {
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
  return { excluded, stale };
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
      renewed.push({ ...edit, ...spec, old, supersedes });
    } catch (error) {
      failed(ref, error);
    }
  }
  return renewed;
}
