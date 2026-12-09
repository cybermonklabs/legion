import type { DeliveryClaim } from "@legion/envoy-client/delivery";
import { SESSION_ANSWERS_WINDOW_MS } from "@legion/envoy-client/session-answers";
import { messageKey } from "./context-message";

/**
 * Which of the people's Dispatch messages delivered to a session (a Send, an Aside, a direct
 * message) the session has taken into its conversation, for the list of what people wrote that
 * every model request carries (`withSessionAnswers`): a message the host still holds unwritten
 * would read there as something the session already has, and one the request carries as its new
 * input would read twice. The rule goes by the message's Dispatch id and by this record of the
 * take, never by the message's words.
 *
 * A message is recorded waiting from the claim of its frame (`awaitingTake`) until the host is
 * done with the frame, as the claim settles. The message that took it (`messageWritten`) keeps
 * it out of a request while that message is among the request's new input (`untakenMessages`).
 */

/** One delivery of a person's message: `since`, when the frame was claimed (epoch ms);
 *  `settled`, whether the host is done with the frame; `written`, the `messageKey` of the
 *  conversation message that took it, when the host wrote one. */
interface Take {
  readonly since: number;
  settled: boolean;
  written?: string;
}

/**
 * The deliveries recorded, by Dispatch session id and then Dispatch message id, in the order they
 * were claimed. It lives on `globalThis` under a registered symbol, as the stores of
 * `session-answers-context.ts` do, because Oh My Pi loads each copy of this extension as a module
 * of its own, and a `task` subagent's copy reads its parent's list. A change to its shape takes a
 * new key (`.v2`).
 */
const TAKES_KEY: unique symbol = Symbol.for("legion.pi-envoy.untaken-messages.v1");
const takesGlobal = globalThis as typeof globalThis & {
  [TAKES_KEY]?: Map<string, Map<string, Take>>;
};
const takes = takesGlobal[TAKES_KEY] ?? new Map<string, Map<string, Take>>();
takesGlobal[TAKES_KEY] = takes;

/**
 * The most settled deliveries with a written message one session keeps. Such a delivery counts
 * only while the message that took it is among a request's new input, the messages after the
 * session's last reply, which hold far fewer of the people's messages than this. Past the bound
 * the oldest goes first, and its message is listed as taken.
 */
const WRITTEN_LIMIT = 32;

const NONE: ReadonlySet<string> = new Set();

/** Drops every delivery claimed before the list's window (`SESSION_ANSWERS_WINDOW_MS`), which
 *  the list never shows, and every session left with none. */
function pruneWindow(now: number): void {
  const start = now - SESSION_ANSWERS_WINDOW_MS;
  for (const [session, messages] of takes) {
    for (const [messageId, take] of messages) {
      if (take.since < start) messages.delete(messageId);
    }
    if (messages.size === 0) takes.delete(session);
  }
}

/** Drops the oldest of `messages`' settled deliveries with a written message past
 *  `WRITTEN_LIMIT`. */
function boundWritten(messages: Map<string, Take>): void {
  let written = 0;
  for (const take of messages.values()) {
    if (take.settled && take.written !== undefined) written += 1;
  }
  for (const [messageId, take] of messages) {
    if (written <= WRITTEN_LIMIT) return;
    if (take.settled && take.written !== undefined) {
      messages.delete(messageId);
      written -= 1;
    }
  }
}

/**
 * Records the person's message `messageId`, delivered to `session`, as waiting to be taken from
 * `now`, in place of any earlier delivery of it, and gives the claim the delivery goes on under:
 * `claim`, whose `settle` first marks this delivery taken, and whose `release` leaves the message
 * waiting, since the host dropped the frame unwritten and only a redelivery, claimed again, can
 * bring it. Each call reaches `claim` as made, so its own rules hold; the record follows the
 * first of the two, and only the delivery this call recorded, so a late settle of an earlier
 * delivery marks no redelivery taken. A delivery settled with no message written for it is
 * dropped at once: nothing of the conversation holds it back.
 */
export function awaitingTake(
  session: string,
  messageId: string,
  claim: DeliveryClaim,
  now = Date.now()
): DeliveryClaim {
  pruneWindow(now);
  const messages = takes.get(session) ?? new Map<string, Take>();
  takes.set(session, messages);
  const take: Take = { since: now, settled: false };
  messages.delete(messageId);
  messages.set(messageId, take);
  let decided = false;
  return {
    settle: () => {
      if (!decided) {
        decided = true;
        const current = takes.get(session);
        if (current?.get(messageId) === take) {
          take.settled = true;
          if (take.written === undefined) current.delete(messageId);
          else boundWritten(current);
          if (current.size === 0) takes.delete(session);
        }
      }
      claim.settle();
    },
    release: () => {
      decided = true;
      claim.release();
    },
  };
}

/** Records that the host wrote `message` for the person's message `messageId` delivered to
 *  `session`: the card that shows it, or the person's own turn. The host tells it before the
 *  frame's claim settles. */
export function messageWritten(session: string, messageId: string, message: unknown): void {
  const take = takes.get(session)?.get(messageId);
  if (take !== undefined) take.written = messageKey(message);
}

/**
 * The Dispatch ids of the people's messages delivered to `session` that a request carrying
 * `messages` leaves out of its list: each one the host is not done with, and each one whose
 * written message is among the request's new input, the messages after its last reply (`role:
 * "assistant"`), or all of them when it has none. A `task` subagent's request holds none of its
 * parent's conversation, so a message its parent took is listed there once settled. Drops every
 * delivery older than the list's window first.
 */
export function untakenMessages(
  session: string,
  messages: readonly unknown[],
  now = Date.now()
): ReadonlySet<string> {
  pruneWindow(now);
  const recorded = takes.get(session);
  if (recorded === undefined) return NONE;
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  const input = new Set(messages.slice(reply + 1).map(messageKey));
  const untaken = new Set<string>();
  for (const [messageId, take] of recorded) {
    if (!take.settled || (take.written !== undefined && input.has(take.written))) {
      untaken.add(messageId);
    }
  }
  return untaken;
}
