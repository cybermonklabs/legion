import { messageKey } from "@legion/pi-shared/context-request";
import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { messageTag } from "@legion/pi-shared/injected-user-turns";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { storedFacts } from "@legion/pi-shared/read-once";

/**
 * Which of the people's targeted Dispatch messages (a Send, an Aside, a BTW, a direct message,
 * one sent to the session or to a role it holds, a broadcast copy, a person's command) a session
 * took, as its own durable record proves it, for the list of what people wrote that every model
 * request carries (`withSessionAnswers`, through `sessionAnswersAfterTakes`): the list holds such
 * a message only once the session took it, and never in a request that carries it as new input.
 * The rule goes by the message's Dispatch id, never by its words.
 *
 * The record is the session's entries (`sessionManager.getEntries`), on every branch of its tree:
 *
 * - a user or custom message the host wrote with a tag, which names the Dispatch message a typed
 *   turn (`pi.sendUserInput`) delivered;
 * - a custom message whose `details.dispatchMessageId` names an inbound Dispatch delivery;
 *   local command-report copies can be written before the final reply posts, so they prove no take;
 * - a take entry (`MESSAGE_TAKEN_ENTRY`) for a take whose conversation message names no Dispatch
 *   message: a `pi.sendUserMessage` turn, found by its text as the host wrote it, with that
 *   message's key; a BTW the session answered; a command whose final reply names no outcome; and
 *   a `/` command the host ran that printed nothing, so posted no reply.
 *
 * Only a message the host wrote, a reply Dispatch took, or a command the host ran counts: a
 * handled attempt (`HANDLED_ATTEMPT_ENTRY`), a claim, or a frame received is no take, since the
 * host can drop what it was handed. So a message an older build delivered is listed when its card
 * or its typed turn is in the session file, and left out when only its handled attempt is.
 */

/** The custom type of the session entry (`pi.appendEntry`) that records a take whose conversation
 *  message names no Dispatch message (`MessageTaken`). An incompatible shape takes a new custom
 *  type. */
export const MESSAGE_TAKEN_ENTRY = "envoy-dispatch-message-taken";

/** One take, as the session records it: `session_id`, the Dispatch session the message was
 *  delivered to, whose list holds it (a fork copies its parent's entries, and those are no take of
 *  the fork's); `message_id`, the Dispatch message; and `message_key`, the `messageKey` of the
 *  `pi.sendUserMessage` turn that took it, so a request that carries that turn as new input is
 *  known as one, in this process or in one that resumed the session. */
export interface MessageTaken {
  readonly session_id: string;
  readonly message_id: string;
  readonly message_key?: string;
}

/** What a session's entries prove it took (`sessionTakes`). */
export interface SessionTakes {
  /** The Dispatch messages the session took. */
  readonly taken: ReadonlySet<string>;
  /** The Dispatch messages recorded under each `pi.sendUserMessage` turn's `messageKey`.
   *  Multiple takes can share a host timestamp; none may be forgotten as new input. */
  readonly byMessage: ReadonlyMap<string, ReadonlySet<string>>;
}

/** No take: what a session whose entries cannot be read proves. */
export const NO_TAKES: SessionTakes = { taken: new Set(), byMessage: new Map() };

/** The record of a take (`MESSAGE_TAKEN_ENTRY`'s data) of Dispatch message `messageId` by
 *  `session`, with the key of `message` when a conversation message that names no Dispatch message
 *  took it. */
export function messageTaken(session: string, messageId: string, message?: unknown): MessageTaken {
  return {
    session_id: session,
    message_id: messageId,
    ...(message === undefined ? {} : { message_key: messageKey(message) }),
  };
}

function isMessageTaken(data: unknown): data is MessageTaken {
  return (
    typeof data === "object" &&
    data !== null &&
    "session_id" in data &&
    typeof data.session_id === "string" &&
    "message_id" in data &&
    typeof data.message_id === "string" &&
    (!("message_key" in data) ||
      data.message_key === undefined ||
      typeof data.message_key === "string")
  );
}

/** The Dispatch message a card's `details` name (`DispatchMessageCardDetails`). */
function cardMessage(details: unknown): string | undefined {
  return typeof details === "object" &&
    details !== null &&
    "dispatchMessageId" in details &&
    typeof details.dispatchMessageId === "string"
    ? details.dispatchMessageId
    : undefined;
}

/** The Dispatch message a conversation message names: a user or custom message's tag, else a
 *  custom message's card details. */
