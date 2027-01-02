import { isDeepStrictEqual } from "node:util";
import { askPath } from "./dispatch-ask.ts";
import { readScopedEvents } from "./dispatch-scoped-events.ts";
import { asObject, isStrings } from "./json.ts";
import { editLabel, isLearningApprovalQuestion } from "./learning-public-receipt-format.ts";

export type PublicLearningRead = (path: string) => Promise<unknown>;

interface NativeEvent extends Record<string, unknown> {
  id: number;
  seq: number;
  type: string;
}

function positiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function nativeEvent(value: unknown): NativeEvent {
  const row = asObject(value);
  if (
    !row ||
    !positiveInteger(row.id) ||
    !positiveInteger(row.seq) ||
    typeof row.type !== "string"
  ) {
    throw new Error("Dispatch did not return a native event with an ID and sequence");
  }
  return { ...row, id: row.id, seq: row.seq, type: row.type };
}

export function nativeTime(value: unknown) {
  if (typeof value !== "string" || !Number.isFinite(Date.parse(value))) return;
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(value);
  if (match?.[0] === value) return `${match[1]}.${(match[2] ?? "").padEnd(9, "0")}Z`;
}

export async function* nativeEvents(
  read: PublicLearningRead,
  scope: { issue: string } | { artifact: string },
  afterSeq?: number
) {
  let previous = afterSeq ?? 0;
  for await (const row of readScopedEvents(read, scope, { limit: 100, afterSeq })) {
    const event = nativeEvent(row);
    if (event.seq <= previous)
      throw new Error("Dispatch returned events out of issue or artifact order");
    previous = event.seq;
    yield event;
  }
}

export function directOwner(value: unknown, owner: string) {
  const actor = asObject(value);
  return actor?.kind === "user" && actor.id === owner && actor.proven === true && actor.act == null;
}

interface LearningAnswer {
  user: string;
  at: string;
  orderAt: string;
  selected: string[];
  text: unknown;
  act: unknown;
}

function learningAnswer(value: unknown, choices: ReadonlySet<string>): LearningAnswer | undefined {
  const { user, at, selected, text, act } = asObject(value) ?? {};
  const orderAt = nativeTime(at);
  if (
    typeof user !== "string" ||
    typeof at !== "string" ||
    !orderAt ||
    !isStrings(selected) ||
    new Set(selected).size !== selected.length ||
    !selected.every((choice) => choices.has(choice)) ||
    (text != null && typeof text !== "string")
  )
    return;
  return { user, at, orderAt, selected, text: text ?? null, act: act ?? null };
}

export async function learningAnswerHistory(
  events: AsyncIterable<Record<string, unknown> & { id: number }>,
  askId: string,
  issue: string,
  owner: string,
  opening: { id: number; seq: number; openedAt: string },
  current: unknown,
  choices: ReadonlySet<string>,
  sameAsk: (payload: Record<string, unknown>) => boolean
) {
  const openedAt = nativeTime(opening.openedAt);
  const snapshot = learningAnswer(current, choices);
  if (
    !openedAt ||
    !positiveInteger(opening.id) ||
    !positiveInteger(opening.seq) ||
    !snapshot ||
    snapshot.user !== owner ||
    snapshot.act !== null
  )
    return;
  const history: { id: number; answer: LearningAnswer; direct: boolean }[] = [];
  let previousSeq = opening.seq;
  for await (const event of events) {
    if (event.type !== "ask.answered") continue;
    const payload = asObject(event.payload);
    if (payload?.id !== askId) continue;
    const prior = history.at(-1);
    const answer = learningAnswer(payload.answer, choices);
    const actor = asObject(event.actor);
    if (
      event.issue_key !== issue ||
      event.artifact_id !== null ||
      event.id <= (prior?.id ?? opening.id) ||
      !positiveInteger(event.seq) ||
      event.seq <= previousSeq ||
      !sameAsk(payload) ||
      !answer ||
      answer.user !== owner ||
      answer.orderAt < openedAt ||
      actor?.kind !== "user" ||
      actor.id !== answer.user ||
      !isDeepStrictEqual(answer.act, actor.act ?? null) ||
      (prior
        ? !isDeepStrictEqual(learningAnswer(payload.previous_answer, choices), prior.answer) ||
          answer.orderAt <= prior.answer.orderAt
        : payload.previous_answer != null)
    )
      return;
    previousSeq = event.seq;
    history.push({ id: event.id, answer, direct: directOwner(actor, owner) });
  }
  const latest = history.at(-1);
  if (!latest?.direct) return;
  if (isDeepStrictEqual(latest.answer, snapshot))
    return { kind: "current", latest, history } as const;
  if (history.some(({ answer, direct }) => direct && isDeepStrictEqual(answer, snapshot)))
    return { kind: "advanced" } as const;
}

