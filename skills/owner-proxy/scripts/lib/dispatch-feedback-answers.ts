import {
  actorStamp,
  type DispatchFeedbackSources,
  type DispatchFeedbackStamp,
  feedbackActor,
  readAct,
} from "./dispatch-feedback-act.ts";
import {
  type DispatchRead,
  instant,
  integer,
  type JsonObject,
  list,
  object,
  readAnswerEvents,
  text,
} from "./dispatch-feedback-read.ts";

interface AnswerValue {
  selected: string[];
  text: string | null;
}

interface AnswerFeedbackBase extends DispatchFeedbackStamp {
  askId: string;
  askKind: string;
  ref: string;
  originalAnswerEventId: number;
  original: DispatchFeedbackStamp & { answer: AnswerValue };
}

export interface DispatchAgreement extends AnswerFeedbackBase {
  kind: "agreement";
}

export interface DispatchDisagreement extends AnswerFeedbackBase {
  kind: "disagreement";
  changedAnswerEventId: number;
  answer: AnswerValue;
  supersededAgreement?: DispatchFeedbackStamp;
}

interface AnswerRow {
  eventId: number;
  askId: string;
  askKind: string;
  ref: string;
  issueKey: string | null;
  answerInstant: string;
  user: string;
  answer: AnswerValue;
  stamp: DispatchFeedbackStamp;
}

function readAnswer(row: JsonObject, sources: DispatchFeedbackSources): AnswerRow {
  const answer = object(row.answer, "answer");
  const owner = object(row.owner, "answer owner");
  const act = readAct(answer.act);
  const legacyToken = act === null ? readAct(row.through_token) : null;
  const user = text(answer.user, "answer user");
  const eventId = integer(row.event_id, "answer event_id");
  return {
    eventId,
    askId: text(row.ask_id, "answer ask_id"),
    askKind: text(row.ask_kind, "answer ask_kind"),
    ref: text(row.ref, "answer ref"),
    issueKey:
      owner.issue == null ? null : text(object(owner.issue, "answer issue").key, "issue key"),
    answerInstant: instant(answer.at, "answer time"),
    user,
    answer: {
      selected: list(answer.selected, "answer selected").map((label) =>
        text(label, "option label")
      ),
      text: answer.text === null ? null : text(answer.text, "answer text"),
    },
    stamp: {
      at: text(row.at, "answer event time"),
      actor: legacyToken === null ? feedbackActor(user, act, sources, { eventId }) : "other",
      act: act ?? legacyToken,
    },
  };
}

function sameAnswer(left: AnswerValue, right: AnswerValue): boolean {
  const leftText = left.text?.trim() ? left.text : null;
  const rightText = right.text?.trim() ? right.text : null;
  const leftOptions = new Set(left.selected);
  const rightOptions = new Set(right.selected);
  return (
    leftText === rightText &&
    leftOptions.size === rightOptions.size &&
    left.selected.every((label) => rightOptions.has(label))
  );
}

function feedbackBase(original: AnswerRow) {
  return {
    askId: original.askId,
    askKind: original.askKind,
    ref: original.ref,
    originalAnswerEventId: original.eventId,
    original: { ...original.stamp, answer: original.answer },
  };
}

function answerKey(askId: string, time: string): string {
  return `${askId}/${time}`;
}

function agreementStamp(row: JsonObject): DispatchFeedbackStamp {
  const act = readAct(row.through_token);
  return {
    at: text(row.agreed_at, "agreement time"),
    actor: act === null ? "owner" : "other",
    act,
  };
}

