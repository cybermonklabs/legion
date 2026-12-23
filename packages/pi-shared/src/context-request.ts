/**
 * How a `context` handler reads the provider request the host hands it: which messages the host
 * wrote, where the request ends on the session's branch, and whether it is a main-loop request at
 * all. pi-envoy's people's answers (`withSessionAnswers`) and dispatch-first context, and the re-read
 * of pi-legion's controller (`src/controller-open-records.ts`), each add messages to a request and
 * read it this one way.
 */

import { grownFold } from "./grown-fold";
import { readOnce } from "./read-once";

/** The first line of Oh My Pi's side-turn notice (`side-channel-no-tools.md`): the `developer`
 *  message `AgentSession.runEphemeralTurn` puts after the conversation, before the side prompt. */
export const SIDE_TURN_NOTICE = "Ephemeral side-channel turn; reuses current conversation context.";

/** How Oh My Pi's handoff prompt (`handoff-document.md`) begins. */
export const HANDOFF_PROMPT =
  "<critical>\nWrite a handoff document for another instance of yourself.";

/** The text of `message`'s first content block when `message` has `role` and that block has text:
 *  where `withDispatchFirst` and `withSessionAnswers` each look for a copy of their own, and how
 *  `withSessionAnswers` reads the host's own prompts. */
export function leadingText(message: unknown, role: string): string | undefined {
  if (
    typeof message !== "object" ||
    message === null ||
    !("role" in message) ||
    message.role !== role ||
    !("content" in message) ||
    !Array.isArray(message.content)
  ) {
    return undefined;
  }
  const [first]: unknown[] = message.content;
  if (
    typeof first === "object" &&
    first !== null &&
    "text" in first &&
    typeof first.text === "string"
  ) {
    return first.text;
  }
  return undefined;
}

/** A user message of one text block for `first` and one for each of `rest`, in order, stamped 0,
 *  as `withDispatchFirst` adds its skill (one block) and `withSessionAnswers` adds or rebuilds an
 *  answers message: a list and the sentence saying it replaces every earlier one, or the failure
 *  line alone. A message carries at least one block. */
export function userTextMessage(first: string, ...rest: readonly string[]): unknown {
  return {
    role: "user",
    content: [first, ...rest].map((text) => ({ type: "text", text })),
    timestamp: 0,
  };
}

/** Whether `message` is one a `context` handler added for one request alone: stamped 0, as
 *  `userTextMessage` stamps it, which no branch entry holds. */
export function isPerRequestMessage(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "timestamp" in message &&
    message.timestamp === 0
  );
}

/** The text of `message` when the host wrote it (`attribution: "agent"`) with `role`. */
export function hostText(message: unknown, role: string): string | undefined {
  return typeof message === "object" &&
    message !== null &&
    "attribution" in message &&
    message.attribution === "agent"
    ? leadingText(message, role)
    : undefined;
}

/** A context message as matching reads it: its role and timestamp, and a tool result's call id,
 *  since the tool results of one round can share a timestamp. `withSessionAnswers` finds by it
 *  the message each answers message sent follows, and pi-envoy's `newInputMessages` the
 *  `pi.sendUserMessage` turn a recorded take names (`MessageTaken.message_key`). */
export function messageKey(message: unknown): string {
  if (typeof message !== "object" || message === null) return "";
  const role = "role" in message ? String(message.role) : "";
  const timestamp = "timestamp" in message ? String(message.timestamp) : "";
  const call = "toolCallId" in message ? `#${String(message.toolCallId)}` : "";
  return `${role}@${timestamp}${call}`;
}

/**
 * Where a side turn's own messages start: the index of its notice. Oh My Pi's `runEphemeralTurn`
 * (a Dispatch BTW, the stop-time self-check, `/btw`, the idle recap) converts
 * `[...conversation, notice, ...history, prompt]`, where the notice is a host `developer` message,
 * the history `/btw`'s earlier questions, answers and image descriptions, and the prompt a host
 * user message. Request-local messages other handlers add do not hide that boundary. A tool
 * result or any other conversation role still ends the backward scan.
 * Undefined when the request is no side turn.
 */
export function sideTurnStart(messages: readonly unknown[]): number | undefined {
  let prompt = messages.length - 1;
  while (prompt >= 0 && isPerRequestMessage(messages[prompt])) prompt -= 1;
  if (hostText(messages[prompt], "user") === undefined) return undefined;
  for (let index = prompt - 1; index >= 0; index -= 1) {
    const message = messages[index];
    const role =
      typeof message === "object" && message !== null && "role" in message
        ? message.role
        : undefined;
    if (hostText(message, "developer")?.includes(SIDE_TURN_NOTICE) === true) return index;
    if (
      role === "user" ||
      role === "assistant" ||
      isPerRequestMessage(message) ||
      (role === "custom" &&
        typeof message === "object" &&
        message !== null &&
        "customType" in message &&
        message.customType === "image-attachment-description")
    ) {
      continue;
    }
    return undefined;
  }
  return undefined;
}

/** Whether the request is a side turn (`sideTurnStart`). */
export function isSideTurn(messages: readonly unknown[]): boolean {
  return sideTurnStart(messages) !== undefined;
}

/** Whether the request ends with Oh My Pi's handoff prompt, whose last message must stay that
 *  prompt. */
export function isHandoffPrompt(messages: readonly unknown[]): boolean {
  return hostText(messages.at(-1), "user")?.startsWith(HANDOFF_PROMPT) === true;
}

