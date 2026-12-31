import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { type Batch, batchRows } from "./learning-daily-batches.ts";
import { getLearning, scopedLearningEvent, scopedLearningEvents } from "./learning-daily-events.ts";
import { uuid } from "./learning-daily-sources.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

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

export async function dailySelection(
  journal: LearningJournal,
  batch: Batch,
  saved: ProxyEntry
): Promise<{ selected: string[]; answer_event_id: number | null } | undefined> {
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
  const sessions = batchRows(journal.records, batch)
    .filter((row) => row.state === "asking" && row.learning_issue === issue)
    .map(({ session }) => session);
  const opened = asObject(opening?.payload);
  if (
    opening?.type !== "ask.opened" ||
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
  const selected = [...new Set(answer.selected)].sort();
  const matches: number[] = [];
  for await (const event of scopedLearningEvents(root, opening.seq)) {
    if (event.type !== "ask.answered" || event.issue_key !== issue || event.artifact_id !== null)
      continue;
    const payload = asObject(event.payload);
    const actor = asObject(event.actor);
    const native = asObject(payload?.answer);
    if (
      payload?.id === id &&
      payload.issue_key === issue &&
      payload.artifact_id === null &&
      payload.kind === "question" &&
      payload.question === batch.question &&
      payload.asked_of === journal.owner &&
      payload.opened_event_id === opening.id &&
      payload.multiple === true &&
      payload.restored !== true &&
      payload.previous_answer == null &&
      verifyChoices(payload.options, batch) &&
      actor?.kind === "user" &&
      actor.proven === true &&
      actor.act == null &&
      actor.id === journal.owner &&
      native?.user === answer.user &&
      native.act == null &&
      native.at === answer.at &&
      (native.text ?? null) === (answer.text ?? null) &&
      isStrings(native.selected) &&
      isDeepStrictEqual([...new Set(native.selected)].sort(), selected) &&
      event.id > opening.id
    ) {
      matches.push(event.id);
    }
  }
  if (matches.length !== 1)
    throw new Error(`Cannot attribute the owner's selection in ${saved.ask_ref}`);
  return { selected, answer_event_id: matches[0] };
}