function namedMessage(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null || !("role" in message)) return undefined;
  if (message.role !== "user" && message.role !== "custom") return undefined;
  return (
    messageTag(message) ??
    (message.role === "custom" && "details" in message ? cardMessage(message.details) : undefined)
  );
}

/** The message of `entry` when it is a user or custom message, the only kinds that name a Dispatch
 *  message: a `custom_message` entry is its own message. It reads only the entry's type and the
 *  message's role, which Oh My Pi keeps in memory for an older entry. */
function writtenCandidate(entry: unknown): object | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type === "custom_message") return entry;
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const message = entry.message;
  if (typeof message !== "object" || message === null || !("role" in message)) return undefined;
  return message.role === "user" || message.role === "custom" ? message : undefined;
}

/** Read only written conversation messages. A local command-report card names its command for
 *  display, but can precede its final reply POST; it supplies only a new-input identity, not a
 *  take. The server's explicit final outcome or a post-reply take entry supplies that proof.
 *  `message` is what `writtenCandidate` gives: a user or custom message, or a `custom_message`
 *  entry. Its tag and details come from `storedFacts`, which reads each once per process. */
function writtenMessageOf(message: object): string | undefined {
  const { details, tag } = storedFacts(message);
  if (tag !== undefined) return tag;
  if (details?.localNotice === LOCAL_ENVOY_NOTICE.localNotice) return undefined;
  return cardMessage(details);
}

/** The Dispatch message `entry` names as a message the host wrote. */
function writtenMessage(entry: unknown): string | undefined {
  const message = writtenCandidate(entry);
  return message === undefined ? undefined : writtenMessageOf(message);
}

/** The Dispatch messages the host wrote, of each entry that names one (`writtenMessage`), walked
 *  once as the session's entries grow. */
const writtenMessages = grownWalk(writtenMessage);

/** The take records the session's entries hold, walked once as they grow. */
const takeRecords = grownWalk((entry) => {
  const data = customData(entry, MESSAGE_TAKEN_ENTRY);
  return isMessageTaken(data) ? data : undefined;
});

/** Walks what the session's entries gained into the walks `sessionTakes` reads, a slice of the
 *  event loop at a time (`GrownFold.advance`), so that a request's `sessionTakes` reads nothing back
 *  from the session store in one block: the first request of a process that resumed a long session
 *  would otherwise read every card's details and every user turn's tag at once. */
export async function readTakesAhead(entries: readonly unknown[]): Promise<void> {
  await writtenMessages.advance(entries);
  await takeRecords.advance(entries);
}

/** What `entries`, a session's every entry, prove `session` took: each Dispatch message a message
 *  the host wrote names, and each take entry (`MESSAGE_TAKEN_ENTRY`) recorded for `session`. */
export function sessionTakes(entries: readonly unknown[], session: string): SessionTakes {
  const taken = new Set<string>(writtenMessages(entries));
  const byMessage = new Map<string, Set<string>>();
  for (const data of takeRecords(entries)) {
    if (data.session_id !== session) continue;
    taken.add(data.message_id);
    if (data.message_key !== undefined) {
      const ids = byMessage.get(data.message_key) ?? new Set<string>();
      ids.add(data.message_id);
      byMessage.set(data.message_key, ids);
    }
  }
  return { taken, byMessage };
}

/** The Dispatch messages the take entries (`MESSAGE_TAKEN_ENTRY`) among `entries` name, whichever
 *  session each was recorded for. An entry names no attempt, but no path records a take of an
 *  attempt a Stop withdrew, so each message named here reached the session by an attempt no Stop
 *  withdrew (`stopWithdrawn`). */
export function takeEntryMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return new Set(takeRecords(entries).map((data) => data.message_id));
}

/** The Dispatch messages a request carrying `messages` holds as its new input, the messages after
 *  its last reply (`role: "assistant"`), or all of them when it has none: each one such a message
 *  names (a typed turn's tag, a card's details), and each one `takes` records a
 *  `pi.sendUserMessage` turn among them took. A `task` subagent's request holds none of its
 *  parent's conversation, so a message its parent took is no new input there. */
export function newInputMessages(
  messages: readonly unknown[],
  takes: SessionTakes
): ReadonlySet<string> {
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  const ids = new Set<string>();
  for (const message of messages.slice(reply + 1)) {
    const id = namedMessage(message);
    if (id !== undefined) ids.add(id);
    for (const recorded of takes.byMessage.get(messageKey(message)) ?? []) ids.add(recorded);
  }
  return ids;
}
