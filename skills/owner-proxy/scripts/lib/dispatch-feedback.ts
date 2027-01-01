import {
  actorStamp,
  type DispatchFeedbackSources,
  type DispatchFeedbackStamp,
  feedbackActor,
  readAct,
} from "./dispatch-feedback-act.ts";
import {
  type DispatchAgreement,
  type DispatchDisagreement,
  readAnswerFeedback,
} from "./dispatch-feedback-answers.ts";
import {
  type DispatchRead,
  instant,
  integer,
  type JsonObject,
  object,
  readDismissedRows,
  readOffsetRows,
  text,
} from "./dispatch-feedback-read.ts";

export type {
  DispatchFeedbackAct,
  DispatchFeedbackActor,
  DispatchFeedbackSources,
  DispatchFeedbackStamp,
} from "./dispatch-feedback-act.ts";
export type { DispatchAgreement, DispatchDisagreement } from "./dispatch-feedback-answers.ts";

export interface DispatchDirectReview extends DispatchFeedbackStamp {
  kind: "direct_review";
  reviewId: string;
  artifactId: string;
  version: number;
  state: string;
  reason: string | null;
  ref: string;
}

export interface DispatchDismissal extends DispatchFeedbackStamp {
  kind: "dismissal";
  threadId: string;
  threadKind: string;
  ref: string;
  dismissalEventId?: number;
}

export type DispatchFeedback =
  | DispatchAgreement
  | DispatchDisagreement
  | DispatchDirectReview
  | DispatchDismissal;

export async function readDispatchAskFeedback(
  read: DispatchRead,
  sources: DispatchFeedbackSources,
  askIds: readonly string[],
  proxyAnswers: readonly JsonObject[] = []
): Promise<(DispatchAgreement | DispatchDisagreement)[]> {
  const feedback: (DispatchAgreement | DispatchDisagreement)[] = [];
  for (const askId of new Set(askIds)) {
    const answers = await readOffsetRows(
      read,
      `/api/v2/asks/${encodeURIComponent(askId)}/my-answers`,
      {},
      "items"
    );
    const agreements = await readOffsetRows(read, "/api/v1/me/agreements", { ask: askId });
    if ([...answers, ...agreements].some((row) => row.ask_id !== askId)) {
      throw new Error(`Dispatch returned feedback outside ask ${askId}`);
    }
    const originals = new Map(
      proxyAnswers.filter((row) => row.ask_id === askId).map((row) => [row.event_id, row])
    );
    const history = [
      ...originals.values(),
      ...answers.filter((row) => !originals.has(row.event_id)),
    ];
    feedback.push(...(await readAnswerFeedback(read, history, agreements, sources)));
  }
  return newestFirst(feedback);
}

export async function readDispatchFeedback(
  read: DispatchRead,
  sources: DispatchFeedbackSources
): Promise<DispatchFeedback[]> {
  const [answers, agreements, reviews, dismissed] = await Promise.all([
    readOffsetRows(read, "/api/v1/me/answers"),
    readOffsetRows(read, "/api/v1/me/agreements"),
    readOffsetRows(read, "/api/v1/me/reviews"),
    readDismissedRows(read),
  ]);
  const answerFeedback = await readAnswerFeedback(read, answers, agreements, sources);
  const reviewFeedback = new Map<string, DispatchDirectReview>();
  for (const row of reviews) {
    if (row.kind !== "person" || row.ask_id !== null) continue;
    const reviewId = text(row.id, "review id");
    reviewFeedback.set(reviewId, {
      ...actorStamp(text(row.created_at, "review time"), row.actor, sources, {
        sourceId: reviewId,
      }),
      kind: "direct_review",
      reviewId,
      artifactId: text(row.artifact_id, "review artifact_id"),
      version: integer(row.version, "review version"),
      state: text(row.state, "review state"),
      reason: row.reason === null ? null : text(row.reason, "review reason"),
      ref: text(row.ref, "review ref"),
    });
  }
  const dismissals = new Map<string, DispatchDismissal>();
  for (const row of dismissed) {
    const threadId = text(row.thread_id, "dismissed thread id");
    const threadKind = text(row.kind, "dismissed thread kind");
    const dismissal = row.dismissal == null ? null : object(row.dismissal, "dismissal");
    const act = readAct(dismissal?.act);
    const eventId =
      dismissal === null ? undefined : integer(dismissal.event_id, "dismissal event ID");
    dismissals.set(`${threadKind}/${threadId}`, {
      kind: "dismissal",
      threadId,
      threadKind,
      ref: text(row.ref, "dismissed thread ref"),
      at: text(row.dismissed_at, "dismissal time"),
      actor:
        eventId === undefined ? "other" : feedbackActor(sources.owner, act, sources, { eventId }),
      act,
      ...(eventId === undefined ? {} : { dismissalEventId: eventId }),
    });
  }
  return newestFirst([...answerFeedback, ...reviewFeedback.values(), ...dismissals.values()]);
}

function newestFirst<Row extends DispatchFeedback>(feedback: readonly Row[]): Row[] {
  const timed = feedback.map((row) => ({
    row,
    time: instant(row.at, `${row.kind} time`),
  }));
  timed.sort((left, right) => right.time.localeCompare(left.time));
  return timed.map(({ row }) => row);
}
