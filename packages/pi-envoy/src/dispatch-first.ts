import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import { leadingText, userTextMessage } from "@legion/pi-shared/context-request";
import { customEntries } from "@legion/pi-shared/custom-entry";

/**
 * The custom type of the session entry (`pi.appendEntry`) that records the dispatch-first message
 * the session sent (`DispatchFirstSent`). The copy of this extension that inserts the skill where
 * the branch records none since its latest cut writes one, and every later request of the session
 * up to the next cut, in this process or in one that resumed the session, inserts the recorded
 * text and not the text its own process loaded (`withDispatchFirst`). Oh My Pi builds no context
 * message from a `custom` entry, so the model reads the text only as a request carries it. A
 * change to the data's shape takes a new custom type: a reader passes over an entry it cannot
 * read.
 */
export const DISPATCH_FIRST_SENT_ENTRY = "envoy-dispatch-first-sent";

/** The dispatch-first message a request sent, as the session records it
 *  (`DISPATCH_FIRST_SENT_ENTRY`'s data): the exact text of its one text block. */
export interface DispatchFirstSent {
  readonly text: string;
}

/**
 * The custom type of the hidden message that gives the model a dispatch-first skill text other
 * than the one the session sent (`dispatchFirstChange`). Its `details` are a `DispatchFirstSent`
 * that holds the text it gives. Oh My Pi keeps a custom message in the session file and in every
 * later request at the place it went, so the message goes once.
 */
export const DISPATCH_FIRST_CHANGED_MESSAGE = "envoy-dispatch-first-changed";

/** Whether `data` reads as a `DispatchFirstSent`. */
function isDispatchFirstSent(data: unknown): data is DispatchFirstSent {
  return (
    typeof data === "object" && data !== null && "text" in data && typeof data.text === "string"
  );
}

/**
 * What the branch `entries` record of the skill since their latest cut: `sent`, the text of the
 * first dispatch-first message the session sent (`DISPATCH_FIRST_SENT_ENTRY`), and `given`, the
 * text of the newest message that gave the model a changed text (`DISPATCH_FIRST_CHANGED_MESSAGE`).
 * A cut is a compaction, or the reset boundary of Oh My Pi's context notes: the conversation starts
 * again after each, and Oh My Pi's own record of the system prompt it sent
 * (`AppendOnlySystemPrompt`, `session/append-only-system-prompt.ts` at the pin) starts again at
 * each of them too.
 */
function recorded(entries: readonly unknown[]): {
  readonly sent: string | undefined;
  readonly given: string | undefined;
} {
  const cut = entries.findLastIndex(
    (entry) =>
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      (entry.type === "compaction" || entry.type === "reset_boundary")
  );
  const since = entries.slice(cut + 1);
  let given: string | undefined;
  for (const entry of since) {
    if (
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "custom_message" &&
      "customType" in entry &&
      entry.customType === DISPATCH_FIRST_CHANGED_MESSAGE &&
      "details" in entry &&
      isDispatchFirstSent(entry.details)
    ) {
      given = entry.details.text;
    }
  }
  return {
    sent: customEntries(since, DISPATCH_FIRST_SENT_ENTRY).find(isDispatchFirstSent)?.text,
    given,
  };
}

/** What `withDispatchFirst` needs to know of the session. */
export interface DispatchFirstRequest {
  /** The session's branch entries (`sessionManager.getBranch`). */
  readonly entries: readonly unknown[];
  /** The skill's context as this process loaded it (`readDispatchFirstContext`), or undefined when
   *  this process has Dispatch off. */
  readonly loaded: string | undefined;
  /** Records in the session the text a request inserts where the branch records none since its
   *  latest cut (`DISPATCH_FIRST_SENT_ENTRY`). */
  readonly record: (sent: DispatchFirstSent) => void;
}

/**
 * The messages one provider request carries, with the dispatch-first skill as a user message
 * right after any leading compaction summaries; undefined when the request carries no skill, or
 * when the message already there is the skill as this function inserts it (another copy of this
 * extension inserted it first). Only that one position is checked: every copy inserts there, and
 * anything else that quotes the marker (a tool result that read this module, a delivered message,
 * the model's own reply) is conversation, which must not switch the skill off. Oh My Pi hands a
 * `context` handler a copy made for that one request and stores nothing it returns, so the insert
 * is made on every request.
 *
 * The text is the one the session first sent since the branch's latest cut, which the branch
 * records (`DISPATCH_FIRST_SENT_ENTRY`), so the bytes of every request up to and through the skill
 * repeat exactly, also after a relaunch onto a plugin build that loaded another text, or one with
 * Dispatch off. When the branch records no text since its latest cut, the request carries the
 * text this process loaded and records it, and carries no skill when this process has Dispatch
 * off. So the text the session sends changes only at a cut, where the request changes anyway.
 */
export function withDispatchFirst(
  messages: readonly unknown[],
  request: DispatchFirstRequest
): unknown[] | undefined {
  let index = 0;
  for (const message of messages) {
    const summary =
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "compactionSummary";
    if (!summary) break;
    index += 1;
  }
  if (leadingText(messages[index], "user")?.startsWith(DISPATCH_FIRST_MARKER) === true) {
    return undefined;
  }
  const { sent } = recorded(request.entries);
  const text = sent ?? request.loaded;
  if (text === undefined) return undefined;
  if (sent === undefined) request.record({ text });
  return [...messages.slice(0, index), userTextMessage(text), ...messages.slice(index)];
}

/**
 * The hidden message that gives the model `loaded`, the skill's context as this process loaded it,
 * when the branch `entries` show the session reading another text since their latest cut: the
 * newest text such a message gave, or else the text the session sent. It says that the skill
 * changed and that its text replaces every earlier one, as Oh My Pi's notice of a changed system
 * prompt section says that its text replaces the section of the same heading. Undefined when the
 * session reads `loaded` already, or has sent no skill since the latest cut, so that its next
 * request inserts `loaded` itself.
 */
export function dispatchFirstChange(
  entries: readonly unknown[],
  loaded: string
):
  | {
      readonly customType: string;
      readonly content: string;
      readonly display: boolean;
      readonly details: { readonly text: string };
    }
  | undefined {
  const { sent, given } = recorded(entries);
  const reads = given ?? sent;
  if (reads === undefined || reads === loaded) return undefined;
  return {
    customType: DISPATCH_FIRST_CHANGED_MESSAGE,
    content: [
      '<system-notice id="dispatch-first-skill">',
      "The dispatch-first skill changed.",
      "The text below replaces every earlier text of the dispatch-first skill in this conversation.",
      loaded,
      "</system-notice>",
    ].join("\n"),
    display: false,
    details: { text: loaded },
  };
}
