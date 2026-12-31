import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import type { LearningJournal } from "./learning-daily-asks.ts";
import { type Batch, batchRows } from "./learning-daily-batches.ts";
import { scopedLearningEvents } from "./learning-daily-events.ts";
import { dailyFactReader, getDailyFact, readDailyFact } from "./learning-daily-history-read.ts";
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
  | {
      selected: string[];
      answer_event_id: number;
      stillCurrent: (editKey: string) => Promise<boolean>;
    };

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
  const scope = {
    kind: "proxy",
    item: saved.ask_ref,
    project: issue.split("-")[0],
    revision: eventId,
    arrived: null,
  };
  const read = dailyFactReader(journal.readConfig, scope);
  const askPath = `/api/v1/asks/${id}`;
  function decodeAsk(body: unknown) {
    const ask = asObject(asObject(body)?.ask);
    if (
      !ask ||
      ask.id !== id ||
      ask.opened_event_id !== eventId ||
      ask.issue_key !== issue ||
      ask.artifact_id !== null ||
      ask.kind !== "question" ||
      ask.question !== batch.question ||
      ask.asked_of !== journal.owner ||
      ask.multiple !== true ||
      !verifyChoices(ask.options, batch) ||
      (ask.state !== "open" && ask.state !== "answered" && ask.state !== "resolved")
    )
      throw new UnreadableDispatchFact(`The approved choices cannot be established at ${askPath}`);
    const answer = asObject(ask.answer);
    if (
      ask.state === "answered" &&
      (!answer ||
        typeof answer.user !== "string" ||
        !nativeTime(answer.at) ||
        !isStrings(answer.selected) ||
        !answer.selected.every((value) => choices.has(value)))
    )
      throw new UnreadableDispatchFact(`The recorded answer cannot be read at ${askPath}`);
    return { ask, answer };
  }
  const choices = new Set(batch.options.map(({ label }) => label));
  const { ask, answer } = await read(askPath, decodeAsk);
  if (ask.state === "open") return;
  const root = `/api/v1/issues/${issue}`;
  const openingPath = `${root}/events?ids=${eventId}`;
  const sessions = batchRows(journal.records, batch)
    .filter((row) => row.state === "asking" && row.learning_issue === issue)
    .map(({ session }) => session);
  const opening = await read(openingPath, (body) => {
    const event = Array.isArray(body) && body.length === 1 ? asObject(body[0]) : null;
    const openedAt = nativeTime(event?.created_at);
    const opened = asObject(event?.payload);
    if (
      event?.id !== eventId ||
      typeof event.seq !== "number" ||
      !Number.isSafeInteger(event.seq) ||
      event.seq < 1 ||
      event.type !== "ask.opened" ||
      !openedAt ||
      event.issue_key !== issue ||
      event.artifact_id !== null ||
      opened?.id !== id ||
      opened.issue_key !== issue ||
      opened.artifact_id !== null ||
      opened.kind !== "question" ||
      opened.asked_of !== journal.owner ||
      opened.restored === true ||
      opened.question !== batch.question ||
      !sessions.some(
        (session) => learningWriter(event.actor, session) && learningWriter(opened.author, session)
      ) ||
      !verifyChoices(opened.options, batch) ||
      opened.multiple !== true
    )
      throw new UnreadableDispatchFact(
        `The original choices cannot be established at ${openingPath}`
      );
    return { id: eventId, seq: event.seq, openedAt };
  });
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
  const history = await learningAnswerHistory(
    scopedLearningEvents(root, opening.seq, read),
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
  if (!first || !latest || first.answer.orderAt < opening.openedAt) {
    await readDailyFact(
      journal.readConfig,
      scope,
      `${root}/events?after=${opening.seq}&order=asc&limit=100 answer proof`,
      async () => {
        throw new UnreadableDispatchFact(
          `Cannot attribute the owner's selection in ${saved.ask_ref}`
        );
      }
    );
    return;
  }
  return {
    selected: [...latest.answer.selected].sort(),
    answer_event_id: latest.id,
    async stillCurrent(editKey) {
      return readDailyFact(
        journal.readConfig,
        { ...scope, revision: editKey },
        `${askPath} before writing`,
        async () => {
          const current = decodeAsk(await getDailyFact(askPath));
          return current.ask.state === ask.state && isDeepStrictEqual(current.answer, answer);
        }
      );
    },
  };
}