function askOptions(value: unknown) {
  if (!Array.isArray(value) || !value.length || value.length > 8) return;
  const labels = new Set<string>();
  const options: { label: string; description: string | null }[] = [];
  for (const raw of value) {
    const option = asObject(raw);
    if (
      typeof option?.label !== "string" ||
      labels.has(option.label) ||
      (option.description != null && typeof option.description !== "string")
    )
      return;
    labels.add(option.label);
    options.push({ label: option.label, description: option.description ?? null });
  }
  return options;
}

function issueAsk(ask: Record<string, unknown> | null, id: string, issue: string, owner: string) {
  return (
    !!ask &&
    ask.id === id &&
    ask.issue_key === issue &&
    ask.artifact_id === null &&
    ask.block_id === null &&
    ask.kind === "question" &&
    ask.asked_of === owner &&
    ask.multiple === true
  );
}

export async function provePublicLearningChoice(
  read: PublicLearningRead,
  issue: string,
  askId: string,
  label: string,
  owner: string
) {
  if (!editLabel.test(label)) return;
  const ask = asObject(await read(askPath(askId)));
  if (
    !ask ||
    !issueAsk(ask, askId, issue, owner) ||
    ask.state !== "answered" ||
    !positiveInteger(ask.opened_event_id) ||
    !isLearningApprovalQuestion(ask.question)
  )
    return;
  const options = askOptions(ask.options);
  const description = options?.find((value) => value.label === label)?.description;
  const answer = asObject(ask.answer);
  const answeredAt = nativeTime(answer?.at);
  const selected = answer?.selected;
  if (
    !description ||
    !options ||
    !answer ||
    answer.user !== owner ||
    answer.act != null ||
    !answeredAt ||
    !isStrings(selected) ||
    !selected.includes(label) ||
    new Set(selected).size !== selected.length ||
    !selected.every((choice) => options.some((option) => option.label === choice))
  )
    return;

  const opened = asObject(await read(`/api/v2/events?ids=${ask.opened_event_id}`));
  if (!Array.isArray(opened?.items) || opened.next !== null || opened.items.length !== 1) return;
  const opening = nativeEvent(opened.items[0]);
  const openedAt = nativeTime(opening.created_at);
  function sameAsk(payload: Record<string, unknown>) {
    return (
      !!ask &&
      issueAsk(payload, askId, issue, owner) &&
      payload.opened_event_id === opening.id &&
      payload.restored !== true &&
      payload.question === ask.question &&
      isDeepStrictEqual(askOptions(payload.options), options)
    );
  }
  const original = asObject(opening.payload);
  if (
    opening.type !== "ask.opened" ||
    opening.id !== ask.opened_event_id ||
    opening.issue_key !== issue ||
    opening.artifact_id !== null ||
    !openedAt ||
    openedAt > answeredAt ||
    !original ||
    !sameAsk(original)
  )
    return;

  const proof = await learningAnswerHistory(
    nativeEvents(read, { issue }, opening.seq),
    askId,
    issue,
    owner,
    { id: opening.id, seq: opening.seq, openedAt },
    answer,
    new Set(options.map(({ label }) => label)),
    sameAsk
  );
  if (proof?.kind !== "current") return;
  let selection: LearningAnswer | undefined;
  for (const entry of proof.history) {
    if (!entry.answer.selected.includes(label)) selection = undefined;
    else if (entry.direct && selection === undefined) selection = entry.answer;
  }
  if (selection)
    return { description, openedAt, selection, openingId: opening.id, openingSeq: opening.seq };
}
