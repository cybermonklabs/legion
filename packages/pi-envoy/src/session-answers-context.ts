import type { SessionAnswer } from "@legion/contracts";
import {
  decodeSessionAnswerWord,
  hasFinalCommandOutcome,
  isSessionAnswersSnapshot,
  isSessionAnswersText,
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  SESSION_ANSWERS_READ_LINE_PREFIX,
  type SessionAnswersRead,
  type SessionAnswersSnapshot,
  type SessionAnswersTakes,
  sessionAnswersAfterTakes,
  sessionAnswersChanged,
  sessionAnswersFailureLine,
  sessionAnswersPrintedTargeted,
  sessionAnswersReadLineFailure,
  sessionAnswersTextOrFailure,
  sessionAnswersWindow,
  sessionAnswersWithinWindow,
} from "@legion/envoy-client/session-answers";
import type { HistoryFence, HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";
import { leadingText, messageKey, userTextMessage } from "./context-message";
import { customEntries, customEntryData } from "./custom-entries";
import { DROPPED_KEYS_FORMAT, isDroppedKeys, mayHaveDropped, withDropped } from "./dropped-keys";
import { pushRow, rowAt } from "./keyed-rows";
import { withdrawalChange, withdrawnMessages } from "./stop-withdrawn";
import {
  MESSAGE_TAKEN_ENTRY,
  NO_TAKES,
  newInputMessages,
  type SessionTakes,
  sessionTakes,
} from "./untaken-messages";

/** The first line of Oh My Pi's side-turn notice (`side-channel-no-tools.md`): the `developer`
 *  message `AgentSession.runEphemeralTurn` puts after the conversation, before the side prompt. */
const SIDE_TURN_NOTICE = "Ephemeral side-channel turn; reuses current conversation context.";

/** How Oh My Pi's handoff prompt (`handoff-document.md`) begins. */
const HANDOFF_PROMPT = "<critical>\nWrite a handoff document for another instance of yourself.";

/** The requests a copy of this extension already decided the list for: the messages array the
 *  host hands each `context` handler of one request in turn, which a handler that returns nothing
 *  passes on as it is. It lives on `globalThis` under a registered symbol, as the read state of
 *  `@legion/envoy-client/session-answers` does, because Oh My Pi loads each copy of this extension
 *  as a module of its own. Version 2 marks take-filtered decisions: a v1 decision can still hold
 *  an untaken message, so it must go through legacy recovery rather than suppress this handler. */
const DECIDED_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-requests.v2");
const LEGACY_DECIDED_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-requests.v1");
const processGlobal = globalThis as typeof globalThis & {
  [DECIDED_KEY]?: WeakSet<object>;
  [LEGACY_DECIDED_KEY]?: WeakSet<object>;
};
const decided = processGlobal[DECIDED_KEY] ?? new WeakSet<object>();
const legacyDecided = processGlobal[LEGACY_DECIDED_KEY] ?? new WeakSet<object>();
processGlobal[DECIDED_KEY] = decided;
processGlobal[LEGACY_DECIDED_KEY] = legacyDecided;

/** Publish safe decisions to older copies too, so a later old handler cannot add an unsafe list.
 *  Never read the v1 marker as evidence that a request passed this version's take rule. */
function markDecided(messages: readonly unknown[]): void {
  decided.add(messages);
  legacyDecided.add(messages);
}

/** The text of `message` when the host wrote it (`attribution: "agent"`) with `role`. */
function hostText(message: unknown, role: string): string | undefined {
  return typeof message === "object" &&
    message !== null &&
    "attribution" in message &&
    message.attribution === "agent"
    ? leadingText(message, role)
    : undefined;
}

/**
 * Whether the request's last message is the list of people's answers as an older copy of this
 * extension appends it, after the last message on every request: a user message whose first text
 * block starts with the list's marker or the failure line's. Only that one position is checked,
 * as `withDispatchFirst` checks only its own: a tool result, delivered message or reply quoting
 * the marker earlier in the conversation is conversation, which must not switch the list off. A
 * copy of this version records the array it returns in `decided` instead, wherever its list sits.
 */
function endsWithSessionAnswers(messages: readonly unknown[]): boolean {
  const text = leadingText(messages.at(-1), "user");
  return text !== undefined && isSessionAnswersText(text);
}

/**
 * Whether the request is a side turn: Oh My Pi's `runEphemeralTurn` (a Dispatch BTW, the stop-time
 * self-check, `/btw`, the idle recap) converts `[...conversation, notice, ...history, prompt]`,
 * where the notice is a host `developer` message, the history `/btw`'s earlier questions and
 * answers, and the prompt a host user message.
 */
function isSideTurn(messages: readonly unknown[]): boolean {
  if (hostText(messages.at(-1), "user") === undefined) return false;
  for (let index = messages.length - 2; index >= 0; index -= 1) {
    const message = messages[index];
    const role =
      typeof message === "object" && message !== null && "role" in message
        ? message.role
        : undefined;
    if (role !== "user" && role !== "assistant") {
      return hostText(message, "developer")?.includes(SIDE_TURN_NOTICE) === true;
    }
  }
  return false;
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
type BranchPosition =
  | { readonly at: "before" }
  | { readonly at: "last"; readonly tip: string }
  | { readonly at: "absent" };

/** The tool call ids of `message` when it is an assistant reply that failed or was aborted. */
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
  return (Array.isArray(message.content) ? message.content : []).flatMap((block: unknown) =>
    typeof block === "object" &&
    block !== null &&
    "type" in block &&
    block.type === "toolCall" &&
    "id" in block
      ? [String(block.id)]
      : []
  );
}

/** The historical answers a request needs: its position on the branch; every valid answers
 *  record of the branch whose anchor (`after`) is the `messageKey` of one of the request's
 *  messages, in branch order: the only records `rebuilt` places; and the message ids the branch's
 *  Stop records withdrew that no later tagged user turn delivered (`withdrawnMessages`), which no
 *  list the request carries may show. No transcript is reconstructed from reducer state. */
export interface AnswersOnBranch {
  readonly position: BranchPosition;
  readonly records: readonly AnswersSent[];
  readonly withdrawn: ReadonlySet<string>;
  /** Target identities and final outcomes from all lists, including unanchored records. */
  readonly targeted?: readonly TargetFact[];
}

/** The records of `records` whose anchor one of `messages` holds, in their order. */
function anchoredIn(messages: readonly unknown[], records: readonly AnswersSent[]): AnswersSent[] {
  const keys = new Set(messages.map(messageKey));
  return records.filter((record) => keys.has(record.after));
}

/** Independent full-history reference for the answers reducer. */
export function onWholeBranch(
  branch: readonly unknown[],
  messages: readonly unknown[]
): AnswersOnBranch {
  const records = customEntries(branch, ANSWERS_SENT_ENTRY).filter(isAnswersSent);
  const targeted = targetFacts(records);
  return {
    position: branchPosition(messages, branch),
    records: anchoredIn(messages, records),
    withdrawn: withdrawnMessages(branch),
    ...(targeted.length === 0 ? {} : { targeted }),
  };
}

interface TargetFact {
  readonly id: string;
  readonly ended: boolean;
}

/** Structured identities suffice; no rendered words are stored or matched here. */
function targetFacts(records: readonly AnswersSent[]): TargetFact[] {
  const facts = new Map<string, boolean>();
  for (const sent of records) {
    for (const item of sent.snapshot?.items ?? []) {
      if (item.kind === "message" && item.targeted === true) {
        facts.set(item.id, facts.get(item.id) === true || hasFinalCommandOutcome(item));
      }
    }
  }
  return [...facts].map(([id, ended]) => ({ id, ended }));
}

/**
 * Where the request's last message sits on the session's branch, matched by role and timestamp.
 * Oh My Pi's Anthropic remote compaction (`buildLiveProviderContext`) converts the conversation up
 * to its cut alone, counts the result, and keeps that many messages of the whole conversation's
 * conversion: a list on the first would make it keep one message past the cut. A main-loop request
 * ends at a message not yet written, or at the branch's last. A failed or aborted reply, and the
 * results the host wrote for its tool calls, which a retry drops from the context but not from the
 * branch (`turn-recovery`), do not count as later.
 */
function branchPosition(messages: readonly unknown[], entries: readonly unknown[]): BranchPosition {
  const last = messages.at(-1);
  if (typeof last !== "object" || last === null || !("timestamp" in last) || !("role" in last)) {
    return { at: "absent" };
  }
  const dropped = new Set(
    entries.flatMap((entry) => {
      const message = entryMessage(entry);
      return message === undefined ? [] : failedCalls(message);
    })
  );
  let later = false;
  let tip: string | undefined;
  for (let index = entries.length - 1; index >= 0; index -= 1) {
    const entry = entries[index];
    const message = entryMessage(entry);
    if (message === undefined) continue;
    tip ??= typeof entry === "object" && entry !== null && "id" in entry ? String(entry.id) : "";
    if (message.role === last.role && message.timestamp === last.timestamp) {
      return later ? { at: "before" } : { at: "last", tip };
    }
    const failed =
      (message.role === "assistant" &&
        (message.stopReason === "error" || message.stopReason === "aborted")) ||
      (message.role === "toolResult" && dropped.has(String(message.toolCallId)));
    if (!failed) later = true;
  }
  return { at: "absent" };
}

/** A session's last decided conversion: a remote compaction's cut (`"cut"`), or a request with its
 *  key (undefined unless it ended at the branch's last message) and whether it came right after a
 *  cut. */
type Conversion = "cut" | { readonly key: string | undefined; readonly afterCut: boolean };

/** Each session's last decided conversion, by the session's `sessionManager`. It lives on
 *  `globalThis` as `decided` does, since only the copy that decides a request records it. */
const CONVERSIONS_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-conversions.v1");
const conversionsGlobal = globalThis as typeof globalThis & {
  [CONVERSIONS_KEY]?: WeakMap<object, Conversion>;
};
const conversions = conversionsGlobal[CONVERSIONS_KEY] ?? new WeakMap<object, Conversion>();
conversionsGlobal[CONVERSIONS_KEY] = conversions;

/** The decision of the newest request of each session to start a read, by the session's
 *  `sessionManager`: a promise that settles, and never rejects, once that request has decided or
 *  failed, which is never before every request of the session that started a read before it has.
 *  Each such request waits on the one before it (`decidedInTurn`), so the requests of one session
 *  decide one after another in the order they started, whatever order their reads settle in. On
 *  `globalThis` as `decided` is, since any copy of this extension may decide a request of the
 *  session. A change to its shape takes a new key (`.v2`). */
const DECIDING_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-deciding.v1");
const decidingGlobal = globalThis as typeof globalThis & {
  [DECIDING_KEY]?: WeakMap<object, Promise<void>>;
};
const deciding = decidingGlobal[DECIDING_KEY] ?? new WeakMap<object, Promise<void>>();
decidingGlobal[DECIDING_KEY] = deciding;

/** What one request's read hands on (`carriedAnswers`): its text, the list or the failure line,
 *  undefined when the read gave none; when the read gave them, what the people wrote in every item
 *  Dispatch sent inside the read's window (`SessionAnswersRead.words`) and where that window starts
 *  (`SessionAnswersRead.since`); when the read failed, why, from one of three sources: this copy's
 *  read gives `SessionAnswersRead.reason` with the cached list (`source: "cache"`) and with the
 *  failure line (`source: "failure"`), a read that threw gives its error's message with the
 *  failure line (the extension's `sessionAnswersText`), and a list an older copy rendered from its
 *  cache gives the sentence its read line names (`placedLegacy`), as that copy's renderer wrote it,
 *  ending with a full stop, `?` or `!`; whether Dispatch answered the read (`source: "fresh"`
 *  or `"omitted"`, or an older copy's list with no read line), which ends the session's failure
 *  episode (`episodes`); whether that answer was an explicit omission at a cut
 *  (`source: "omitted"`), whose empty snapshot is no structured source for an affected legacy
 *  list after Stop (`safeSent`); and the list's structured source (`snapshot`), from which the
 *  request renders it again without a message Stop withdrew or the session has not taken
 *  (`decide`). */
export interface CarriedAnswers {
  readonly text: string | undefined;
  readonly words?: readonly string[] | undefined;
  readonly since?: string | undefined;
  readonly reason?: string | undefined;
  readonly answered?: boolean | undefined;
  readonly omittedAtCut?: boolean | undefined;
  readonly snapshot?: SessionAnswersSnapshot;
}

/** A read that gave text: what `showsNew` compares the newest answers message sent with. */
type ShownAnswers = CarriedAnswers & { readonly text: string };

/**
 * What `SessionAnswersRequest.read` hands on for `read`: its text, its `words` and `since`
 * whenever it gave them (a read that answered, or that gave the cached list), with its text or
 * without, since a read whose window holds no item still tells which items of the newest list
 * sent left it (`SESSION_ANSWERS_NO_ITEM`), the `reason` of a read that gave the cached list
 * (`source: "cache"`) or the failure line (`source: "failure"`), which the log names, and whether
 * Dispatch answered the read (`source: "fresh"`, or `"omitted"`: an explicit omission at a cut is
 * Dispatch's answer too), and whether it was that omission (`omittedAtCut`). A snapshot is
 * retained even when neither text nor words is present, so Stop can rebuild legacy lists from an
 * empty or expired structured cache. Without a snapshot, a read with neither text nor words gives
 * undefined. The extension's `sessionAnswersText` calls it, and so does
 * `session-answers-read.test.ts`, whose cases check on reads through the real
 * `readSessionAnswers` the rules by which `withSessionAnswers` keeps every list sent, so those
 * cases check the extension's own mapping.
 */
export function carriedAnswers(read: SessionAnswersRead): CarriedAnswers | undefined {
  if (read.text === undefined && read.words === undefined && read.snapshot === undefined) {
    return undefined;
  }
  const reason = read.source === "cache" || read.source === "failure" ? read.reason : undefined;
  const answered = read.source === "fresh" || read.source === "omitted";
  return {
    text: read.text,
    words: read.words,
    since: read.since,
    reason,
    answered,
    omittedAtCut: read.source === "omitted",
    ...(read.snapshot === undefined ? {} : { snapshot: read.snapshot }),
  };
}

/**
 * The custom type of the session entry (`pi.appendEntry`) that records one answers message a
 * main-loop request sent (`AnswersSent`): a list, the "no item" list, or the failure line. The copy
 * of this extension that decides a request writes one when it appends a message after the
 * request's last message (`SessionAnswersRequest.record`), and every later main-loop request of the
 * session, in this process or in one that resumed the session, rebuilds each message the branch
 * records at its old place (`withSessionAnswers`). Its bytes stay unchanged unless Stop withdrew
 * one of its message items, or it prints a targeted message the session has not taken or the
 * request carries as new input. Oh My Pi builds no context message from a `custom` entry, so the
 * model reads each one only as a request carries it. An incompatible required shape takes a new
 * custom type. The optional structured snapshot is absent in records from older builds.
 */
export const ANSWERS_SENT_ENTRY = "envoy-answers-sent";

/** One answers message a request sent, as the session records it (`ANSWERS_SENT_ENTRY`'s data):
 *  `after`, the `messageKey` of the request's last message before the answers message was added,
 *  which every later request that still holds that message carries it right after; `blocks`, the
 *  exact text of each of its text blocks in order, of which there is at least one, which it is
 *  rebuilt from with no constant read again, so a later release that rewords the sentence still
 *  rebuilds the old bytes unless Stop withdrew an item or the request leaves one out for its take
 *  (`takenSent`); and `words`, the read's words when the
 *  read gave them (`CarriedAnswers.words`). Its kind is its first block's: a list, the "no item"
 *  list included, starts with `SESSION_ANSWERS_MARKER`, and the failure line with its own marker. */
export interface AnswersSent {
  readonly after: string;
  readonly blocks: readonly [string, ...string[]];
  readonly words?: readonly string[];
  /** Structured source for selective Stop withdrawal. Absent in records from older builds. */
  readonly snapshot?: SessionAnswersSnapshot;
  /** Set on every record a copy that applies the take rule writes, and absent on an older copy's,
   *  which reads the record as any other and rebuilds its bytes. A request in which an older copy
   *  placed answers messages rebuilds only these (`ownRecords`). */
  readonly taken_rule?: true;
}

/** The records written by a copy applying the take rule. */
function ownRecords(records: readonly AnswersSent[]): AnswersSent[] {
  return records.filter((sent) => sent.taken_rule === true);
}

/** The sentence every list a request appends carries as its second text block, the "no item"
 *  list's too. A newer list never takes an earlier one's place, since that would change bytes a
 *  request already sent: it goes after the last message, and this sentence tells the model that
 *  it replaces every earlier list and failure line, any a compaction summary repeats included. The
 *  list stays the first block, so its text stays the renderer's capped output and an older copy's
 *  check of the first block still finds the marker. The failure line carries no sentence. */
export const SESSION_ANSWERS_REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";

/** The first block of the list a request appends in place of taking a list out: when a read gives
 *  no text and its words show an item of the newest list sent withdrawn while its time is inside
 *  the read's window (`sessionAnswersChanged`), or the newest list sent is an older copy's, which
 *  has no words. Its entry records the read's words (`[]`), so a later read with no text compares
 *  equal and appends nothing. */
export const SESSION_ANSWERS_NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

/** The sessions, by `sessionManager` and then session id (Oh My Pi keeps one `sessionManager` when
 *  it switches sessions), inside a failure episode: from the first read that failed
 *  (`CarriedAnswers.reason`) to the next read Dispatch answers (`CarriedAnswers.answered`, or an
 *  older copy's list with no read line). `SessionAnswersRequest.readFailed` is told on the first
 *  read of an episode, whether the request shows the model a message for it or not, and not again
 *  inside it, so a lasting failure, such as a Dispatch with no answers route or one that misses
 *  the read's deadline on every request, is one log line. On `globalThis` as `conversions` is. A
 *  change to its shape takes a new key (`.v2`). */
const EPISODES_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-episodes.v1");
const episodesGlobal = globalThis as typeof globalThis & {
  [EPISODES_KEY]?: WeakMap<object, Set<string>>;
};
const episodes = episodesGlobal[EPISODES_KEY] ?? new WeakMap<object, Set<string>>();
episodesGlobal[EPISODES_KEY] = episodes;

/** Sessions already told that an unsafe legacy list had no structured source. This tracks only
 *  the warning, not withdrawn message ids, and is shared by extension copies like `episodes`. */
const LEGACY_NOTICES_KEY: unique symbol = Symbol.for("legion.pi-envoy.answers-legacy-notices.v1");
const legacyNoticesGlobal = globalThis as typeof globalThis & {
  [LEGACY_NOTICES_KEY]?: WeakMap<object, Set<string>>;
};
const legacyNotices = legacyNoticesGlobal[LEGACY_NOTICES_KEY] ?? new WeakMap<object, Set<string>>();
legacyNoticesGlobal[LEGACY_NOTICES_KEY] = legacyNotices;

/** `text` without the line naming the read that produced it (`SESSION_ANSWERS_READ_LINE_PREFIX`),
 *  which `renderSessionAnswers` writes on the list's second line, under the marker, when it
 *  answers from the cache, and only then. Two texts whose rest is the same show the same items. */
function withoutReadLine(text: string): string {
  const lines = text.split("\n");
  return lines[1]?.startsWith(SESSION_ANSWERS_READ_LINE_PREFIX) === true
    ? [lines[0], ...lines.slice(2)].join("\n")
    : text;
}

/** Whether `text` is a list of what people wrote, rather than the failure line, which says the
 *  list could not be read and shows nothing a person wrote. */
function isList(text: string): boolean {
  return text.startsWith(SESSION_ANSWERS_MARKER);
}

/**
 * Whether `next` shows something `sent` did not: an item, an answer or comment a person changed,
 * an item a person retracted, or that the list could not be read. `sent` is the newest answers
 * message a request sent, as its entry records it (`AnswersSent`), read by its first block and
 * its words. The failure line, which a read gives when it has no list to give (a Dispatch config
 * error, a changed Dispatch URL, a cache whose every item aged out, a read that threw), is a
 * change after a list sent, so it is appended after the last message and the model reads that
 * this read failed rather than bytes sent before that look like a read that answered. A read that
 * fails but gives the cached list is a list: with the same items it appends nothing, the request
 * keeps the bytes sent, and only the log says that this read failed
 * (`SessionAnswersRequest.readFailed`). A list after a failure line sent is a change too. Two
 * failure lines show the same thing and differ only in their reason, so a failure line after one
 * sent appends nothing, and the one sent stays the newest message with its own reason, as a list
 * does with its read note.
 *
 * Between two lists, the two reads' words (`sessionAnswersWords`, one string per item Dispatch
 * sent inside the read's window, shown or left out by the list's character cap) answer it
 * (`sessionAnswersChanged`): an item new to `next`, or one whose words changed, is a change, so a
 * new item or an edit the cap leaves out still appends a list, and the model reads the new text
 * with its left-out line rather than the person's old words as current. An item `next` no longer
 * holds is a change while its time is inside `next`'s window, since a person retracted it or
 * Dispatch removed it, and no change once the window has left it behind.
 *
 * A list an older copy of this extension added has no words, and neither has its entry, which
 * records it as this copy's (`placedLegacy`), and then only its rendered text is left to compare.
 * The comparison there is deliberately crude: the texts are the same only when they differ in
 * nothing but the line naming the read, and every other difference counts as something new, so a
 * new list is appended after the last message. Reading that text more closely — by paragraph, or
 * cut into items, each without the line counting what the character cap left out — was tried
 * twice and defeated twice by an item whose own words read like the renderer's: a person's answer
 * quoting another item's first lines, or ending in a sentence of the cap line's shape, was taken
 * for something already shown, and what they wrote reached no request at all. A list appended
 * because only this read's note changed costs a list's worth of new bytes, on a path that lasts
 * only until every copy of this extension carries this change; a swallowed answer costs a
 * person's words. So this path pays the bytes. `addedBlocks` holds the same path's rule for a
 * read with no text, which appends the "no item" list after such a list whenever the read gives
 * words; the older-copy path is in both places, and goes from both.
 */
function showsNew(sent: AnswersSent, next: ShownAnswers): boolean {
  const [shown] = sent.blocks;
  if (isList(shown) !== isList(next.text)) return true;
  if (!isList(next.text)) return false;
  if (sent.words === undefined || next.words === undefined) {
    return withoutReadLine(shown) !== withoutReadLine(next.text);
  }
  return sessionAnswersChanged(sent.words, next.words, next.since);
}

/** Whether `value` is an array of strings. */
function isTexts(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

/** Whether `data` reads as an answers message sent (`AnswersSent`): `after` a string, `blocks`
 *  strings of which there is at least one and the first is a list or the failure line
 *  (`isSessionAnswersText`), and `words`, when set, strings. */
function isAnswersSent(data: unknown): data is AnswersSent {
  if (typeof data !== "object" || data === null) return false;
  if (!("after" in data) || typeof data.after !== "string") return false;
  if (!("blocks" in data) || !isTexts(data.blocks)) return false;
  const first = data.blocks[0];
  if (first === undefined || !isSessionAnswersText(first)) return false;
  if ("words" in data && data.words !== undefined && !isTexts(data.words)) return false;
  if (!("snapshot" in data) || data.snapshot === undefined) return true;
  return isSessionAnswersSnapshot(data.snapshot) && Number.isFinite(data.snapshot.options.now);
}

/** Remove host-added lists an earlier handler already rebuilt at recorded anchors. Rebuild them
 *  once from their durable records, where kind/id take filtering can run. A stamp-0 answers
 *  message at an ANSWERS_SENT_ENTRY anchor is a host slot, not a person's quoted list. No item
 *  text is split or matched, and conversation messages retain their objects and order. */
function withoutPlacedLists(
  messages: readonly unknown[],
  records: readonly AnswersSent[]
): unknown[] | undefined {
  if (records.length === 0) return undefined;
  const anchors = new Set(records.map((sent) => sent.after));
  let anchor: string | undefined;
  let clean: unknown[] | undefined;
  for (const [index, message] of messages.entries()) {
    const text = leadingText(message, "user");
    if (
      anchor !== undefined &&
      anchors.has(anchor) &&
      typeof message === "object" &&
      message !== null &&
      "timestamp" in message &&
      message.timestamp === 0 &&
      text !== undefined &&
      isSessionAnswersText(text)
    ) {
      clean ??= messages.slice(0, index);
      continue;
    }
    clean?.push(message);
    anchor = messageKey(message);
  }
  return clean;
}

/** A structured list with only Stop-withdrawn message items removed. All other kinds and ids,
 *  including a person's identical words on another item, retain their normal rendering. */
function withoutWithdrawn(
  carried: CarriedAnswers | undefined,
  withdrawn: ReadonlySet<string>
): CarriedAnswers | undefined {
  const snapshot = carried?.snapshot;
  if (snapshot === undefined || withdrawn.size === 0) return carried;
  let items: SessionAnswersSnapshot["items"][number][] | undefined;
  for (const [index, item] of snapshot.items.entries()) {
    if (item.kind === "message" && withdrawn.has(item.id)) {
      items ??= snapshot.items.slice(0, index);
    } else {
      items?.push(item);
    }
  }
  if (items === undefined) return carried;
  const removed = snapshot.items.length - items.length;
  const inWindow = sessionAnswersWithinWindow(snapshot.items, snapshot.options.now);
  // The renderer already knows the server-omitted tail expired if any original item did.
  // Removing that item must not make the older tail count again.
  const tailExpired = inWindow.length !== snapshot.items.length;
  const options = {
    ...snapshot.options,
    total: tailExpired
      ? items.length
      : Math.max(0, (snapshot.options.total ?? snapshot.items.length) - removed),
  };
  const rendered = renderSessionAnswers(items, options);
  return {
    ...carried,
    text: sessionAnswersTextOrFailure(rendered.text, carried?.reason, options),
    ...sessionAnswersWindow(items, options.now),
    snapshot: { items, options, shown: rendered.shown },
  };
}

/** Whether a record actually showed a withdrawn message, or an older record's comparison words
 *  name one when no shown identities were recorded. */
function hasWithdrawnWord(sent: AnswersSent, withdrawn: ReadonlySet<string>): boolean {
  if (sent.snapshot !== undefined) {
    return sent.snapshot.shown.some((item) => item.kind === "message" && withdrawn.has(item.id));
  }
  return (
    sent.words?.some((word) => {
      const item = decodeSessionAnswerWord(word);
      return item?.kind === "message" && item.id !== undefined && withdrawn.has(item.id);
    }) === true
  );
}

/** Whether `carried` is a structured source for a legacy list a Stop affected: it has a snapshot,
 *  and is no explicit omission at a cut (`omittedAtCut`), whose empty snapshot shows no list. */
function hasStructuredSource(
  carried: CarriedAnswers | undefined
): carried is CarriedAnswers & { readonly snapshot: SessionAnswersSnapshot } {
  return carried?.snapshot !== undefined && carried.omittedAtCut !== true;
}

/** The request's own safe structured list in place of the legacy list `sent`, which cannot be
 *  split; undefined when the request has none, since an explicit omission at a cut is no such
 *  list, and the record is then left out. */
function standIn(sent: AnswersSent, carried: CarriedAnswers | undefined): AnswersSent | undefined {
  if (!hasStructuredSource(carried)) return undefined;
  return {
    after: sent.after,
    blocks:
      carried.text !== undefined && !isList(carried.text)
        ? [carried.text]
        : [carried.text ?? SESSION_ANSWERS_NO_ITEM, ...sent.blocks.slice(1)],
    words: carried.words,
    snapshot: carried.snapshot,
  };
}

/** `sent` rebuilt from `filtered`, its own list read again without some of its message items:
 *  the list `filtered` renders as its first block, or the "no item" list where it renders none,
 *  its other blocks as they were, and `filtered`'s words and snapshot. */
function resent(sent: AnswersSent, filtered: CarriedAnswers | undefined): AnswersSent {
  return {
    after: sent.after,
    blocks: [filtered?.text ?? SESSION_ANSWERS_NO_ITEM, ...sent.blocks.slice(1)],
    words: filtered?.words,
    snapshot: filtered?.snapshot,
  };
}

/** A recorded list safe to rebuild. Structured records retain every unrelated item. Legacy
 *  records cannot be split safely, so an affected one uses this request's safe structured list
 *  (`standIn`). */
function safeSent(
  sent: AnswersSent,
  withdrawn: ReadonlySet<string>,
  carried: CarriedAnswers | undefined
): AnswersSent | undefined {
  if (!isList(sent.blocks[0]) || withdrawn.size === 0) return sent;
  if (sent.snapshot === undefined) {
    if (sent.words !== undefined && !hasWithdrawnWord(sent, withdrawn)) return sent;
    return standIn(sent, carried);
  }
  if (!hasWithdrawnWord(sent, withdrawn)) return sent;
  const filtered = withoutWithdrawn(
    { text: sent.blocks[0], words: sent.words, snapshot: sent.snapshot },
    withdrawn
  );
  return resent(sent, filtered);
}

/** One take decision shared by every list in the request: `targeted`, each message item the
 *  request's read or a list sent before it marks targeted, by its Dispatch id, and `takes`, what
 *  the session's record proves, read at most once, and only for a list that prints such an item.
 *  Target identities and final outcomes come from those structured lists, never from rendered
 *  text. */
interface TakeGate {
  readonly targeted: ReadonlyMap<string, boolean>;
  readonly takes: () => SessionAnswersTakes;
}

/** The take gate of a request carrying `messages`, with its read and recorded lists. A command
 *  any of those lists shows ended (`hasFinalCommandOutcome`) counts as taken in every list of the
 *  request. */
function takeGate(
  messages: readonly unknown[],
  carried: CarriedAnswers | undefined,
  records: readonly AnswersSent[],
  recorded: SessionTakes,
  targeted: readonly TargetFact[] = []
): TakeGate {
  const known = (carried?.snapshot?.items ?? []).filter(
    (item) => item.kind === "message" && item.targeted === true
  );
  for (const sent of records) {
    for (const item of sent.snapshot?.items ?? []) {
      if (item.kind === "message" && item.targeted === true) known.push(item);
    }
  }
  let takes: SessionAnswersTakes | undefined;
  return {
    targeted: new Map([
      ...targeted.map((item): [string, boolean] => [item.id, item.ended]),
      ...known.map((item): [string, boolean] => [item.id, hasFinalCommandOutcome(item)]),
    ]),
    takes: () => {
      if (takes !== undefined) return takes;
      const ended = known.filter(hasFinalCommandOutcome);
      takes = {
        taken: new Set([
          ...recorded.taken,
          ...targeted.filter((item) => item.ended).map((item) => item.id),
          ...ended.map((item) => item.id),
        ]),
        newInput: newInputMessages(messages, recorded),
      };
      return takes;
    },
  };
}

/** The request's read without each targeted message the list holds back
 *  (`sessionAnswersAfterTakes`); the read itself when it prints no message it marks targeted, and
 *  then no record of the session is read. */
function takenOnly(
  carried: CarriedAnswers | undefined,
  gate: TakeGate
): CarriedAnswers | undefined {
  if (
    carried?.snapshot === undefined ||
    sessionAnswersPrintedTargeted(carried.snapshot).length === 0
  ) {
    return carried;
  }
  const { taken, newInput } = gate.takes();
  return sessionAnswersAfterTakes(carried, taken, newInput);
}

/** `snapshot` with each message item the request's lists mark targeted (`TakeGate.targeted`)
 *  marked so: a list an earlier build read from a Dispatch that named no target holds such an
 *  item unmarked. `snapshot` itself when it holds none. */
function markedTargeted(
  snapshot: SessionAnswersSnapshot,
  targeted: TakeGate["targeted"]
): SessionAnswersSnapshot {
  const unmarked = (item: SessionAnswer): boolean =>
    item.kind === "message" && item.targeted !== true && targeted.has(item.id);
  if (!snapshot.items.some(unmarked)) return snapshot;
  return {
    ...snapshot,
    items: snapshot.items.map(
      (item): SessionAnswer => (unmarked(item) ? { ...item, targeted: true } : item)
    ),
  };
}

/**
 * A recorded list safe to rebuild for the people's targeted messages: one an earlier build sent
 * can print a message the session had not taken, and one sent before can print a message this
 * request carries as new input, which the model would read beside the turn or card that takes it.
 * A structured record is rendered again from its snapshot, its items marked targeted where the
 * request's lists mark them so (`markedTargeted`), without each message the list holds back,
 * under its own cut (`sessionAnswersAfterTakes`); it keeps its bytes when it prints none. A
 * legacy record cannot be split: one whose words name such a message, or one with no words while
 * the request's lists hold any, uses this request's safe structured list (`standIn`), else is
 * left out.
 */
function takenSent(
  sent: AnswersSent,
  gate: TakeGate,
  carried: CarriedAnswers | undefined
): AnswersSent | undefined {
  if (!isList(sent.blocks[0])) return sent;
  const snapshot = sent.snapshot;
  if (snapshot !== undefined) {
    const marked = markedTargeted(snapshot, gate.targeted);
    if (sessionAnswersPrintedTargeted(marked).length === 0) return sent;
    const { taken, newInput } = gate.takes();
    const read: CarriedAnswers = { text: sent.blocks[0], words: sent.words, snapshot: marked };
    const filtered = sessionAnswersAfterTakes(read, taken, newInput);
    return filtered === read ? sent : resent(sent, filtered);
  }
  if (gate.targeted.size === 0) return sent;
  const takes = gate.takes();
  const held = (id: string): boolean => {
    const ended = gate.targeted.get(id);
    return (
      ended !== undefined && (takes.newInput?.has(id) === true || (!ended && !takes.taken.has(id)))
    );
  };
  const shows =
    sent.words === undefined
      ? [...gate.targeted.keys()].some(held)
      : sent.words.some((word) => {
          const item = decodeSessionAnswerWord(word);
          return item?.kind === "message" && item.id !== undefined && held(item.id);
        });
  return shows ? standIn(sent, carried) : sent;
}

/** Why this copy left out an older copy's list with no list of its own in its place: it shows a
 *  message Stop withdrew (`stop`), or a person's targeted message the list holds back
 *  (`untaken`). Where both hold, Stop's. */
export type LegacyOmission = "stop" | "untaken";

/** What a list left out for each cause could not be rebuilt without: `reason`, as the failure line
 *  in its place names it, and `log`, as the extension's log line names it. */
export const LEGACY_OMISSIONS: Readonly<
  Record<LegacyOmission, { readonly reason: string; readonly log: string }>
> = {
  stop: {
    reason: "an older reference list could not be rebuilt after Stop withdrew a message",
    log: "an older answers list could not be rebuilt after Stop",
  },
  untaken: {
    reason:
      "an older reference list could not be rebuilt without a person's message this session has not taken",
    log: "an older answers list could not be rebuilt without a person's targeted Dispatch message this session has not taken",
  },
};

/**
 * `messages` with every answers message the branch records (`recorded`, `ANSWERS_SENT_ENTRY`)
 * rebuilt from its blocks right after the last message whose `messageKey` is its `after`, several
 * after one message (a retried request's) in branch order, and those entries in branch order
 * (`present`); undefined when the request holds none of them. An entry whose message the request
 * no longer holds, because a compaction summarized it or the branch moved, is left out of both. An
 * entry whose data does not read as one (`isAnswersSent`) is passed over, with no error and no log:
 * that costs a byte change only after a change of the entry's shape, which takes a new custom type.
 * Each is rebuilt without a message Stop withdrew (`safeSent`), and then without a targeted
 * message the list holds back (`takenSent`); a legacy record neither can rebuild is left out, and
 * `omitted` says why (`LegacyOmission`).
 */
function rebuilt(
  messages: readonly unknown[],
  recorded: readonly AnswersSent[],
  withdrawn: ReadonlySet<string>,
  carried: CarriedAnswers | undefined,
  gate: TakeGate
):
  | {
      readonly messages: unknown[];
      readonly present: readonly AnswersSent[];
      readonly omitted: LegacyOmission | undefined;
    }
  | undefined {
  if (recorded.length === 0) return undefined;
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) lastAt.set(messageKey(message), index);
  const after = new Map<number, AnswersSent[]>();
  const present: AnswersSent[] = [];
  let omitted: LegacyOmission | undefined;
  for (const recordedSent of recorded) {
    const index = lastAt.get(recordedSent.after);
    if (index === undefined) continue;
    // Compare the read with what was sent, not with this request's sanitized rendering. The
    // removal still appends one new current list, even though no old list may repeat its body.
    present.push(recordedSent);
    const withoutStop = safeSent(recordedSent, withdrawn, carried);
    if (withoutStop === undefined) {
      omitted = "stop";
      continue;
    }
    const sent = takenSent(withoutStop, gate, carried);
    if (sent === undefined) {
      // Stop's cause, once set, stays the cause (`LegacyOmission`).
      omitted ??= "untaken";
      continue;
    }
    const there = after.get(index);
    if (there === undefined) after.set(index, [sent]);
    else there.push(sent);
  }
  if (present.length === 0) return undefined;
  const withSent: unknown[] = [];
  for (const [index, message] of messages.entries()) {
    withSent.push(message);
    for (const sent of after.get(index) ?? []) withSent.push(userTextMessage(...sent.blocks));
  }
  return { messages: withSent, present, omitted };
}

/**
 * The failure episode rule for `carried`, the read a request is decided with (this copy's own, or
 * an older copy's list): a read Dispatch answered ends the session's episode (`episodes`); the
 * first failed read of an episode tells `request.readFailed` why it failed, and whether the
 * request appends a message for it (`shown`); a later failed read of the same episode tells
 * nothing. The model reads a failure only in a message a request appends: the failure line, or
 * the cached list when it shows something new, whose read line names it. A failed read that gives
 * the cached list with the same items, or a failure line after one already sent, keeps the
 * messages sent, which do not name this read's failure, and then only the log says it.
 */
function tellFailure(
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  shown: boolean
): void {
  if (carried?.answered === true) {
    episodes.get(request.session)?.delete(request.id);
    return;
  }
  const reason = carried?.reason;
  if (reason === undefined) return;
  const failing = episodes.get(request.session) ?? new Set<string>();
  episodes.set(request.session, failing);
  if (failing.has(request.id)) return;
  failing.add(request.id);
  request.readFailed(reason, shown);
}

/**
 * `messages` for a request made while a compaction may be converting the conversation: the read's
 * text after the last message, as a request that holds no answers message sent appends it
 * (`addedBlocks`), with none of the messages sent rebuilt and nothing recorded; undefined when the
 * read gave no text. A remote compaction keeps only as many messages of its whole conversion as
 * its cut's conversion holds, so a message before the cut would push one out. A main-loop request
 * beside a running speculative compaction therefore carries none of the messages sent where they
 * went, and its bytes differ from the request before it from the first of them on: the known
 * limit of this path. The next request made with no compaction running rebuilds every message
 * sent whose anchor it holds, and compares its read with the newest of them, so a change this path
 * showed is appended again.
 */
function whileCompacting(
  messages: readonly unknown[],
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest
): unknown[] | undefined {
  const added = addedBlocks([], carried);
  tellFailure(carried, request, added !== undefined);
  return added === undefined ? undefined : [...messages, userTextMessage(...added)];
}

/** The blocks of the answers message `carried` appends after `present`, the answers messages sent
 *  that the request holds, in branch order, under `withAnswersSent`'s rule; undefined when it
 *  appends none. */
function addedBlocks(
  present: readonly AnswersSent[],
  carried: CarriedAnswers | undefined
): AnswersSent["blocks"] | undefined {
  const text = carried?.text;
  if (carried !== undefined && text !== undefined) {
    const next = { ...carried, text };
    const newest = present.at(-1);
    if (newest !== undefined && !showsNew(newest, next)) return undefined;
    return isList(text) ? [text, SESSION_ANSWERS_REPLACES] : [text];
  }
  const words = carried?.words;
  if (words === undefined) return undefined;
  const list = present.findLast((sent) => isList(sent.blocks[0]));
  return list !== undefined &&
    (list.words === undefined || sessionAnswersChanged(list.words, words, carried?.since))
    ? [SESSION_ANSWERS_NO_ITEM, SESSION_ANSWERS_REPLACES]
    : undefined;
}

/**
 * `messages` for a main-loop request with `carried`, the read it is decided with, under the one
 * rule this copy's own reads and an older copy's list (`placedLegacy`) both follow. Every answers
 * message the branch records (`records`) whose anchor the request holds is rebuilt where it went,
 * with its bytes (`rebuilt`), and one is appended after the last message only when the read shows
 * a change against them (`addedBlocks`):
 *
 * - a read with text appends it when the request holds none of them, or when it shows something
 *   the newest of them did not (`showsNew`): a list with `SESSION_ANSWERS_REPLACES` as its second
 *   block, the failure line alone;
 * - a read with no text that gives words appends the "no item" list (`SESSION_ANSWERS_NO_ITEM`)
 *   when the newest list among them shows an item those words no longer hold while its time is
 *   inside the read's window (`sessionAnswersChanged`), or is an older copy's, which has no words.
 *   An item that only aged out appends nothing, and so does a read when nothing was listed before,
 *   and a failure line sent after the newest list stays the newest message: a recovery to an empty
 *   window has nothing new to say;
 * - a read with neither text nor words (Dispatch off, or no answers route and nothing cached)
 *   appends nothing.
 *
 * The message appended is recorded (`request.record`) with the key of the request's last message
 * and the read's words, so the next request rebuilds it right after that message and compares its
 * own read with it; the request carries it whether or not the write happened. The read's failure
 * episode is told whether a message is appended (`tellFailure`). Undefined when the request
 * carries no answers message at all. A legacy answers message that cannot be rebuilt safely is
 * left out (`rebuilt`), and so is an older copy's list this request dropped with no structured
 * read to stand in for it (`omittedLegacy`): either is told once per session, with its cause
 * (`LegacyOmission`, Stop's where both hold), to `request.legacyOmitted`, and a read with no text
 * then appends the failure line naming why (`LEGACY_OMISSIONS`).
 */
function withAnswersSent(
  messages: readonly unknown[],
  records: readonly AnswersSent[],
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  withdrawn: ReadonlySet<string>,
  gate: TakeGate,
  omittedLegacy: LegacyOmission | undefined
): unknown[] | undefined {
  const sent = rebuilt(messages, records, withdrawn, carried, gate);
  const omitted =
    omittedLegacy === "stop" || sent?.omitted === "stop"
      ? "stop"
      : (omittedLegacy ?? sent?.omitted);
  if (omitted !== undefined) {
    const warned = legacyNotices.get(request.session) ?? new Set<string>();
    legacyNotices.set(request.session, warned);
    if (!warned.has(request.id)) {
      warned.add(request.id);
      request.legacyOmitted?.(omitted);
    }
  }
  const current =
    omitted !== undefined && carried?.text === undefined
      ? {
          ...carried,
          text: sessionAnswersFailureLine(LEGACY_OMISSIONS[omitted].reason),
        }
      : carried;
  const added = addedBlocks(sent?.present ?? [], current);
  tellFailure(carried, request, added !== undefined);
  if (added === undefined) return sent?.messages;
  const words = current?.words;
  request.record({
    after: messageKey(messages.at(-1)),
    blocks: added,
    ...(words === undefined ? {} : { words }),
    ...(current?.snapshot === undefined ? {} : { snapshot: current.snapshot }),
    taken_rule: true,
  });
  return [...(sent?.messages ?? messages), userTextMessage(...added)];
}

/** How older copies took part in this request, including an unsafe list removed from it. */
interface OlderCopies {
  readonly unsafeLegacy: boolean;
  readonly alongOlder: boolean;
}

const ALONE: OlderCopies = { unsafeLegacy: false, alongOlder: false };

/** Decide from the reducer reads completed in this synchronous turn. No history load may
 *  separate those reads from filtering, notices or the record. */
function decide(
  messages: readonly unknown[],
  onBranch: AnswersOnBranch,
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  compacting: boolean,
  externalWithdrawals: AnswersWithdrawals | undefined,
  older: OlderCopies,
  takes: SessionTakes
): unknown[] | undefined {
  const all = onBranch.records;
  const stripped = withoutPlacedLists(messages, all);
  const conversation = stripped ?? messages;
  let records = older.alongOlder || stripped !== undefined ? ownRecords(all) : all;
  const unavailable =
    externalWithdrawals !== undefined && "unavailable" in externalWithdrawals
      ? externalWithdrawals.unavailable
      : undefined;
  const withdrawn =
    externalWithdrawals === undefined || "unavailable" in externalWithdrawals
      ? onBranch.withdrawn
      : externalWithdrawals;
  let current = carried;
  if (
    withdrawn.size > 0 &&
    carried?.snapshot !== undefined &&
    carried.text === undefined &&
    carried.words === undefined
  ) {
    // An unavailable read is not an answered empty read. Normalize its structured source only
    // for Stop filtering; without a withdrawal, every ordinary prompt prefix stays unchanged.
    current = {
      ...carried,
      ...sessionAnswersWindow(carried.snapshot.items, carried.snapshot.options.now),
    };
  }
  if (unavailable !== undefined) {
    current = { text: sessionAnswersFailureLine(unavailable), reason: unavailable };
    // Without the parent's Stop state, no historical list is known to be safe.
    records = records.filter((record) => !isList(record.blocks[0]));
  }
  let omittedLegacy: LegacyOmission | undefined;
  if (older.unsafeLegacy && !hasStructuredSource(carried)) {
    omittedLegacy = withdrawn.size > 0 ? "stop" : "untaken";
  }
  const gate = takeGate(conversation, carried, records, takes, onBranch.targeted);
  const safe = takenOnly(withoutWithdrawn(current, withdrawn), gate);
  const result = compacting
    ? whileCompacting(conversation, safe, request)
    : withAnswersSent(conversation, records, safe, request, withdrawn, gate, omittedLegacy);
  const output = result ?? stripped;
  if (output !== undefined) markDecided(output);
  return output;
}

/** An inherited Stop read either knows every outstanding id or explicitly cannot answer. */
export type AnswersWithdrawals = ReadonlySet<string> | { readonly unavailable: string };

export interface SessionAnswersRequest {
  /** What the request reads of the session's branch for `messages` (`AnswersOnBranch`), or
   *  undefined once the host is on another session than the one the request was built from
   *  (`id`), whose branch holds none of this request's answers messages. `withSessionAnswers`
   *  reads it before anything is recorded, with `position` true, for where the request ends
   *  (`branchPosition`; false for a request an older copy already gave its list), and again after
   *  the read, with `position` false, once every earlier request of the session has
   *  decided, for every answers message an earlier request of the session sent
   *  (`ANSWERS_SENT_ENTRY`). Undefined means the host left this session, so only then does the
   *  request use its first branch read. A read needing older entries either throws the canonical
   *  fence synchronously or returns the `readHistory` promise that loads them on its manager.
   *  After any load, both branch and withdrawal reads run again before the decision; Dispatch's
   *  read and every decision effect run only once. */
  readonly branch: (
    messages: readonly unknown[],
    position: boolean
  ) => AnswersOnBranch | undefined | Promise<AnswersOnBranch | undefined>;
  /** A task subagent reads its parent's Stop state through that parent's history manager.
   *  Undefined selects this conversation's withdrawals. A pending load delays the decision,
   *  then both pure reads run again, so a Stop during either await cannot leave a stale set.
   *  An unavailable reader replaces every list with the normal answers-read failure line;
   *  neither cached nor historical lists are safe without its Stop state. */
  readonly withdrawals?: () =>
    | AnswersWithdrawals
    | undefined
    | Promise<AnswersWithdrawals | undefined>;
  /** The session the request is for (its `sessionManager`): the key of its last conversion, and
   *  with `id` the key of its failure episode. */
  readonly session: object;
  /** The session's id (`sessionManager.getSessionId`) as the request began: with `session`, the
   *  key of its failure episode. */
  readonly id: string;
  /** Whether Oh My Pi is compacting the session now: the live `AgentSession`'s `isCompacting`, or
   *  its `compactionSpeculation` reading `"running"`. */
  readonly compacting: () => boolean;
  /** This request's read (`carriedAnswers`): the list or the failure line, a read with no text
   *  that still gives its words or structured snapshot, or undefined when it gave none. A read
   *  with text is appended when it shows something the newest answers message sent did not; a
   *  read with no text appends the "no item" list when its words show that the newest list
   *  includes an item withdrawn inside the window; any other read appends nothing
   *  (`withAnswersSent`). */
  readonly read: () => Promise<CarriedAnswers | undefined>;
  /** What the durable record of the session whose list the request reads proves it took
   *  (`sessionTakes`): the people's targeted Dispatch messages it took, and the
   *  `pi.sendUserMessage` turn each recorded take names. Every list the request carries holds a
   *  message Dispatch marks targeted only once the session took it, and never while the request
   *  carries it as new input (`sessionAnswersAfterTakes`). Read when the request decides, only
   *  when a list it carries prints a targeted message, and when an older copy's failure line ends
   *  the request (`placedLegacy`). A record that cannot be read proves no take. */
  readonly takes: (
    ids: readonly string[],
    messages: readonly unknown[]
  ) => SessionTakes | Promise<SessionTakes>;
  /** Records in the session the answers message this request appends after its last message
   *  (`ANSWERS_SENT_ENTRY`), so every later request of the session, in this process or in one
   *  that resumed the session, rebuilds it where it went with the bytes it carried. Called at
   *  most once per request, only by the copy that decided the request: after its read and after
   *  every earlier request of the session that read has decided, or at once for a list an older
   *  copy added (`placedLegacy`), and never while a compaction may be converting the
   *  conversation. The request carries the message whether or not the write happened: the
   *  extension writes nothing when the host moved to another session while the read waited, since
   *  the entry belongs to the session the request was built from, and logs that, or a write that
   *  failed. */
  readonly record: (entry: AnswersSent) => void;
  /** Told why a read failed (`CarriedAnswers.reason`) on the first failed read of the session's
   *  failure episode (`episodes`), and whether this request shows the model a message for it
   *  (`shown`: the failure line, or the cached list when it shows something new, appended after
   *  the last message) or keeps the answers messages sent, which do not name this read's failure.
   *  Not told again until a read of the session has answered (`CarriedAnswers.answered`, or an
   *  older copy's list with no read line), so a lasting failure, such as a Dispatch with no
   *  answers route, is told once, shown or not. The extension logs it. */
  readonly readFailed: (reason: string, shown: boolean) => void;
  /** Told once per session when an unsafe legacy list has no structured source and is omitted
   *  from this request, with why it is unsafe (`LegacyOmission`). The current list, the omission
   *  notice or the failure line still goes through the normal rule. */
  readonly legacyOmitted?: (cause: LegacyOmission) => void;
  /** Recover the entire list an older extension copy appended from the same session/URL's local
   *  raw cache, given the list's text and the failure its read line names. Only an exact full
   *  re-render supplies a snapshot. No cache read starts a network request. With no match,
   *  `placedLegacy` uses this copy's ordinary bounded ordered read. */
  readonly legacySnapshot: (
    text: string,
    reason: string | undefined
  ) => Promise<SessionAnswersSnapshot | undefined>;
  /** Which mixed-version recovery path ran, for the host's diagnostic log. */
  readonly legacyFallback?: (source: "cache" | "read") => void;
}

/**
 * The messages one main-loop provider request carries, with what people wrote to the session as
 * separate user messages. Later requests retain their positions and bytes unless Stop withdrew
 * a listed message or the request leaves out a listed targeted message for its take (below).
 * Every appended answers message is recorded in the session
 * (`ANSWERS_SENT_ENTRY`, through `request.record`),
 * except while a compaction may be converting the conversation (below), and each later request
 * rebuilds every one whose anchor it still holds right after that message, from the blocks
 * recorded (`withAnswersSent`). A read that shows a change appends one more message after the last
 * message and records it: a list, when the request holds no message sent or the list shows
 * something the newest of them did not, with the sentence `SESSION_ANSWERS_REPLACES` as its second
 * block, so the model reads only the newest as current; the failure line, when the request holds
 * no message sent or the newest is a list, so a run of failed reads appends it once; the "no item"
 * list (`SESSION_ANSWERS_NO_ITEM`), when a read with no text shows an item of the newest list sent
 * withdrawn inside the window. Nothing else is appended: a failed read that gives the cached list
 * with the same items keeps the bytes sent, and a recovery to an empty window keeps the failure
 * line sent as the newest message. Except for Stop and take filtering, a request whose read shows
 * nothing new carries the same bytes as the request before it. Other changes preserve those bytes
 * up to a new message, and the first request of a process that resumed the session rebuilds the
 * same messages
 * from the session file. An answers message whose anchor a compaction summarized, or that the
 * branch moved away from, leaves the request and the comparison, so the next read with text goes
 * after the last message. The first failed read of a failure episode is told to
 * `request.readFailed`, which the extension logs, and not again until a read answers.
 *
 * Every list the request carries holds a message Dispatch marks targeted (one the session's own
 * delivery reached: a direct message, one sent to the session or to a role it holds, a broadcast
 * copy, a person's command) only once the session's durable record proves it took it
 * (`request.takes`), and never while the request carries it as new input, after its last reply
 * (`newInputMessages`): the list holds such a message back (`sessionAnswerHeld`), by its Dispatch
 * id, under the list's own cut (`sessionAnswersAfterTakes`), so the first request after the
 * session's reply to it, whose read shows it, appends a list that holds it. An answers message sent
 * before that prints such a message is rebuilt without it, and every other one keeps its bytes
 * (`takenSent`). An item Dispatch marks no target for, which every item of an older Dispatch is,
 * goes on as read.
 *
 * The branch is read before the read, for where the request ends (`branchPosition`), and again
 * after it, for the answers messages sent, once every earlier request of the session has decided
 * (`deciding`): the request starts its read at once, and decides when both its read and the
 * decision of the request before it have settled (`decidedInTurn`). Oh My Pi does not wait for
 * the `context` handler of a run that was stopped: it races the handler against the run and drops
 * what the handler returns, and the handler goes on to its read and its record. The next run's
 * request can start while that read is still open; in this order it decides after the stopped
 * one, rebuilds the message that one appended where it went, and appends only what that message
 * did not show, so a stopped request whose handler goes on and the request after it never both
 * append the same change, whichever read settles first. A read waits on Dispatch at most its
 * deadline (800 ms, `readSessionAnswers`), and the reads of the requests before this one started
 * before its own, so this request waits on them about as long as on its own read. The second read
 * of the branch is of the session the request was built from: once the host is on another,
 * `request.branch` gives undefined, and the request decides from the branch as it began, and the
 * extension's `record` writes nothing.
 *
 * While a compaction may be converting the conversation (`request.compacting`, or the request
 * right after a remote compaction's cut) the request carries none of the messages sent, and the
 * read's text goes after the last message and is not recorded (`whileCompacting`): such a
 * request's bytes differ from the request before it from the first message sent on, this path's
 * known limit. Undefined when the request carries no answers message: the read appends nothing and
 * the request holds no message sent, or one of these, for which `read` is not called and which
 * takes no place in that order:
 *
 * - another copy of this extension already decided this request: it added its answers messages
 *   (and passed on the array it returned), or it read and found none to carry, or the request is
 *   one of those below;
 * - a side turn, whose last message must stay its prompt and which must not wait on a read;
 * - the handoff prompt, whose last message must stay that prompt;
 * - a conversion of the conversation up to a remote compaction's cut: it ends at a message the
 *   branch holds a later one after (`branchPosition`);
 * - a remote compaction's whole conversion when it keeps no tail: then it converts the same
 *   messages as its cut, both ending at the branch's last message, so the second of the two is a
 *   repeat of the conversion before it, over the same branch, while the session compacts. With no
 *   list on that one, the compaction keeps no list whatever the first carried:
 *     const ve = (await this.convertMessagesToLlm(Se, ce, pe)).length;
 *     const Re = await this.agent.buildSideRequestContext(await this.convertMessagesToLlm([...Se, ...le], ce, pe));
 *     for (let Ue = 0;Le < Re.messages.length && Ue < ve; Le++) ...
 *     return { ...Re, messages: Re.messages.slice(0, Le) };
 *   A repeat right after a cut is the main loop's next request beside a speculative compaction
 *   with a tail, whose whole conversion it matches, and carries the read's list.
 *
 * No answers message is ever at the head, and none is ever merged into a message of the
 * conversation, whose bytes and cache anchors are the conversation's. Oh My Pi marks a message a
 * `context` handler adds as per-call, and its Anthropic placement puts no cache anchor on a
 * per-call message, so every byte before the message a change appends, the messages sent before
 * it included, is the cached prefix of the request before it.
 */
export function withSessionAnswers(
  messages: readonly unknown[],
  request: SessionAnswersRequest
): Promise<unknown[] | undefined> {
  return withAnswersContext(messages, request, ALONE);
}

/** Whether the request holds an anchor of a record an older copy wrote. */
function holdsOlderRecord(messages: readonly unknown[], records: readonly AnswersSent[]): boolean {
  const keys = new Set(messages.map(messageKey));
  return records.some((sent) => sent.taken_rule !== true && keys.has(sent.after));
}

/** Read historical state before marking a request decided: a canonical fence has no effects. */
function withAnswersContext(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  if (decided.has(messages)) return Promise.resolve(undefined);
  const legacy = endsWithSessionAnswers(messages);
  const skipped =
    !legacy &&
    (isSideTurn(messages) ||
      hostText(messages.at(-1), "user")?.startsWith(HANDOFF_PROMPT) === true);
  const withdrawals = skipped ? undefined : request.withdrawals?.();
  if (withdrawals instanceof Promise) {
    return withdrawals.then(() => withAnswersContext(messages, request, older));
  }
  const reading = skipped
    ? NO_BRANCH
    : request.branch(legacy ? messages.slice(0, -1) : messages, !legacy);
  if (reading instanceof Promise) {
    return reading.then(() => withAnswersContext(messages, request, older));
  }
  const branch = reading ?? NO_BRANCH;
  const olderList = legacy ? olderCopyList(messages) : undefined;
  const stopped =
    withdrawals === undefined
      ? branch.withdrawn.size > 0
      : "unavailable" in withdrawals || withdrawals.size > 0;
  if (olderList !== undefined && stopped) {
    const clean = messages.slice(0, -1);
    const decision = withAnswersContext(clean, request, {
      unsafeLegacy: older.unsafeLegacy || isList(olderList),
      alongOlder: true,
    });
    markDecided(messages);
    return decision.then((result) => result ?? clean);
  }
  if (!legacy && !skipped) {
    const stripped = withoutPlacedLists(messages, branch.records);
    if (stripped !== undefined) {
      const decision = withAnswersContext(stripped, request, {
        unsafeLegacy: older.unsafeLegacy || holdsOlderRecord(stripped, branch.records),
        alongOlder: true,
      });
      markDecided(messages);
      return decision.then((result) => result ?? stripped);
    }
  }
  return decideRequest(messages, request, legacy, skipped, branch, older);
}

/** What a request reads when the host is on another session. */
const NO_BRANCH: AnswersOnBranch = {
  position: { at: "absent" },
  records: [],
  withdrawn: new Set<string>(),
};

/** Continue once the branch and inherited withdrawals have answered. */
async function decideRequest(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  legacy: boolean,
  skipped: boolean,
  branch: AnswersOnBranch,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  markDecided(messages);
  if (legacy) return placedLegacy(messages, request, branch, older);
  if (skipped) return undefined;
  const position = branch.position;
  const previous = conversions.get(request.session);
  if (position.at === "before") {
    conversions.set(request.session, "cut");
    return undefined;
  }
  // What the request converted, for telling a repeat of it apart: the branch's last message and
  // each message's role and timestamp.
  const key =
    position.at === "last" ? [position.tip, ...messages.map(messageKey)].join("\n") : undefined;
  conversions.set(request.session, { key, afterCut: previous === "cut" });
  if (
    key !== undefined &&
    typeof previous === "object" &&
    previous.key === key &&
    !previous.afterCut &&
    request.compacting()
  ) {
    return undefined;
  }
  const earlier = deciding.get(request.session);
  const decision = decidedInTurn(messages, branch, earlier, previous, request, older);
  deciding.set(
    request.session,
    decision.then(
      () => undefined,
      () => undefined
    )
  );
  return decision;
}

/**
 * `messages` for a request that read, decided in its turn among the session's requests: it starts
 * `request.read` at once, and decides once both that read and `earlier`, the decision of the
 * session's request before it (`deciding`), have settled, whichever settles first, with the branch
 * read again then; with `branch`, the branch as the request began, when the second read gives
 * undefined because the host is on another session. A read that throws still waits on `earlier`
 * before this decision fails with its error, so the request after it never decides ahead of the
 * one before it. `previous` is the session's conversion before this request (`conversions`):
 * right after a remote compaction's cut, the request goes through the compaction path.
 */
async function decidedInTurn(
  messages: readonly unknown[],
  branch: AnswersOnBranch,
  earlier: Promise<void> | undefined,
  previous: Conversion | undefined,
  request: SessionAnswersRequest,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  const [read] = await Promise.allSettled([request.read(), earlier]);
  if (read.status === "rejected") throw read.reason;
  return decideAfterRead(messages, branch, read.value, request, previous, older);
}

/** The identities whose take a decision may need, including metadata from unanchored lists. */
function targetedIds(branch: AnswersOnBranch, carried: CarriedAnswers | undefined): string[] {
  const ids = new Set(branch.targeted?.map((item) => item.id));
  for (const snapshot of [carried?.snapshot, ...branch.records.map((record) => record.snapshot)]) {
    for (const item of snapshot?.items ?? []) {
      if (item.kind === "message" && item.targeted === true) ids.add(item.id);
    }
  }
  return [...ids];
}

/** After any history load, discard all earlier pure reads. The final reads and decision share
 *  one synchronous turn, so neither Stop nor a take can become stale across an await. */
function decideAfterRead(
  messages: readonly unknown[],
  initial: AnswersOnBranch,
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  previous: Conversion | undefined,
  older: OlderCopies
): unknown[] | undefined | Promise<unknown[] | undefined> {
  const retry = () => decideAfterRead(messages, initial, carried, request, previous, older);
  const withdrawals = request.withdrawals?.();
  if (withdrawals instanceof Promise) return withdrawals.then(retry);
  const reading = request.branch(messages, false);
  if (reading instanceof Promise) return reading.then(retry);
  const branch = reading ?? initial;
  const ids = targetedIds(branch, carried);
  const takes = ids.length === 0 ? NO_TAKES : request.takes(ids, messages);
  if (takes instanceof Promise) return takes.then(retry);
  return decide(
    messages,
    branch,
    carried,
    request,
    previous === "cut" || request.compacting(),
    withdrawals,
    older,
    takes
  );
}

/**
 * `messages` for a request that ends with an answers message an older copy of this extension
 * placed (`endsWithSessionAnswers`): that message is taken off, and the request is decided as one
 * an older copy placed answers messages in (`decide`'s `older.alongOlder`), so every answers
 * message that copy placed is taken off and the request carries this copy's records and its read
 * as this copy alone would send them.
 *
 * Its structured source comes only from a local cache whose full re-render equals the list.
 * Without one, this copy uses its ordinary ordered read. After the cache await, every reducer
 * read runs again before filtering and recording. A Stop or unavailable inherited Stop reader
 * instead selects the ordinary read, as does a failure line beside newly delivered input.
 */
async function placedLegacy(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  initial: AnswersOnBranch,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  const text = olderCopyList(messages);
  if (text === undefined) return undefined;
  const clean = messages.slice(0, -1);
  const reason = sessionAnswersReadLineFailure(text);
  let snapshot: SessionAnswersSnapshot | undefined;
  if (isList(text)) {
    try {
      snapshot = await request.legacySnapshot(text, reason);
    } catch {
      // An unreadable cache proves nothing; the bounded read still preserves unrelated items.
    }
    request.legacyFallback?.(snapshot === undefined ? "read" : "cache");
    if (snapshot === undefined) {
      return (
        (await withAnswersContext(clean, request, {
          unsafeLegacy: true,
          alongOlder: true,
        })) ?? clean
      );
    }
  }
  const finish = (): unknown[] | undefined | Promise<unknown[] | undefined> => {
    const withdrawals = request.withdrawals?.();
    if (withdrawals instanceof Promise) return withdrawals.then(finish);
    const reading = request.branch(clean, false);
    if (reading instanceof Promise) return reading.then(finish);
    const branch = reading ?? initial;
    const withdrawn =
      withdrawals === undefined || "unavailable" in withdrawals ? branch.withdrawn : withdrawals;
    const unavailable = withdrawals !== undefined && "unavailable" in withdrawals;
    if (withdrawn.size > 0 || unavailable) {
      return withAnswersContext(clean, request, {
        unsafeLegacy: older.unsafeLegacy || isList(text),
        alongOlder: true,
      }).then((result) => result ?? clean);
    }
    const ids = targetedIds(branch, snapshot === undefined ? undefined : { text, snapshot });
    const takes = ids.length > 0 || !isList(text) ? request.takes(ids, clean) : NO_TAKES;
    if (takes instanceof Promise) return takes.then(finish);
    if (!isList(text) && newInputMessages(clean, takes).size > 0) {
      return withAnswersContext(clean, request, {
        unsafeLegacy: older.unsafeLegacy,
        alongOlder: true,
      }).then((result) => result ?? clean);
    }
    const recorded = conversions.get(request.session);
    const compacting = (typeof recorded === "object" && recorded.afterCut) || request.compacting();
    const structured =
      snapshot !== undefined &&
      (withdrawn.size > 0 ||
        snapshot.items.some((item) => item.kind === "message" && item.targeted === true));
    const carried: CarriedAnswers = {
      text,
      reason,
      answered: reason === undefined && isList(text),
      ...(structured && snapshot !== undefined
        ? { snapshot, ...sessionAnswersWindow(snapshot.items, snapshot.options.now) }
        : {}),
    };
    return decide(
      clean,
      branch,
      carried,
      request,
      compacting,
      withdrawals,
      { unsafeLegacy: false, alongOlder: true },
      takes
    );
  };
  return finish();
}

/** The text of the list an older copy of this extension put last in `messages`, or undefined when
 *  their last message is no such list. The list a copy adds is stamped 0 (`userTextMessage`); a
 *  person's own message quoting the marker is theirs, never moved. */
function olderCopyList(messages: readonly unknown[]): string | undefined {
  const last = messages.at(-1);
  const added =
    typeof last === "object" && last !== null && "timestamp" in last && last.timestamp === 0;
  return added ? leadingText(last, "user") : undefined;
}

interface AnswerMessagePosition {
  id: string;
  role: unknown;
  timestamp: unknown;
  failed: boolean;
  call: string;
}

interface AnswersState {
  messages: AnswerMessagePosition[];
  records: AnswersSent[];
  /** The failed calls a retained `toolResult` position names, and those met since the cut. */
  failedCalls: string[];
  /** The positions a bound dropped (`positionKey`). */
  droppedPositions: string;
  /** The anchors of the answers records (`anchorKey`) and the failed calls (`callKey`) a bound
   *  dropped: both few, and kept apart from the many positions so a request's anchors rarely
   *  meet a false positive. */
  droppedRecords: string;
  uncertainPositions: boolean;
  /** Complete outstanding ids, or an empty list plus a fence after the storage bound overflowed. */
  withdrawn: string[];
  withdrawalsDropped: boolean;
  targeted: TargetFact[];
  targetsDropped: boolean;
}

/** What a request reads of the answers reducer: its `messages`, and whether it needs where the
 *  last of them sits on the branch (`position`); an answer read without it holds `absent` there,
 *  which no caller reads. */
export interface AnswersQuery {
  readonly messages: readonly unknown[];
  readonly position: boolean;
}

/** The position keys kept in a record. This is a storage bound, not a reader limit: a query
 *  naming a dropped key loads full history. */
const POSITION_KEYS_KEPT = 128;
const ANSWER_RECORDS_KEPT = 32;
// Leave room for other reducers and encoding overhead within a normal 256 KiB resume record.
// Full snapshots remain intact; a query anchoring any record outside this suffix fences.
const ANSWER_RECORD_BYTES = 96 * 1024;
// Two fully reserved Stop batches (100 each), with headroom; cap bytes too, since ids are opaque.
const WITHDRAWN_IDS_KEPT = 256;
const WITHDRAWN_IDS_BYTES = 16 * 1024;

/** Whether JSON preserves the strict-equality value the position reader compares. */
function stablePositionValue(value: unknown): boolean {
  return (
    value === null ||
    value === undefined ||
    typeof value === "string" ||
    typeof value === "boolean" ||
    (typeof value === "number" && Number.isFinite(value))
  );
}

/** The dropped-key filters' keys: a position, an answers record's anchor, a failed call. */
const positionKey = (role: unknown, timestamp: unknown) => `${String(role)}@${String(timestamp)}`;
const anchorKey = (after: string) => `anchor:${after}`;
const callKey = (call: string) => `call:${call}`;
const callIdOf = (call: string) => call;

/**
 * Whether a message after `found` in `state` counts as later than the request's end
 * (`branchPosition`): one that is not a failed reply, nor the result of a failed call. A result
 * whose call the state does not hold as failed, and whose failure a bound may have dropped, decides
 * nothing alone: when no other message is later, the read throws the fence.
 */
function laterThan(state: AnswersState, found: number, fence: HistoryFence): boolean {
  let uncertain = false;
  for (let index = found + 1; index < state.messages.length; index++) {
    const message = state.messages[index];
    if (message === undefined || message.failed) continue;
    if (message.role !== "toolResult") return true;
    if (rowAt(state.failedCalls, callIdOf, message.call) !== undefined) continue;
    if (!mayHaveDropped(state.droppedRecords, callKey(message.call))) return true;
    uncertain = true;
  }
  if (uncertain) throw fence("read pi-envoy.answers (whether a call before the cut failed)");
  return false;
}

/**
 * Keep bounded positions, records and Stop state. Records retain their complete snapshots, but
 * only the newest suffix fitting 32 records and 96 KiB of JSON is stored. A dropped anchor fences
 * through the same filter as a count eviction; no snapshot is reinterpreted as a legacy record.
 * Outstanding withdrawals fit in 256 ids and 16 KiB of JSON. Overflow stores only a fence flag:
 * no withdrawal read can mistake a truncated set for the full set. A full fold is never bounded,
 * so it restores every id, including later deliveries that clear a withdrawal.
 * Version 3 also keeps target identities and final outcomes, including unanchored records.
 */
export function answersReducer(
  fence: HistoryFence
): SessionReducer<AnswersState, AnswersOnBranch, AnswersQuery> {
  return {
    id: "pi-envoy.answers",
    version: 3,
    scope: "path",
    retains: `the newest 128 JSON-stable message positions, a fence for other position values, the newest suffix of at most 32 complete answers records and 98304 JSON bytes, failed calls those positions name, complete outstanding Stop ids and target identities/final outcomes each up to 256 ids and 16384 JSON bytes or an overflow fence, and two of ${DROPPED_KEYS_FORMAT}: older positions; older anchors and failed calls`,
    init: () => ({
      messages: [],
      records: [],
      failedCalls: [],
      droppedPositions: "",
      droppedRecords: "",
      uncertainPositions: false,
      withdrawn: [],
      withdrawalsDropped: false,
      targeted: [],
      targetsDropped: false,
    }),
    step(state, entry: HostEntry) {
      const message = entryMessage(entry);
      if (message !== undefined) {
        for (const call of failedCalls(message)) {
          if (rowAt(state.failedCalls, callIdOf, call) === undefined)
            pushRow(state.failedCalls, call);
        }
        state.messages.push({
          id: "id" in entry ? String(entry.id) : "",
          role: message.role,
          timestamp: message.timestamp,
          failed:
            message.role === "assistant" &&
            (message.stopReason === "error" || message.stopReason === "aborted"),
          call: String(message.toolCallId),
        });
      }
      const record = customEntryData(entry, ANSWERS_SENT_ENTRY);
      if (isAnswersSent(record)) {
        state.records.push(record);
        if (!state.targetsDropped) {
          for (const fact of targetFacts([record])) {
            const index = state.targeted.findIndex((item) => item.id === fact.id);
            if (index === -1) state.targeted.push(fact);
            else if (fact.ended) state.targeted[index] = fact;
          }
        }
      }
      const change = withdrawalChange(entry);
      if (change === undefined || state.withdrawalsDropped) return;
      if ("delivered" in change) {
        const at = state.withdrawn.indexOf(change.delivered);
        if (at !== -1) state.withdrawn.splice(at, 1);
        return;
      }
      for (const id of change.withdrawn) {
        if (!state.withdrawn.includes(id)) state.withdrawn.push(id);
      }
    },
    bound(state) {
      let uncertainPositions = state.uncertainPositions;
      const messages = state.messages.slice(-POSITION_KEYS_KEPT).map((message) => {
        if (stablePositionValue(message.role) && stablePositionValue(message.timestamp))
          return message;
        // Object identity and non-finite numbers do not survive JSON. Do not turn their match
        // into an absent position after resume; a position query loads the original entries.
        uncertainPositions = true;
        return { ...message, role: undefined, timestamp: undefined };
      });
      // A failed call matters only to a result position a later read walks: a retained one, or
      // one written after the cut, which may name a call that failed before it.
      const named = new Set<string>();
      for (const message of messages) {
        if (message.role === "toolResult") named.add(message.call);
      }
      const failedCalls: string[] = [];
      let firstRecord = state.records.length;
      let recordBytes = 2; // JSON array brackets.
      const oldest = Math.max(0, state.records.length - ANSWER_RECORDS_KEPT);
      for (let index = state.records.length - 1; index >= oldest; index--) {
        const record = state.records[index];
        if (record === undefined) continue;
        const bytes = Buffer.byteLength(JSON.stringify(record), "utf8");
        const separator = firstRecord === state.records.length ? 0 : 1;
        if (recordBytes + separator + bytes > ANSWER_RECORD_BYTES) break;
        recordBytes += separator + bytes;
        firstRecord = index;
      }
      const dropped = state.records.slice(0, firstRecord).map((record) => anchorKey(record.after));
      for (const call of state.failedCalls) {
        if (named.has(call)) failedCalls.push(call);
        else dropped.push(callKey(call));
      }
      const withdrawalsDropped =
        state.withdrawalsDropped ||
        state.withdrawn.length > WITHDRAWN_IDS_KEPT ||
        Buffer.byteLength(JSON.stringify(state.withdrawn), "utf8") > WITHDRAWN_IDS_BYTES;
      const targetsDropped =
        state.targetsDropped ||
        state.targeted.length > WITHDRAWN_IDS_KEPT ||
        Buffer.byteLength(JSON.stringify(state.targeted), "utf8") > WITHDRAWN_IDS_BYTES;
      return {
        messages,
        uncertainPositions,
        records: state.records.slice(firstRecord),
        failedCalls,
        droppedPositions: withDropped(
          state.droppedPositions,
          state.messages
            .slice(0, -POSITION_KEYS_KEPT)
            .map((message) => positionKey(message.role, message.timestamp))
        ),
        droppedRecords: withDropped(state.droppedRecords, dropped),
        withdrawn: withdrawalsDropped ? [] : [...state.withdrawn],
        withdrawalsDropped,
        targeted: targetsDropped ? [] : [...state.targeted],
        targetsDropped,
      };
    },
    read(state, _now, query) {
      if (state.withdrawalsDropped) {
        throw fence(
          "read pi-envoy.answers (Stop withdrawals exceeded the stored id or byte bound)"
        );
      }
      if (state.targetsDropped) {
        throw fence("read pi-envoy.answers (target metadata exceeded the stored id or byte bound)");
      }
      for (const message of query.messages) {
        if (mayHaveDropped(state.droppedRecords, anchorKey(messageKey(message)))) {
          throw fence("read pi-envoy.answers (an answer anchor before its retained records)");
        }
      }
      let position: BranchPosition = { at: "absent" };
      const last = query.messages.at(-1);
      if (
        query.position &&
        typeof last === "object" &&
        last !== null &&
        "role" in last &&
        "timestamp" in last
      ) {
        if (state.uncertainPositions) {
          throw fence("read pi-envoy.answers (a position value not preserved by JSON)");
        }
        const found = state.messages.findLastIndex(
          (message) => message.role === last.role && message.timestamp === last.timestamp
        );
        if (found !== -1) {
          position = laterThan(state, found, fence)
            ? { at: "before" }
            : { at: "last", tip: state.messages.at(-1)?.id ?? "" };
        } else if (mayHaveDropped(state.droppedPositions, positionKey(last.role, last.timestamp))) {
          throw fence("read pi-envoy.answers (a request position before its retained positions)");
        }
      }
      return {
        position,
        records: anchoredIn(query.messages, state.records),
        withdrawn: new Set(state.withdrawn),
        ...(state.targeted.length === 0 ? {} : { targeted: state.targeted }),
      };
    },
    validate: (state): state is AnswersState =>
      typeof state === "object" &&
      state !== null &&
      "uncertainPositions" in state &&
      typeof state.uncertainPositions === "boolean" &&
      "messages" in state &&
      Array.isArray(state.messages) &&
      state.messages.every(
        (message: unknown) =>
          typeof message === "object" &&
          message !== null &&
          "id" in message &&
          typeof message.id === "string" &&
          "failed" in message &&
          typeof message.failed === "boolean" &&
          "call" in message &&
          typeof message.call === "string"
      ) &&
      "records" in state &&
      Array.isArray(state.records) &&
      state.records.every(isAnswersSent) &&
      "failedCalls" in state &&
      isTexts(state.failedCalls) &&
      "droppedPositions" in state &&
      isDroppedKeys(state.droppedPositions) &&
      "droppedRecords" in state &&
      isDroppedKeys(state.droppedRecords) &&
      "withdrawn" in state &&
      isTexts(state.withdrawn) &&
      "withdrawalsDropped" in state &&
      typeof state.withdrawalsDropped === "boolean" &&
      "targeted" in state &&
      Array.isArray(state.targeted) &&
      state.targeted.every(
        (item: unknown) =>
          typeof item === "object" &&
          item !== null &&
          "id" in item &&
          typeof item.id === "string" &&
          "ended" in item &&
          typeof item.ended === "boolean"
      ) &&
      "targetsDropped" in state &&
      typeof state.targetsDropped === "boolean",
  };
}

interface TakeRow {
  readonly session: string;
  readonly id: string;
  readonly key?: string;
}

interface TakesState {
  rows: TakeRow[];
  dropped: string;
}

interface TakesQuery {
  readonly session: string;
  readonly ids: readonly string[];
  readonly messages: readonly unknown[];
}

/** Takes are file-scoped, unlike answers anchors and Stop: a tree navigation does not undo
 *  delivery. Store a bounded suffix; a query naming an evicted id or turn loads full history. */
export function answersTakesReducer(
  fence: HistoryFence
): SessionReducer<TakesState, SessionTakes, TakesQuery> {
  return {
    id: "pi-envoy.answers-takes",
    version: 1,
    scope: "file",
    retains: `the newest take rows fitting 256 rows and 16384 JSON bytes, with ${DROPPED_KEYS_FORMAT} for older Dispatch ids and turn keys`,
    init: () => ({ rows: [], dropped: "" }),
    step(state, entry) {
      const data = customEntryData(entry, MESSAGE_TAKEN_ENTRY);
      const session =
        typeof data === "object" &&
        data !== null &&
        "session_id" in data &&
        typeof data.session_id === "string"
          ? data.session_id
          : "";
      // Reuse the take reader on this one new entry, never on the session's whole history.
      const takes = sessionTakes([entry], session);
      for (const id of takes.taken) {
        const keys = [...takes.byMessage].filter(([, ids]) => ids.has(id)).map(([key]) => key);
        if (keys.length === 0) state.rows.push({ session, id });
        else for (const key of keys) state.rows.push({ session, id, key });
      }
    },
    bound(state) {
      let first = state.rows.length;
      let bytes = 2;
      const oldest = Math.max(0, first - WITHDRAWN_IDS_KEPT);
      for (let index = first - 1; index >= oldest; index--) {
        const row = state.rows[index];
        if (row === undefined) continue;
        const size =
          Buffer.byteLength(JSON.stringify(row), "utf8") + (first === state.rows.length ? 0 : 1);
        if (bytes + size > WITHDRAWN_IDS_BYTES) break;
        bytes += size;
        first = index;
      }
      return {
        rows: state.rows.slice(first),
        dropped: withDropped(
          state.dropped,
          state.rows
            .slice(0, first)
            .flatMap((row) =>
              row.key === undefined ? [`id:${row.id}`] : [`id:${row.id}`, `key:${row.key}`]
            )
        ),
      };
    },
    read(state, _now, query) {
      const taken = new Set<string>();
      const byMessage = new Map<string, Set<string>>();
      for (const row of state.rows) {
        if (row.session !== "" && row.session !== query.session) continue;
        taken.add(row.id);
        if (row.key !== undefined) {
          const ids = byMessage.get(row.key) ?? new Set<string>();
          ids.add(row.id);
          byMessage.set(row.key, ids);
        }
      }
      if (
        query.ids.some((id) => !taken.has(id) && mayHaveDropped(state.dropped, `id:${id}`)) ||
        query.messages.some((message) =>
          mayHaveDropped(state.dropped, `key:${messageKey(message)}`)
        )
      ) {
        throw fence("read pi-envoy.answers-takes (a take before the retained rows)");
      }
      return { taken, byMessage };
    },
    validate: (state): state is TakesState =>
      typeof state === "object" &&
      state !== null &&
      "dropped" in state &&
      isDroppedKeys(state.dropped) &&
      "rows" in state &&
      Array.isArray(state.rows) &&
      state.rows.every(
        (row: unknown) =>
          typeof row === "object" &&
          row !== null &&
          "id" in row &&
          typeof row.id === "string" &&
          "session" in row &&
          typeof row.session === "string" &&
          (!("key" in row) || row.key === undefined || typeof row.key === "string")
      ),
  };
}
