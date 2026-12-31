import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import {
  learningDispatchGet,
  type LearningDispatchCreate,
  learningWriter,
} from "./learning-dispatch-create.ts";
import { reviewAskId } from "./learning-review-ref.ts";

export type ReviewOptions = { label: string; description: string }[];

export type ReviewIntent = {
  parent: string;
  ref: string;
  question: string;
  owner: string;
  session: string;
  options?: ReviewOptions;
};
type ReviewRequest = Omit<ReviewIntent, "session" | "options">;

export function reviewIntent(entry: ProxyEntry): ReviewIntent | undefined {
  if (entry.type !== "principle_target") return;
  const kind = asObject(entry.target)?.kind;
  if (kind !== "file" && kind !== "document") return;
  const { parent, ref, question, owner, session, options } = asObject(entry.review_intent) ?? {};
  if (
    typeof parent !== "string" ||
    !/^\/api\/v1\/(?:issues\/[A-Z][A-Z0-9]*-\d+|artifacts\/[\da-f-]{36})\/asks$/.test(parent) ||
    typeof ref !== "string" ||
    !/^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+|\/artifact\/[\w.-]+|\/spec)$/.test(ref) ||
    typeof question !== "string" ||
    typeof owner !== "string" ||
    typeof session !== "string" ||
    !session
  )
    return;
  const savedOptions = Array.isArray(options)
    ? options.flatMap((option: unknown) => {
        const { label, description } = asObject(option) ?? {};
        return typeof label === "string" && typeof description === "string"
          ? [{ label, description }]
          : [];
      })
    : undefined;
  if (options !== undefined && (!Array.isArray(options) || savedOptions?.length !== options.length))
    throw new Error(`The saved review options for ${ref} are invalid`);
  return { parent, ref, question, owner, session, ...(savedOptions && { options: savedOptions }) };
}

export function sameReviewContainer(first: ReviewRequest, second: ReviewRequest) {
  return first.parent === second.parent && first.ref === second.ref && first.owner === second.owner;
}

export function reviewQuestion(question: string, key: string) {
  const marker = `\n\nOwner proxy review key: ${key}`;
  return question.endsWith(marker) ? question : question.replace(/\r\n?/g, "\n").trimEnd() + marker;
}

export interface ReviewReceipt {
  ref: string;
  eventId: number;
}

export async function findReviewAsk(
  { key }: LearningDispatchCreate,
  intents: readonly ReviewIntent[],
  expected?: { id: string; eventId: number }
): Promise<ReviewReceipt | undefined> {
  const first = intents[0];
  if (!first) return;
  const response = await learningDispatchGet(`${first.parent}?state=all`);
  const asks = asObject(response.body)?.asks ?? response.body;
  if (response.status !== 200 || !Array.isArray(asks))
    throw new Error(`Cannot read prior review asks for ${first.ref}`);
  const root = first.parent.slice(0, -"/asks".length);
  const container = root.split("/").at(-1);
  const scope = root.startsWith("/api/v1/issues/") ? "issue_key" : "artifact_id";
  const matches = new Map<string, ReviewReceipt>();
  for (const value of asks) {
    const ask = asObject(value);
    const eventId = ask?.opened_event_id;
    if (
      ask?.kind !== "question" ||
      ask[scope] !== container ||
      typeof ask.id !== "string" ||
      typeof eventId !== "number" ||
      !Number.isSafeInteger(eventId) ||
      eventId < 1 ||
      (expected && (expected.id !== ask.id || expected.eventId !== eventId)) ||
      ask.asked_of !== first.owner
    )
      continue;
    const ref = `${first.ref}/ask/${ask.id}`;
    const id = reviewAskId(ref);
    if (!id) continue;
    const candidates = intents.filter(
      (intent) =>
        learningWriter(ask.author, intent.session) &&
        (ask.edited_at != null || ask.question === reviewQuestion(intent.question, key))
    );
    if (!candidates.length) continue;
    const opened = await learningDispatchGet(`${root}/events?ids=${eventId}`);
    if (opened.status !== 200 || !Array.isArray(opened.body))
      throw new Error(`Cannot read the opening event of review ask ${id}`);
    const event = opened.body.length === 1 ? asObject(opened.body[0]) : undefined;
    const payload = asObject(event?.payload);
    if (
      event?.id === eventId &&
      event.type === "ask.opened" &&
      event[scope] === container &&
      payload?.id === id &&
      payload.kind === "question" &&
      payload[scope] === container &&
      payload.asked_of === first.owner &&
      payload.restored !== true &&
      candidates.some(
        (intent) =>
          payload.question === reviewQuestion(intent.question, key) &&
          learningWriter(event.actor, intent.session) &&
          learningWriter(payload.author, intent.session)
      )
    )
      matches.set(ref, { ref, eventId });
  }
  if (matches.size > 1)
    throw new Error(`More than one native learning review ask exists for ${first.ref}`);
  return matches.values().next().value;
}
