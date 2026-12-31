import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { type Batch, batchRows } from "./learning-daily-batches.ts";
import { getLearning, scopedLearningEvent, scopedLearningEvents } from "./learning-daily-events.ts";
import { uuid } from "./learning-daily-sources.ts";
import { learningWriter } from "./learning-dispatch-create.ts";
import { learningAnswerHistory, nativeTime } from "./learning-public-receipt-ask.ts";

function verifyChoices(value: unknown, batch: Batch) {
  if (!Array.isArray(value)) return false;
  return isDeepStrictEqual(
    value.map((option) => {
      const { label, description } = asObject(option) ?? {};
      return { label, description };
    }),
    batch.options
  );
}

type DailySelection =
  | { selected: string[]; answer_event_id: null }
  | { selected: string[]; answer_event_id: number; stillCurrent: () => Promise<boolean> };

export async function dailySelection(
  journal: LearningJournal,
  batch: Batch,
  saved: ProxyEntry
): Promise<DailySelection | undefined> {
  const { ask_id: id, opened_event_id: eventId } = saved;
  const { issue } = batch;
  if (
    !issue ||
    saved.learning_issue !== issue ||
    saved.ask_ref !== `${batch.write.ref}/ask/${id}` ||
    typeof id !== "string" ||
    !uuid.test(id) ||
    typeof eventId !== "number" ||
    !Number.isSafeInteger(eventId) ||
    eventId < 1
  )
    throw new Error("The saved learning ask does not name its recorded issue and opening");
  const body = asObject(await getLearning(`/api/v1/asks/${id}`));
  const ask = asObject(body?.ask);
  if (
    ask?.id !== id ||
    ask.opened_event_id !== eventId ||
    ask.issue_key !== issue ||
    ask.artifact_id !== null ||
    ask.kind !== "question" ||
    ask.question !== batch.question ||
    ask.asked_of !== journal.owner ||
    ask.multiple !== true ||
    !verifyChoices(ask.options, batch)
  )
    throw new Error(`The learning ask's approved choices cannot be established (${saved.ask_ref})`);
  if (ask.state === "open") return;
  const root = `/api/v1/issues/${issue}`;
  const opening = await scopedLearningEvent(root, eventId);
  const openedAt = nativeTime(opening?.created_at);
  const sessions = batchRows(journal.records, batch)
    .filter((row) => row.state === "asking" && row.learning_issue === issue)
    .map(({ session }) => session);
  const opened = asObject(opening?.payload);
  if (
    opening?.type !== "ask.opened" ||
    !openedAt ||
    opening.issue_key !== issue ||
    opening.artifact_id !== null ||
    opened?.id !== id ||
    opened.issue_key !== issue ||
    opened.artifact_id !== null ||
    opened.kind !== "question" ||
    opened.asked_of !== journal.owner ||
    opened.restored === true ||
    opened.question !== batch.question ||
    !sessions.some(
      (session) => learningWriter(opening.actor, session) && learningWriter(opened.author, session)
    ) ||
    !verifyChoices(opened.options, batch) ||
    opened.multiple !== true
  ) {
    throw new Error(`The original choices cannot be established (${saved.ask_ref})`);
  }
  const answer = asObject(ask.answer);
  if (ask.state === "resolved" && !answer) return { selected: [], answer_event_id: null };
  if (
    ask.state !== "answered" ||
    !answer ||
    answer.act != null ||
    typeof answer.user !== "string" ||
    answer.user.toLowerCase() !== journal.owner ||
    typeof answer.at !== "string" ||
    !isStrings(answer.selected)
  )
    return;
  const choices = new Set(batch.options.map(({ label }) => label));
  if (!answer.selected.every((value) => choices.has(value)))
    throw new Error(`Dispatch returned an unknown choice for ${saved.ask_ref}`);
  const history = await learningAnswerHistory(
    scopedLearningEvents(root, opening.seq),
    id,
    issue,
    journal.owner,
    opening.id,
    answer,
    choices,
    (payload) =>
      payload.issue_key === issue &&
      payload.artifact_id === null &&
      payload.kind === "question" &&
      payload.question === batch.question &&
      payload.asked_of === journal.owner &&
      payload.opened_event_id === opening.id &&
      payload.multiple === true &&
      payload.restored !== true &&
      verifyChoices(payload.options, batch)
  );
  const first = history?.[0];
  const latest = history?.at(-1);
  if (!first || !latest || first.answer.orderAt < openedAt)
    throw new Error(`Cannot attribute the owner's selection in ${saved.ask_ref}`);
  return {
    selected: [...latest.answer.selected].sort(),
    answer_event_id: latest.id,
    async stillCurrent() {
      const response = asObject(await getLearning(`/api/v1/asks/${id}`));
      const current = asObject(response?.ask);
      return current?.state === ask.state && isDeepStrictEqual(current?.answer, answer);
    },
  };
}