export async function readAnswerFeedback(
  read: DispatchRead,
  answerRows: readonly JsonObject[],
  agreementRows: readonly JsonObject[],
  sources: DispatchFeedbackSources
): Promise<(DispatchAgreement | DispatchDisagreement)[]> {
  const answers = new Map<number, AnswerRow>();
  for (const row of answerRows) {
    if (row.kind !== "answer") continue;
    const answer = readAnswer(row, sources);
    answers.set(answer.eventId, answer);
  }

  const agreements = new Map<number, DispatchFeedbackStamp>();
  for (const row of agreementRows) {
    const eventId = integer(row.answer_event_id, "agreement answer_event_id");
    const answer = answers.get(eventId);
    if (answer?.askId === text(row.ask_id, "agreement ask_id")) {
      agreements.set(eventId, agreementStamp(row));
    }
  }

  const byAskAndTime = new Map<string, AnswerRow>();
  const latestByAsk = new Map<string, AnswerRow>();
  const needEvents: AnswerRow[] = [];
  const ordered = [...answers.values()].sort((left, right) =>
    left.answerInstant.localeCompare(right.answerInstant)
  );
  for (const answer of ordered) {
    const latest = latestByAsk.get(answer.askId);
    if (
      (answer.stamp.act === null && (latest !== undefined || agreements.has(answer.eventId))) ||
      (latest !== undefined && sameAnswer(answer.answer, latest.answer))
    ) {
      needEvents.push(answer);
    }
    byAskAndTime.set(answerKey(answer.askId, answer.answerInstant), answer);
    latestByAsk.set(answer.askId, answer);
  }

  const replacements: { changed: AnswerRow; original: AnswerRow }[] = [];
  const unchangedFrom = new Map<number, AnswerRow>();
  const ownerRepeats = new Map<number, DispatchFeedbackStamp>();
  const events = await readAnswerEvents(read, needEvents);
  for (const changed of needEvents) {
    const event = object(events.get(changed.eventId), "answer event");
    const payload = object(event.payload, "answer event payload");
    const eventActor = object(event.actor, "answer event actor");
    const eventAnswer = object(payload.answer, "answer event answer");
    if (
      event.type !== "ask.answered" ||
      payload.id !== changed.askId ||
      eventActor.kind !== "user" ||
      eventActor.id !== changed.user ||
      instant(eventAnswer.at, "answer event answer time") !== changed.answerInstant
    ) {
      throw new Error(`Dispatch answer event ${changed.eventId} does not match its answer row`);
    }
    changed.stamp = actorStamp(
      changed.stamp.at,
      { ...eventActor, act: eventActor.act ?? eventAnswer.act },
      sources,
      { eventId: changed.eventId }
    );
    if (payload.previous_answer == null) continue;
    const previous = object(payload.previous_answer, "previous answer");
    const previousInstant = instant(previous.at, "previous answer time");
    const prior = byAskAndTime.get(answerKey(changed.askId, previousInstant));
    if (
      prior === undefined ||
      previous.user !== prior.user ||
      previousInstant >= changed.answerInstant
    ) {
      throw new Error(`Dispatch could not match the previous answer for event ${changed.eventId}`);
    }
    const original = unchangedFrom.get(prior.eventId) ?? prior;
    if (sameAnswer(changed.answer, prior.answer)) {
      unchangedFrom.set(changed.eventId, original);
      if (changed.stamp.actor === "owner" && !ownerRepeats.has(original.eventId)) {
        ownerRepeats.set(original.eventId, changed.stamp);
      }
      continue;
    }
    if (changed.stamp.actor === "owner") replacements.push({ changed, original });
  }

  for (const [id, stamp] of agreements) {
    const original = unchangedFrom.get(id);
    if (original === undefined) continue;
    agreements.delete(id);
    const existing = agreements.get(original.eventId);
    if (
      existing === undefined ||
      (existing.actor !== "owner" && stamp.actor === "owner") ||
      (existing.actor === stamp.actor &&
        instant(stamp.at, "agreement time") < instant(existing.at, "agreement time"))
    ) {
      agreements.set(original.eventId, stamp);
    }
  }
  for (const [id, stamp] of ownerRepeats) {
    if (agreements.get(id)?.actor !== "owner") agreements.set(id, stamp);
  }

  const feedback: (DispatchAgreement | DispatchDisagreement)[] = [];
  for (const { changed, original } of replacements) {
    const supersededAgreement = agreements.get(original.eventId);
    agreements.delete(original.eventId);
    feedback.push({
      ...feedbackBase(original),
      ...changed.stamp,
      kind: "disagreement",
      changedAnswerEventId: changed.eventId,
      answer: changed.answer,
      ...(supersededAgreement === undefined ? {} : { supersededAgreement }),
    });
  }
  for (const [id, stamp] of agreements) {
    const original = answers.get(id);
    if (original !== undefined) {
      feedback.push({ ...feedbackBase(original), ...stamp, kind: "agreement" });
    }
  }
  return feedback;
}
