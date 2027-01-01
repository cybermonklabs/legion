import { asObject, field, isStrings, stringField } from "./json.ts";
import { identityOf, nonEmpty } from "./sample-population.ts";
import type {
  FixedSample,
  NeutralSampleAsk,
  OpenedSampleDraw,
  SampleAnswer,
  SampleRecoveryNeed,
  SampleWakePorts,
  SampleWakeResult,
} from "./sample-types.ts";

const ASK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

function sameLogin(left: string, right: string): boolean {
  return left !== "" && left.toLowerCase() === right.toLowerCase();
}

export function sampleChoice(selected: readonly string[], text: string | null): string {
  if (selected.length === 1) return selected[0] ?? "";
  if (selected.length > 1) return JSON.stringify([...selected].sort());
  return text?.trim() ?? "";
}

export function askRefFits(ask: unknown, issue: string): ask is string {
  const prefix = `dispatch://${issue}/ask/`;
  return typeof ask === "string" && ask.startsWith(prefix) && ASK_ID.test(ask.slice(prefix.length));
}

function answerPayload(selected: unknown, text: unknown, request: NeutralSampleAsk) {
  if (
    !isStrings(selected) ||
    selected.some((label) => !request.options.some((option) => option.label === label)) ||
    new Set(selected).size !== selected.length ||
    (!request.multiple && selected.length > 1) ||
    (text !== null && typeof text !== "string") ||
    (!selected.length && !text?.trim())
  ) {
    return null;
  }
  return { selected, text };
}

function recordedPayloadFits(answer: SampleAnswer, request: NeutralSampleAsk): boolean {
  if (answer.selected === undefined && answer.text === undefined) return true;
  const payload = answerPayload(answer.selected, answer.text, request);
  return payload !== null && sampleChoice(payload.selected, payload.text) === answer.choice;
}

export function answerFits(answer: SampleAnswer, draw: OpenedSampleDraw): boolean {
  const actor = asObject(answer?.actor);
  return (
    asObject(answer) !== null &&
    answer.ask === draw.sample.ask &&
    actor?.kind === "user" &&
    actor.act == null &&
    nonEmpty(answer.user) &&
    sameLogin(answer.user, draw.request.asked_of) &&
    nonEmpty(actor.id) &&
    sameLogin(actor.id, answer.user) &&
    nonEmpty(answer.at) &&
    Date.parse(draw.sample.openedAt) < Date.parse(answer.at) &&
    nonEmpty(answer.choice) &&
    recordedPayloadFits(answer, draw.request)
  );
}

/**
 * Checks a Dispatch read against the draw's request. Its author must be a session that sent an
 * attempt at or before the ask's creation time.
 */
export function askReceipt(
  row: Record<string, unknown> | null,
  id: string,
  request: NeutralSampleAsk,
  writers: readonly { session: string; at: string }[],
  fixedAt: string
) {
  const ask = `dispatch://${request.issue}/ask/${id}`;
  const openedAt = stringField(row, "created_at");
  const openedEventId = field(row, "opened_event_id");
  const session = stringField(field(row, "author"), "id");
  if (
    !row ||
    !ASK_ID.test(id) ||
    row.id !== id ||
    row.ref !== ask ||
    row.issue_key !== request.issue ||
    stringField(row.author, "kind") !== "session" ||
    !writers.some(
      (writer) => writer.session === session && Date.parse(writer.at) <= Date.parse(openedAt)
    ) ||
    !(Date.parse(fixedAt) < Date.parse(openedAt)) ||
    typeof openedEventId !== "number" ||
    !Number.isSafeInteger(openedEventId) ||
    openedEventId <= 0
  ) {
    throw new Error(`Dispatch ask ${id} is not the sample ask its request key opened`);
  }
  return { ask, openedAt, openedEventId, session, row };
}

function directAnswer(entry: unknown, { request, sample }: OpenedSampleDraw): SampleAnswer | null {
  const answer = asObject(entry);
  const user = stringField(answer, "user");
  const payload = answerPayload(answer?.selected ?? [], answer?.text ?? null, request);
  const at = stringField(answer, "at");
  if (
    !answer ||
    answer.act != null ||
    !sameLogin(user, request.asked_of) ||
    !payload ||
    !(Date.parse(sample.openedAt) < Date.parse(at))
  ) {
    return null;
  }
  const choice = sampleChoice(payload.selected, payload.text);
  return { ask: sample.ask, actor: { kind: "user", id: user }, user, at, choice, ...payload };
}

type SampleCapture =
  | { state: "voided"; reason: string }
  | { state: "answered"; answer: SampleAnswer }
  | { state: "pending"; needs?: SampleRecoveryNeed };

function captureAnswer(row: Record<string, unknown>, draw: OpenedSampleDraw): SampleCapture {
  const { request } = draw;
  const options = row.options;
  if (
    row.kind !== request.kind ||
    row.question !== request.question ||
    row.multiple !== request.multiple ||
    row.edited_at != null ||
    !Array.isArray(options) ||
    options.length !== request.options.length ||
    options.some(
      (option, index) =>
        field(option, "label") !== request.options[index]?.label ||
        stringField(option, "description") !== ""
    )
  ) {
    return { state: "voided", reason: "The ask's question or options changed after it opened" };
  }
  const history = field(row.thread, "answers");
  if (!Array.isArray(history)) return { state: "pending", needs: "ask_answer_history" };
  let earliest: SampleAnswer | null = null;
  for (const entry of history) {
    const answer = directAnswer(entry, draw);
    if (answer && (!earliest || Date.parse(answer.at) < Date.parse(earliest.at))) earliest = answer;
  }
  return earliest ? { state: "answered", answer: earliest } : { state: "pending" };
}

export async function settleSampleAsk(
  draw: OpenedSampleDraw,
  row: Record<string, unknown>,
  journal: SampleWakePorts["journal"],
  result: SampleWakeResult
) {
  const { ask } = draw.sample;
  const capture = captureAnswer(row, draw);
  if (capture.state === "voided") {
    await journal.append({ type: "voided", ask, reason: capture.reason });
    result.voided.push(ask);
  } else if (capture.state === "answered") {
    await journal.append({ type: "answer", ask, answer: capture.answer });
    result.answers.push(capture.answer);
  } else if (capture.needs) {
    const identity = identityOf(draw.sample.item);
    result.blocked.push({ wakeId: draw.wakeId, identity, ask, needs: capture.needs });
  }
}

export async function confirmSampleOpen(
  wakeId: string,
  commitment: FixedSample,
  request: NeutralSampleAsk,
  id: string,
  writers: readonly { session: string; at: string }[],
  { journal, dispatch }: SampleWakePorts,
  result: SampleWakeResult
) {
  const read = asObject(await dispatch.read(id));
  const { ask, session, openedAt, openedEventId, row } = askReceipt(
    read,
    id,
    request,
    writers,
    commitment.fixedAt
  );
  await journal.append({
    type: "opened",
    wakeId,
    identity: identityOf(commitment.item),
    hash: commitment.hash,
    ask,
    session,
    openedAt,
    openedEventId,
  });
  const sample = { ...commitment, ask, openedAt };
  result.opened.push(sample);
  await settleSampleAsk({ wakeId, sample, session, request, openedEventId }, row, journal, result);
}
