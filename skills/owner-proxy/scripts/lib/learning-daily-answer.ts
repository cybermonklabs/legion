import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import type { Batch } from "./learning-daily-batches.ts";
import { getLearning, uuid } from "./learning-daily-sources.ts";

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
  const id = saved.ask_id;
  if (typeof id !== "string" || !uuid.test(id))
    throw new Error("The saved learning ask ID is invalid");
  const body = asObject(await getLearning(`/api/v1/asks/${id}`));
  const ask = asObject(body?.ask);
  if (
    ask?.id !== id ||
    ask.opened_event_id !== saved.opened_event_id ||
    ask.artifact_id !== batch.artifact ||
    ask.asked_of !== journal.owner ||
    ask.multiple !== true ||
    !verifyChoices(ask.options, batch)
  )
    throw new Error(`The learning ask's approved choices cannot be established (${saved.ask_ref})`);
  if (ask.state === "open") return;
  const events = `/api/v1/artifacts/${batch.artifact}/events`;
  const log = await getLearning(`${events}?ids=${saved.opened_event_id}`);
  const opening = Array.isArray(log) && log.length === 1 ? asObject(log[0]) : null;
  const opened = asObject(opening?.payload);
  if (
    opening?.type !== "ask.opened" ||
    opening.id !== saved.opened_event_id ||
    opening.artifact_id !== batch.artifact ||
    opened?.id !== id ||
    typeof opening.id !== "number" ||
    typeof opening.seq !== "number" ||
    !Number.isSafeInteger(opening.seq) ||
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
  let after = opening.seq;
  for (;;) {
    const page = await getLearning(`${events}?after=${after}&order=asc&limit=100`);
    if (!Array.isArray(page)) throw new Error(`Cannot read answer events for ${saved.ask_ref}`);
    for (const value of page) {
      const event = asObject(value);
      if (typeof event?.seq !== "number" || !Number.isSafeInteger(event.seq) || event.seq <= after)
        throw new Error(`Invalid answer event page for ${saved.ask_ref}`);
      after = event.seq;
      if (event.type !== "ask.answered" || event.artifact_id !== batch.artifact) continue;
      const payload = asObject(event.payload);
      const actor = asObject(event.actor);
      const native = asObject(payload?.answer);
      if (
        payload?.id === id &&
        payload.artifact_id === batch.artifact &&
        payload.asked_of === journal.owner &&
        payload.opened_event_id === opening.id &&
        payload.multiple === true &&
        payload.restored !== true &&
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
        typeof event.id === "number" &&
        Number.isSafeInteger(event.id) &&
        event.id > opening.id
      ) {
        matches.push(event.id);
      }
    }
    if (page.length < 100) break;
  }
  if (matches.length !== 1)
    throw new Error(`Cannot attribute the owner's selection in ${saved.ask_ref}`);
  return { selected, answer_event_id: matches[0] };
}