/**
 * The context message a branch entry becomes, as far as matching reads it, or undefined for an
 * entry that becomes none. Oh My Pi builds a compaction's messages from the branch with
 * `getMessageFromEntry` (`packages/agent/src/compaction/messages.ts:313-331` at the pinned tag;
 * 18.12.2's bundle named it `MI`, and the two constructors `yu` and `hm`):
 *   if (entry.type === "message") return entry.message;
 *   if (entry.type === "custom_message") return createCustomMessage(entry.customType, entry.content,
 *     entry.display, entry.details, entry.timestamp, entry.attribution);
 *   if (entry.type === "branch_summary") return createBranchSummaryMessage(entry.summary,
 *     entry.fromId, entry.timestamp);
 * where `createCustomMessage` returns `{role: "custom", ..., timestamp: new Date(timestamp).getTime()}`
 * and `createBranchSummaryMessage` `{role: "branchSummary", ..., timestamp: new Date(timestamp).getTime()}`.
 * A `compaction` entry becomes no message there: the earlier summary heads the conversion, so no cut
 * ends on it.
 */
function entryMessage(entry: unknown):
  | {
      readonly role?: unknown;
      readonly timestamp?: unknown;
      readonly stopReason?: unknown;
      readonly content?: unknown;
      readonly toolCallId?: unknown;
    }
  | undefined {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return undefined;
  if (entry.type === "message") {
    return "message" in entry && typeof entry.message === "object" && entry.message !== null
      ? entry.message
      : undefined;
  }
  const role =
    entry.type === "custom_message"
      ? "custom"
      : entry.type === "branch_summary"
        ? "branchSummary"
        : undefined;
  if (role === undefined) return undefined;
  const timestamp =
    "timestamp" in entry && typeof entry.timestamp === "string"
      ? new Date(entry.timestamp).getTime()
      : undefined;
  return { role, timestamp };
}

/** Where a request ends on the session's branch: at a message with a later one after it, at the
 *  branch's last message (`tip`, the id of the branch's last entry that becomes a message), or at
 *  a message the branch does not hold. */
export type BranchPosition =
  | { readonly at: "before" }
  | { readonly at: "last"; readonly tip: string }
  | { readonly at: "absent" };

/** The tool call ids of `message` when it is an assistant reply that failed or was aborted. Its
 *  role and stop reason stay in memory on an older entry; its content is read once per reply. */
function failedCalls(message: {
  readonly role?: unknown;
  readonly stopReason?: unknown;
  readonly content?: unknown;
}): string[] {
  if (
    message.role !== "assistant" ||
    (message.stopReason !== "error" && message.stopReason !== "aborted")
  ) {
    return [];
  }
  return replyCallsOnce(message) ?? [];
}

const replyCallsOnce = readOnce((message: object) => {
  const content = "content" in message ? message.content : undefined;
  return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
    typeof block === "object" &&
    block !== null &&
    "type" in block &&
    block.type === "toolCall" &&
    "id" in block
      ? [String(block.id)]
      : []
  );
});

/** What `branchPosition` folds a session's branch into, as it grows (`grownFold`): the place each
 *  message last stands at, by role and then timestamp; the place of the last message that counts
 *  as later; the tool calls of the failed replies so far, whose results do not count, since a
 *  result follows the reply that made its call; and the id of the last entry that is a message. */
interface Positions {
  readonly places: Map<unknown, Map<unknown, number>>;
  readonly dropped: Set<string>;
  walked: number;
  counted: number;
  tip: string | undefined;
}

const positions = grownFold<Positions>(
  () => ({ places: new Map(), dropped: new Set(), walked: 0, counted: -1, tip: undefined }),
  (state, entry) => {
    const index = state.walked;
    state.walked += 1;
    const message = entryMessage(entry);
    if (message === undefined) return;
    state.tip =
      typeof entry === "object" && entry !== null && "id" in entry ? String(entry.id) : "";
    let byTime = state.places.get(message.role);
    if (byTime === undefined) {
      byTime = new Map();
      state.places.set(message.role, byTime);
    }
    byTime.set(message.timestamp, index);
    for (const call of failedCalls(message)) state.dropped.add(call);
    const failed =
      (message.role === "assistant" &&
        (message.stopReason === "error" || message.stopReason === "aborted")) ||
      (message.role === "toolResult" && state.dropped.has(String(message.toolCallId)));
    if (!failed) state.counted = index;
  }
);

/** Folds what `entries`, a session's branch, gained into the walk the next `branchPosition` over
 *  it takes up, a slice of the event loop at a time (`GrownFold.advance`). */
export function readPositionAhead(entries: readonly unknown[]): Promise<void> {
  return positions.advance(entries);
}

/**
 * Where the request's last message sits on the session's branch, matched by role and timestamp at
 * its last place there. Oh My Pi's Anthropic remote compaction (`buildLiveProviderContext`)
 * converts the conversation up to its cut alone, counts the result, and keeps that many messages of
 * the whole conversation's conversion: a message added to the first would make it keep one message
 * past the cut. A main-loop request ends at a message not yet written, or at the branch's last. A
 * failed or aborted reply, and the results the host wrote for its tool calls, which a retry drops
 * from the context but not from the branch (`turn-recovery`), do not count as later. The branch is
 * walked once as it grows (`positions`), since a request that ends at a message not yet written
 * would otherwise walk all of it.
 */
export function branchPosition(
  messages: readonly unknown[],
  entries: readonly unknown[]
): BranchPosition {
  const last = messages.at(-1);
  if (typeof last !== "object" || last === null || !("timestamp" in last) || !("role" in last)) {
    return { at: "absent" };
  }
  const { places, counted, tip } = positions(entries);
  const at = Number.isNaN(last.timestamp) ? undefined : places.get(last.role)?.get(last.timestamp);
  if (at === undefined) return { at: "absent" };
  return counted > at ? { at: "before" } : { at: "last", tip: tip ?? "" };
}
