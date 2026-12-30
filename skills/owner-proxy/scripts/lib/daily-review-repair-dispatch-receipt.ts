import { isDeepStrictEqual } from "node:util";
import { type RepairContext, sameLogin, text, time } from "./daily-review-repair-contract.ts";
import {
  dispatchAnswerDecision,
  dispatchAnswerEventLink,
  findIssueAnswerEvent,
  isDispatchEventId,
} from "./dispatch-answer-receipt.ts";
import { asObject, field } from "./json.ts";

export async function dispatchRepairReceipt(
  { original, config, delivery }: RepairContext,
  ask: Record<string, unknown>,
  previous: Record<string, unknown>,
  answer: Record<string, unknown>,
  session: string,
  tokenId: string
) {
  const { at } = answer;
  const issue = ask.issue_key;
  if (!text(issue) || !time(at)) return;
  const owner = config.owner.email;
  const senderMatches = (act: unknown) =>
    field(act, "session") === session && field(act, "token_id") === tokenId;
  const lowerId = isDispatchEventId(original.source_event_id)
    ? original.source_event_id
    : isDispatchEventId(ask.opened_event_id)
      ? ask.opened_event_id
      : undefined;
  const eventId = await findIssueAnswerEvent(
    issue,
    (path) => delivery.request({ source: "dispatch", path }),
    (event) => {
      const actor = asObject(event.actor);
      const payload = asObject(event.payload);
      const eventAnswer = asObject(payload?.answer);
      return (
        event.project === original.project &&
        actor?.kind === "user" &&
        actor.proven === true &&
        sameLogin(actor.id, owner) &&
        senderMatches(actor.act) &&
        payload?.id === ask.id &&
        payload?.kind === ask.kind &&
        payload?.state === "answered" &&
        payload.restored !== true &&
        field(payload.previous_answer, "at") === previous.at &&
        eventAnswer?.at === at &&
        sameLogin(eventAnswer.user, owner) &&
        senderMatches(eventAnswer.act) &&
        isDeepStrictEqual(eventAnswer.selected, answer.selected) &&
        eventAnswer.text === answer.text
      );
    },
    lowerId
  );
  if (eventId === undefined) return;
  const kind = ask.kind === "question" ? "questions" : "approvals";
  const link = dispatchAnswerEventLink(original.item, kind, eventId);
  if (!link) return;
  return {
    id: text(answer.id) ? answer.id : `${ask.id}:${at}`,
    at,
    link,
    source_event_id: eventId,
    decision: dispatchAnswerDecision(answer),
  };
}
