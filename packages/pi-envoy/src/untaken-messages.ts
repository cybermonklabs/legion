import { messageKey } from "@legion/pi-shared/context-request";
import { customData } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { messageTag } from "@legion/pi-shared/injected-user-turns";
import { LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import { storedFacts } from "@legion/pi-shared/read-once";

export const MESSAGE_TAKEN_ENTRY = "envoy-dispatch-message-taken";

export interface MessageTaken {
  readonly session_id: string;
  readonly message_id: string;
  readonly message_key?: string;
}

export interface SessionTakes {
  readonly taken: ReadonlySet<string>;
  readonly byMessage: ReadonlyMap<string, ReadonlySet<string>>;
}

export const NO_TAKES: SessionTakes = { taken: new Set(), byMessage: new Map() };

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

function cardMessage(details: unknown): string | undefined {
  return typeof details === "object" &&
    details !== null &&
    "dispatchMessageId" in details &&
    typeof details.dispatchMessageId === "string"
    ? details.dispatchMessageId
    : undefined;
}

function namedMessage(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null || !("role" in message)) return undefined;
  if (message.role !== "user" && message.role !== "custom") return undefined;
  return (
    messageTag(message) ??
    (message.role === "custom" && "details" in message ? cardMessage(message.details) : undefined)
  );
}

function writtenCandidate(entry: unknown): object | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type === "custom_message") return entry;
  if (entry.type !== "message" || !("message" in entry)) return undefined;
  const message = entry.message;
  if (typeof message !== "object" || message === null || !("role" in message)) return undefined;
  return message.role === "user" || message.role === "custom" ? message : undefined;
}

function writtenMessageOf(message: object): string | undefined {
  const { details, tag } = storedFacts(message);
  if (tag !== undefined) return tag;
  if (details?.localNotice === LOCAL_ENVOY_NOTICE.localNotice) return undefined;
  return cardMessage(details);
}

function writtenMessage(entry: unknown): string | undefined {
  const message = writtenCandidate(entry);
  return message === undefined ? undefined : writtenMessageOf(message);
}

const writtenMessages = grownWalk(writtenMessage);

const takeRecords = grownWalk((entry) => {
  const data = customData(entry, MESSAGE_TAKEN_ENTRY);
  return isMessageTaken(data) ? data : undefined;
});

export async function readTakesAhead(entries: readonly unknown[]): Promise<void> {
  await writtenMessages.advance(entries);
  await takeRecords.advance(entries);
}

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

export function takeEntryMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return new Set(takeRecords(entries).map((data) => data.message_id));
}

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
