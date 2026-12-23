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
  sessionAnswerHeld,
  sessionAnswersAfterTakes,
  sessionAnswersChanged,
  sessionAnswersFailureLine,
  sessionAnswersPrintedTargeted,
  sessionAnswersReadLineFailure,
  sessionAnswersTextOrFailure,
  sessionAnswersWindow,
  sessionAnswersWithinWindow,
} from "@legion/envoy-client/session-answers";
import {
  branchPosition,
  isHandoffPrompt,
  isPerRequestMessage,
  isSideTurn,
  leadingText,
  messageKey,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { customEntries } from "@legion/pi-shared/custom-entry";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { readOnce } from "@legion/pi-shared/read-once";
import {
  COMMAND_RECEIPT_ENTRY,
  type CommandOutcome,
  type CommandReceipt,
  commandAddressKey,
  parseCommandReceipt,
  savedCommandOutcome,
} from "./dispatch-command-receipts";
import { NATIVE_WRITE_RECEIPT_ENTRY, parseNativeWriteReceipt } from "./native-write-receipts";
import { answersDelta, emptyAnswersUpdate, wasReadCut } from "./session-answers-delta";
import { withdrawnMessages } from "./stop-withdrawn";
import { newInputMessages, type SessionTakes, takeEntryMessages } from "./untaken-messages";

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

/** Older take-aware copies mark a private request decided while omitting every list. Only a
 *  copy that replays private requests can suppress another replay-capable copy. */
const PRIVATE_DECIDED_KEY: unique symbol = Symbol.for(
  "legion.pi-envoy.session-answers-private-requests.v1"
);
const privateGlobal = globalThis as typeof globalThis & {
  [PRIVATE_DECIDED_KEY]?: WeakSet<object>;
};
const privateDecided = privateGlobal[PRIVATE_DECIDED_KEY] ?? new WeakSet<object>();
privateGlobal[PRIVATE_DECIDED_KEY] = privateDecided;

/** Publish safe decisions to older copies too, so a later old handler cannot add an unsafe list.
 *  Never read the v1 marker as evidence that a request passed this version's take rule. */
function markDecided(messages: readonly unknown[]): void {
  decided.add(messages);
  legacyDecided.add(messages);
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

/** These requests have their own conversation, not a new row in the main live view. */
export function isPrivateContextRequest(messages: readonly unknown[]): boolean {
  return isSideTurn(messages) || isHandoffPrompt(messages);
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
  /** Structured source of the items in these blocks, used for Stop and take filtering. */
  readonly snapshot?: SessionAnswersSnapshot;
  /** Versions the notice invalidates. Absence from a cut read alone does not invalidate an item. */
  readonly invalidated?: readonly string[];
  /** Raw read cutoff in milliseconds; null when a cut read has no usable boundary. */
  readonly readCutoff?: number | null;
  /** Set on every record a copy that applies the take rule writes, and absent on an older copy's,
   *  which reads the record as any other and rebuilds its bytes. A request in which an older copy
   *  placed answers messages rebuilds only these (`ownRecords`). */
  readonly taken_rule?: true;
}

/** A targeted message item of an answers message sent, kept to what a take reads of it. */
type TargetedItem = Pick<SessionAnswer, "id" | "kind" | "targeted" | "command_outcome">;

/** What every request reads of an answers message sent: its entry, its anchor, whether a copy
 *  applying the take rule recorded it, and the targeted message items its list held. */
interface SentRecord {
  readonly entry: object;
  readonly after: string;
  readonly takenRule: boolean;
  readonly targeted: readonly TargetedItem[];
}

/** How many whole records `wholeRecord` keeps: more than a conversation holds the anchors of
 *  between two compactions. */
const WHOLE_RECORDS_KEPT = 64;

/** The whole records read last (`wholeRecord`), the newest used last. */
const wholeKept = new Map<object, AnswersSent>();

/** An `ANSWERS_SENT_ENTRY` entry's whole record, the one reader of its data: kept among the newest
 *  `WHOLE_RECORDS_KEPT` read, so a record read again is one that fell out of them, which a
 *  conversation that holds its anchor still uses only after a branch move back to it. */
function wholeRecord(entry: object): AnswersSent | undefined {
  let sent = wholeKept.get(entry);
  if (sent === undefined) {
    const data: unknown = Reflect.get(entry, "data");
    if (!isAnswersSent(data)) return undefined;
    sent = data;
  }
  wholeKept.delete(entry);
  wholeKept.set(entry, sent);
  for (const kept of wholeKept.keys()) {
    if (wholeKept.size <= WHOLE_RECORDS_KEPT) break;
    wholeKept.delete(kept);
  }
  return sent;
}

/** What every request reads of an `ANSWERS_SENT_ENTRY` entry's record, once per process: each
 *  request reads every record a long session holds, and Oh My Pi parses an older entry's data
 *  again on each access. */
const sentRecordOnce = readOnce((entry: object): SentRecord | undefined => {
  const data = wholeRecord(entry);
  if (data === undefined) return undefined;
  const targeted = (data.snapshot?.items ?? []).flatMap((item): TargetedItem[] =>
    item.kind === "message" && item.targeted === true
      ? [
          {
            id: item.id,
            kind: item.kind,
            targeted: item.targeted,
            ...(item.command_outcome === undefined
              ? {}
              : { command_outcome: item.command_outcome }),
          },
        ]
      : []
  );
  return { after: data.after, entry, takenRule: data.taken_rule === true, targeted };
});

function isAnswersSentEntry(entry: unknown): entry is object {
  return (
    typeof entry === "object" &&
    entry !== null &&
    "type" in entry &&
    entry.type === "custom" &&
    "customType" in entry &&
    entry.customType === ANSWERS_SENT_ENTRY
  );
}

/** Whether `entry` records an answers message sent, read once per process (`sentRecordOnce`). */
export function isAnswersSentRecord(entry: unknown): boolean {
  return isAnswersSentEntry(entry) && sentRecordOnce(entry) !== undefined;
}

/** The whole record of an answers message sent, for the one copy of it a reader sends
 *  (`wholeRecord`). */
export function answersSentRecord(entry: unknown): AnswersSent | undefined {
  return isAnswersSentEntry(entry) ? wholeRecord(entry) : undefined;
}

/** The answers records a session's branch holds, walked once as it grows. */
const answersEntries = grownWalk((entry) => (isAnswersSentEntry(entry) ? entry : undefined));

/** The answers messages `entries` record sent, in their order (`sentRecordOnce`). */
function sentRecords(entries: readonly unknown[]): SentRecord[] {
  const records: SentRecord[] = [];
  for (const entry of answersEntries(entries)) {
    const record = sentRecordOnce(entry);
    if (record !== undefined) records.push(record);
  }
  return records;
}

/** The whole records of those of `records` whose anchor `held` names: the records a request
 *  rebuilds where they went. */
function wholeRecords(
  records: readonly SentRecord[],
  held: (after: string) => boolean
): AnswersSent[] {
  const whole: AnswersSent[] = [];
  for (const { after, entry } of records) {
    if (!held(after)) continue;
    const sent = wholeRecord(entry);
    if (sent !== undefined) whole.push(sent);
  }
  return whole;
}

/** `records` without the answers messages sent that a copy applying the take rule did not record
 *  (`AnswersSent.taken_rule`): the branch's records as this copy would hold them had no older copy
 *  run beside it. */
function ownRecords(records: readonly SentRecord[]): SentRecord[] {
  return records.filter((sent) => sent.takenRule);
}

/** The sentence a full list or no-item list carries after its first block. */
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
export function isAnswersSent(data: unknown): data is AnswersSent {
  if (typeof data !== "object" || data === null) return false;
  if (!("after" in data) || typeof data.after !== "string") return false;
  if (!("blocks" in data) || !isTexts(data.blocks)) return false;
  const first = data.blocks[0];
  if (first === undefined || !isSessionAnswersText(first)) return false;
  if ("words" in data && data.words !== undefined && !isTexts(data.words)) return false;
  if ("invalidated" in data && data.invalidated !== undefined && !isTexts(data.invalidated)) {
    return false;
  }
  if (
    "readCutoff" in data &&
    data.readCutoff !== undefined &&
    data.readCutoff !== null &&
    (typeof data.readCutoff !== "number" || !Number.isFinite(data.readCutoff))
  ) {
    return false;
  }
  if (!("snapshot" in data) || data.snapshot === undefined) return true;
  return isSessionAnswersSnapshot(data.snapshot) && Number.isFinite(data.snapshot.options.now);
}

/** Remove host-added lists an earlier handler already rebuilt at recorded anchors. Rebuild them
 *  once from their durable records, where kind/id take filtering can run. A stamp-0 answers
 *  message at an ANSWERS_SENT_ENTRY anchor is a host slot, not a person's quoted list. A private
 *  request strips every such slot, including an unrecorded one an older handler placed. No item
 *  text is split or matched, and conversation messages retain their objects and order. */
function withoutPlacedLists(
  messages: readonly unknown[],
  records: readonly SentRecord[],
  privateRequest = false
): unknown[] | undefined {
  const anchors = privateRequest ? undefined : new Set(records.map((sent) => sent.after));
  if (anchors?.size === 0) return undefined;
  let anchor: string | undefined;
  let clean: unknown[] | undefined;
  for (const [index, message] of messages.entries()) {
    const text = leadingText(message, "user");
    if (
      (privateRequest || (anchor !== undefined && anchors?.has(anchor) === true)) &&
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

/** Whether each attempt of each message among the session's `entries` reached it.
 *
 *  An attempt did where its latest saved native write receipt (`NATIVE_WRITE_RECEIPT_ENTRY`) says
 *  the session wrote it, Dispatch holds its outcome, or the plugin holds it accepted for the host.
 *  A command submits no message, so once Pi has handed a command to the host and posted its reply,
 *  the plugin cancels that receipt (`NativeWriteReceipts.cancel`, in `runTypedInput`). An attempt
 *  that was a command is then read by its command receipts (`COMMAND_RECEIPT_ENTRY`), whose
 *  outcome is the latest one they saved (`savedCommandOutcome`): a reply the session posts at once
 *  saves it on the `reply-pending` receipt before the `answered` one, and a recovered reply on the
 *  `answered` one. An attempt whose outcome is `not_sent` did not reach the session, whatever its
 *  native receipt says: Pi never handed that command to the host, so nothing cancelled the
 *  receipt its accept saved `accepted`. An attempt whose latest command receipt says Dispatch
 *  holds its reply (`answered`) and whose outcome is `ran` or `refused` reached the session. A
 *  command with no outcome yet counts by its native receipt alone, and so does one whose final
 *  reply named none: the take the session recorded once Dispatch held that reply proves it reached
 *  the session (`stopWithdrawn`). */
function receiptsReached(entries: readonly unknown[]): Map<string, Map<number, boolean>> {
  const held = new Map<string, Map<number, boolean>>();
  const attemptsOf = (messageId: string): Map<number, boolean> => {
    const attempts = held.get(messageId) ?? new Map<number, boolean>();
    held.set(messageId, attempts);
    return attempts;
  };
  for (const data of customEntries(entries, NATIVE_WRITE_RECEIPT_ENTRY)) {
    const record = parseNativeWriteReceipt(data);
    if (record === undefined) continue;
    const { state } = record;
    const taken = state === "written" || state === "confirmed" || state === "accepted";
    attemptsOf(record.message_id).set(record.attempt, taken);
  }
  /** The latest command receipt of each attempt (`last`), and the latest outcome its receipts
   *  saved (`outcome`, `savedCommandOutcome`), which a receipt that saved none carries forward. */
  const commands = new Map<
    string,
    { readonly last: CommandReceipt; readonly outcome: CommandOutcome | undefined }
  >();
  for (const data of customEntries(entries, COMMAND_RECEIPT_ENTRY)) {
    const command = parseCommandReceipt(data);
    if (command === undefined) continue;
    const key = commandAddressKey(command);
    const outcome = savedCommandOutcome(command) ?? commands.get(key)?.outcome;
    commands.set(key, { last: command, outcome });
  }
  for (const { last, outcome } of commands.values()) {
    if (outcome === "not_sent") {
      attemptsOf(last.message_id).set(last.attempt, false);
    } else if (last.state === "answered" && (outcome === "ran" || outcome === "refused")) {
      attemptsOf(last.message_id).set(last.attempt, true);
    }
  }
  return held;
}

/** The messages a Stop withdrew among the session's `entries` that every automatic reference list
 *  leaves out (`withdrawnMessages`). A message stays listed where a take entry recorded in
 *  `entries` names it (`takeEntryMessages`), as a BTW's answer or a command's final reply that
 *  names no outcome leaves one, or where the saved receipts of an attempt of it the Stop did not
 *  withdraw say it reached the session (`receiptsReached`). `withdrawnMessages` asks of a message
 *  only while it is still withdrawn, so the take entries and the receipts are read at its first
 *  question, from the same `entries`, which nothing changes in between: a branch with no Stop
 *  entry reads none. */
function stopWithdrawn(entries: readonly unknown[]): ReadonlySet<string> {
  let taken: ReadonlySet<string> | undefined;
  let held: Map<string, Map<number, boolean>> | undefined;
  return withdrawnMessages(entries, (messageId, withdrawn) => {
    taken ??= takeEntryMessages(entries);
    if (taken.has(messageId)) return true;
    held ??= receiptsReached(entries);
    for (const [attempt, reached] of held.get(messageId) ?? []) {
      if (reached && !withdrawn.has(attempt)) return true;
    }
    return false;
  });
}

/** Suppress answers addressed to another session, including a list an older handler placed. */
export function withoutSessionAnswers(
  messages: readonly unknown[],
  entries: readonly unknown[]
): unknown[] | undefined {
  let clean = withoutPlacedLists(messages, sentRecords(entries));
  const current = clean ?? messages;
  if (endsWithSessionAnswers(current) && isPerRequestMessage(current.at(-1))) {
    clean = current.slice(0, -1);
  }
  markDecided(messages);
  if (clean !== undefined) markDecided(clean);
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

/** A filtered update keeps its scope and invalidations even if it can no longer show any items. */
function resent(sent: AnswersSent, filtered: CarriedAnswers | undefined): AnswersSent {
  const text =
    filtered?.text ??
    (sent.invalidated === undefined ? SESSION_ANSWERS_NO_ITEM : emptyAnswersUpdate(sent.blocks[0]));
  return {
    ...sent,
    blocks: [text, ...sent.blocks.slice(1)],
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
  readonly targeted: ReadonlyMap<string, TargetedItem>;
  readonly takes: () => SessionAnswersTakes;
}

/** The last main-loop decision's safe lists, not the raw records it rebuilt. A Stop or take can
 *  change an old list using metadata from that request's read without updating the old record.
 *  Side turns must repeat that decision, even when a streaming reply changes their new input.
 *  Keep one projection per session manager, shared between extension copies; an id change makes
 *  the previous session's projection inapplicable. */
const SENT_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-projection.v1");
interface SentProjection {
  readonly id: string;
  readonly records: readonly AnswersSent[];
  readonly withdrawn: ReadonlySet<string>;
  readonly input: readonly unknown[];
  readonly output: readonly unknown[];
}
const sentGlobal = globalThis as typeof globalThis & {
  [SENT_KEY]?: WeakMap<object, SentProjection>;
};
const projections = sentGlobal[SENT_KEY] ?? new WeakMap<object, SentProjection>();
sentGlobal[SENT_KEY] = projections;

/** Observe the output of a take-aware copy that decided the main request before this copy.
 *  Its placed bytes are safe even when the raw records cannot recover that decision. Preserve
 *  structured sources only on an exact match; a later Stop omits an unverifiable list. */
function rememberDecided(messages: readonly unknown[], request: SessionAnswersRequest): void {
  const last = projections.get(request.session);
  if (last?.id === request.id && (last.input === messages || last.output === messages)) return;
  const entries = request.branch() ?? [];
  const keys = new Set(messages.map(messageKey));
  const recorded = wholeRecords(sentRecords(entries), (anchor) => keys.has(anchor));
  const records: AnswersSent[] = [];
  let after: string | undefined;
  for (const message of messages) {
    const text = leadingText(message, "user");
    if (
      after !== undefined &&
      isPerRequestMessage(message) &&
      text !== undefined &&
      isSessionAnswersText(text) &&
      typeof message === "object" &&
      message !== null &&
      "content" in message &&
      Array.isArray(message.content)
    ) {
      const blocks = message.content.flatMap((block: unknown) =>
        typeof block === "object" &&
        block !== null &&
        "text" in block &&
        typeof block.text === "string"
          ? [block.text]
          : []
      ) as [string, ...string[]];
      const source = recorded.findLast(
        (sent) =>
          sent.after === after &&
          sent.blocks.length === blocks.length &&
          sent.blocks.every((block, index) => block === blocks[index])
      );
      records.push(source ?? { after, blocks });
      continue;
    }
    after = messageKey(message);
  }
  projections.set(request.session, {
    id: request.id,
    records,
    withdrawn: withdrawnMessages(entries),
    input: messages,
    output: messages,
  });
}

/** The take gate of a request carrying `messages`, with its read and recorded lists. A command
 *  any of those lists shows ended (`hasFinalCommandOutcome`) counts as taken in every list of the
 *  request. */
function takeGate(
  messages: readonly unknown[],
  carried: CarriedAnswers | undefined,
  records: readonly SentRecord[],
  request: SessionAnswersRequest
): TakeGate {
  const known: TargetedItem[] = (carried?.snapshot?.items ?? []).filter(
    (item) => item.kind === "message" && item.targeted === true
  );
  for (const sent of records) known.push(...sent.targeted);
  let takes: SessionAnswersTakes | undefined;
  return {
    targeted: new Map(known.map((item) => [item.id, item])),
    takes: () => {
      if (takes !== undefined) return takes;
      const recorded = request.takes();
      const ended = known.filter(hasFinalCommandOutcome);
      takes = {
        taken: new Set([...recorded.taken, ...ended.map((item) => item.id)]),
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

function eligibleForDelta(
  carried: CarriedAnswers | undefined,
  gate: TakeGate
): CarriedAnswers | undefined {
  const snapshot = carried?.snapshot;
  if (carried?.words === undefined || snapshot === undefined || gate.targeted.size === 0) {
    return carried;
  }
  let items: SessionAnswer[] | undefined;
  for (let i = 0; i < snapshot.items.length; i++) {
    const item = snapshot.items[i];
    if (item === undefined) continue;
    if (
      item.kind === "message" &&
      item.targeted === true &&
      sessionAnswerHeld(item, gate.takes())
    ) {
      items ??= snapshot.items.slice(0, i);
    } else {
      items?.push(item);
    }
  }
  if (items === undefined) return carried;
  const held = snapshot.items.length - items.length;
  const { options } = snapshot;
  const total = options.total;
  return {
    ...carried,
    ...sessionAnswersWindow(items, options.now),
    snapshot: {
      ...snapshot,
      items,
      options: total === undefined ? options : { ...options, total: Math.max(0, total - held) },
    },
  };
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
    const item = gate.targeted.get(id);
    return item !== undefined && sessionAnswerHeld(item, takes);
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
 * `messages` with every answers message the branch `entries` record (`ANSWERS_SENT_ENTRY`)
 * rebuilt from its blocks right after the last message whose `messageKey` is its `after`, several
 * after one message (a retried request's) in branch order, and those entries in branch order
 * (`present`); undefined when the request holds none of them. An entry whose message the request
 * no longer holds, because a compaction summarized it or the branch moved, is left out of both. An
 * entry whose data does not read as one (`isAnswersSent`) is passed over, with no error and no log:
 * that costs a byte change only after a change of the entry's shape, which takes a new custom type.
 * With a take gate, each is rebuilt without a message Stop withdrew (`safeSent`), and then
 * without a targeted message the list holds back (`takenSent`); a legacy record neither can
 * rebuild is left out, and `omitted` says why (`LegacyOmission`). Without a gate, `given` is the
 * main request's already-safe projection and `withdrawn` contains only newer Stops: keep its
 * bytes, or omit an affected list rather than rerender a larger cut.
 */
function rebuilt(
  messages: readonly unknown[],
  branchRecords: readonly SentRecord[],
  withdrawn: ReadonlySet<string>,
  carried: CarriedAnswers | undefined,
  gate: TakeGate | undefined,
  given?: readonly AnswersSent[]
):
  | {
      readonly messages: unknown[];
      readonly present: readonly AnswersSent[];
      readonly visible: readonly AnswersSent[];
      readonly omitted: LegacyOmission | undefined;
      readonly records: readonly AnswersSent[];
    }
  | undefined {
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) lastAt.set(messageKey(message), index);
  // Every record but those whose anchor the request holds is passed over below: only those are read
  // whole.
  const recorded = given ?? wholeRecords(branchRecords, (anchor) => lastAt.has(anchor));
  if (recorded.length === 0) return undefined;
  let lastOpaqueListToReplace = -1;
  if (gate !== undefined) {
    let structuredLater =
      hasStructuredSource(carried) && carried.text !== undefined && isList(carried.text);
    for (let i = recorded.length - 1; i >= 0; i--) {
      const sent = recorded[i];
      if (sent === undefined || !lastAt.has(sent.after) || !isList(sent.blocks[0])) continue;
      if (sent.snapshot !== undefined) structuredLater = true;
      else if (sent.words === undefined && structuredLater) {
        lastOpaqueListToReplace = i;
        break;
      }
    }
  }
  const after = new Map<number, AnswersSent[]>();
  const present: AnswersSent[] = [];
  const records: AnswersSent[] = [];
  let omitted: LegacyOmission | undefined;
  const visible: AnswersSent[] = [];
  for (const [recordIndex, recordedSent] of recorded.entries()) {
    const index = lastAt.get(recordedSent.after);
    if (
      index === undefined ||
      (recordIndex <= lastOpaqueListToReplace && isList(recordedSent.blocks[0]))
    ) {
      continue;
    }
    // Compare the read with what was sent, not with this request's sanitized rendering. The
    // removal still appends one new current list, even though no old list may repeat its body.
    present.push(recordedSent);
    // No take gate means these are the main request's already-safe bytes. A new Stop may
    // invalidate them, but never rerender a larger cut or restore an item that main held back.
    const replayInvalidatedByStop =
      gate === undefined &&
      isList(recordedSent.blocks[0]) &&
      withdrawn.size > 0 &&
      ((recordedSent.snapshot === undefined && recordedSent.words === undefined) ||
        hasWithdrawnWord(recordedSent, withdrawn));
    const withoutStop = replayInvalidatedByStop
      ? undefined
      : safeSent(recordedSent, withdrawn, carried);
    if (withoutStop === undefined) {
      omitted = "stop";
      continue;
    }
    const sent = gate === undefined ? withoutStop : takenSent(withoutStop, gate, carried);
    if (sent === undefined) {
      // Stop's cause, once set, stays the cause (`LegacyOmission`).
      omitted ??= "untaken";
      continue;
    }
    records.push(sent);
    const there = after.get(index);
    if (gate !== undefined) {
      visible.push(
        sent.words === recordedSent.words ? sent : { ...sent, words: recordedSent.words }
      );
    }
    if (there === undefined) after.set(index, [sent]);
    else there.push(sent);
  }
  if (present.length === 0) return undefined;
  const withSent: unknown[] = [];
  for (const [index, message] of messages.entries()) {
    withSent.push(message);
    for (const sent of after.get(index) ?? []) withSent.push(userTextMessage(...sent.blocks));
  }
  return { messages: withSent, present, visible, omitted, records };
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
  request: SessionAnswersRequest,
  withdrawn: ReadonlySet<string>
): unknown[] | undefined {
  const added = addedBlocks([], carried);
  tellFailure(carried, request, added !== undefined);
  const output = added === undefined ? undefined : [...messages, userTextMessage(...added)];
  projections.set(request.session, {
    id: request.id,
    records:
      added === undefined
        ? []
        : [
            {
              after: messageKey(messages.at(-1)),
              blocks: added,
              ...(carried?.words === undefined ? {} : { words: carried.words }),
              ...(carried?.snapshot === undefined ? {} : { snapshot: carried.snapshot }),
            },
          ],
    withdrawn,
    input: messages,
    output: output ?? messages,
  });
  return output;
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

function cutBoundary(source: SessionAnswersSnapshot): number | null {
  const at = Date.parse(source.items.at(-1)?.at ?? "");
  return Number.isNaN(at) ? null : at;
}

function extendsReadCoverage(
  present: readonly AnswersSent[],
  cutoff: number | null | undefined
): boolean {
  if (cutoff === null) return false;
  const last = present.findLast((sent) => isList(sent.blocks[0]));
  if (last?.readCutoff !== undefined) {
    return cutoff === undefined || last.readCutoff === null || cutoff < last.readCutoff;
  }
  // A record written before raw cutoffs did not preserve where a cut ended.
  return last?.snapshot !== undefined && wasReadCut(last.snapshot);
}

/**
 * `messages` for a main-loop request with `carried`, the read it is decided with, under the one
 * rule this copy's own reads and an older copy's list (`placedLegacy`) both follow. Every answers
 * message the branch `entries` record whose anchor the request holds is rebuilt where it went,
 * with its bytes (`rebuilt`), and one is appended after the last message only when the read shows
 * a change against them (`addedBlocks`):
 *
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
  records: readonly SentRecord[],
  read: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  withdrawn: ReadonlySet<string>,
  gate: TakeGate,
  omittedLegacy: LegacyOmission | undefined
): unknown[] | undefined {
  const carried = takenOnly(withoutWithdrawn(read, withdrawn), gate);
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
  const present = sent?.present ?? [];
  const visible = sent?.visible ?? [];
  const eligible = eligibleForDelta(current, gate);
  const full = addedBlocks(present, eligible);
  // A compaction can remove the full list while leaving a later update. Then the held update is
  // not a complete base, so add items its cut removed even when the read itself did not change.
  const missingBase =
    visible.some((sent) => isList(sent.blocks[0])) &&
    !visible.some((sent) => isList(sent.blocks[0]) && sent.blocks[1] === SESSION_ANSWERS_REPLACES);
  // Stop and take filtering can hide the oldest item Dispatch returned, not move the read's cut.
  const source = read?.snapshot;
  const cutoff = source !== undefined && wasReadCut(source) ? cutBoundary(source) : undefined;
  const rendersUpdate =
    (full !== undefined || missingBase) && eligible?.text !== undefined && isList(eligible.text);
  // A wider read can prove a removal even if the model's eligible words did not change.
  const removalsOnly =
    !rendersUpdate &&
    full === undefined &&
    (eligible?.text === undefined || isList(eligible.text)) &&
    extendsReadCoverage(present, cutoff);
  const delta =
    (rendersUpdate || removalsOnly) && eligible !== undefined && source !== undefined
      ? answersDelta(visible, eligible, SESSION_ANSWERS_REPLACES, {
          cutoff,
          rawItems: source.items,
          removalsOnly,
        })
      : undefined;
  const added = delta === null ? undefined : (delta?.blocks ?? full);
  tellFailure(carried, request, added !== undefined);
  const words = eligible?.words;
  const snapshot = delta?.snapshot ?? current?.snapshot;
  const record: AnswersSent | undefined =
    added === undefined
      ? undefined
      : {
          after: messageKey(messages.at(-1)),
          blocks: added,
          ...(words === undefined ? {} : { words }),
          ...(snapshot === undefined ? {} : { snapshot }),
          ...(delta === undefined || delta === null ? {} : { invalidated: delta.invalidated }),
          ...(cutoff === undefined ? {} : { readCutoff: cutoff }),
          taken_rule: true,
        };
  if (record !== undefined) request.record(record);
  const output =
    record === undefined
      ? sent?.messages
      : [...(sent?.messages ?? messages), userTextMessage(...record.blocks)];
  projections.set(request.session, {
    id: request.id,
    records: record === undefined ? (sent?.records ?? []) : [...(sent?.records ?? []), record],
    withdrawn,
    input: messages,
    output: output ?? messages,
  });
  return output;
}

/** How older copies of this extension took part in a request: `alongOlder`, one placed answers
 *  messages in it, which are taken off (`decide`); `unsafeLegacy`, this copy took off a list an
 *  older copy placed and no structured source stands in for it, so the request leaves it out
 *  unless its own read is such a source (`hasStructuredSource`), and tells the session why
 *  (`SessionAnswersRequest.legacyOmitted`). */
interface OlderCopies {
  readonly unsafeLegacy: boolean;
  readonly alongOlder: boolean;
}

/** A request no older copy of this extension took part in. */
const ALONE: OlderCopies = { unsafeLegacy: false, alongOlder: false };

/** `messages` decided with `carried`: through the compaction path (`whileCompacting`) when
 *  `compacting`, else through the rule over the answers messages the branch `entries` record
 *  (`withAnswersSent`), the only path that calls `entries`. `withSessionAnswers` hands it the
 *  branch read again after the read, once every earlier request of the session has decided
 *  (`decidedInTurn`); `placedLegacy`, which joins no such turn, the branch as it is. Each caller
 *  has read the record its takes come from ahead first (`request.readTakes`). The read, and
 *  each answers message sent before, goes on without the message items Stop withdrew, and
 *  without the people's targeted messages the list holds back (`takenOnly`, `takenSent`); an
 *  answers message sent before that shows neither keeps its bytes. A result is added to
 *  `decided`, so no other copy of this extension decides the request again. With
 *  `older.alongOlder`, or where the request holds answers messages an earlier handler placed at
 *  their records' anchors (`withoutPlacedLists`), an older copy runs beside this one: every
 *  answers message it placed is taken off, and the request rebuilds and compares with only the
 *  records this copy wrote (`ownRecords`), so it sends what this copy alone would send. The older
 *  copy's own records hold the people's targeted messages its reads gave, and its list after one
 *  of this copy's differs only by them, so neither is rebuilt. A list `older.unsafeLegacy` says
 *  was taken off with nothing in its place is left out for Stop where a Stop withdrew a message,
 *  and for a message the list holds back otherwise (`LegacyOmission`). */
function decide(
  messages: readonly unknown[],
  entries: () => readonly unknown[],
  carried: CarriedAnswers | undefined,
  request: SessionAnswersRequest,
  compacting: boolean,
  older: OlderCopies
): unknown[] | undefined {
  const all = entries();
  const records = sentRecords(all);
  const stripped = withoutPlacedLists(messages, records);
  const conversation = stripped ?? messages;
  const branch = older.alongOlder || stripped !== undefined ? ownRecords(records) : records;
  const withdrawn = stopWithdrawn(all);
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
  let omittedLegacy: LegacyOmission | undefined;
  if (older.unsafeLegacy && !hasStructuredSource(carried)) {
    omittedLegacy = withdrawn.size > 0 ? "stop" : "untaken";
  }
  const gate = takeGate(conversation, carried, branch, request);
  const result = compacting
    ? whileCompacting(
        conversation,
        takenOnly(withoutWithdrawn(current, withdrawn), gate),
        request,
        withdrawn
      )
    : withAnswersSent(conversation, branch, current, request, withdrawn, gate, omittedLegacy);
  const output = result ?? stripped;
  if (output !== undefined) markDecided(output);
  return output;
}

export interface SessionAnswersRequest {
  /** The session's branch entries (`sessionManager.getBranch`), or undefined once the host is on
   *  another session than the one the request was built from (`id`), whose branch holds none of
   *  this request's answers messages. `withSessionAnswers` reads it before the read, for where the
   *  request ends (`branchPosition`), and again after it, once every earlier request of the
   *  session has decided, for every answers message an earlier request of the session sent
   *  (`ANSWERS_SENT_ENTRY`); when the second read gives undefined, the request decides from the
   *  first. */
  readonly branch: () => readonly unknown[] | undefined;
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
  readonly takes: () => SessionTakes;
  /** Reads that record ahead of `takes`, a slice at a time, so that `takes` reads nothing back
   *  from the session store while the request decides (`readTakesAhead`). A request asks for it
   *  on more than one path; `withSessionAnswers` calls it once and answers each ask with that
   *  read. */
  readonly readTakes?: () => Promise<void>;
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
 * recorded (`withAnswersSent`). A read that shows a change appends a message after the last
 * conversation message: a full list when no earlier list remains, or new and changed items and
 * notices of removals when it does. A failure line follows a list once; the "no item" list
 * (`SESSION_ANSWERS_NO_ITEM`) follows when the final item was withdrawn inside the window.
 * Nothing else is appended: a failed read that gives the cached list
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
 * - a side turn or the handoff prompt with no observed safe answers message at an anchor it
 *   holds: such a request reads nothing and records nothing, and its own prompt stays last.
 *   Otherwise it repeats only the main request's safe messages (`withSentAnswersOnly`);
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
  const { readTakes } = request;
  if (readTakes === undefined) return withAnswersContext(messages, request, ALONE);
  let takesRead: Promise<void> | undefined;
  const once = () => {
    takesRead ??= readTakes();
    return takesRead;
  };
  return withAnswersContext(messages, { ...request, readTakes: once }, ALONE);
}

/** Whether `entries` record an answers message an older copy sent (no `taken_rule`) right after a
 *  message `messages` holds: one that copy rebuilds there on every request, and this one takes
 *  off without rebuilding (`decide`). */
function holdsOlderRecord(messages: readonly unknown[], records: readonly SentRecord[]): boolean {
  const keys = new Set(messages.map(messageKey));
  return records.some((sent) => !sent.takenRule && keys.has(sent.after));
}

/**
 * `messages` for a side turn or the handoff, which go out over the conversation the main loop
 * sent: its observed safe answers messages whose anchors the conversation holds, rebuilt where
 * they went with their bytes (`rebuilt`), and nothing more. Without them the request would change
 * bytes from the first of them on, and the provider would write the whole conversation after it
 * to its cache again. The request reads nothing, appends nothing and records nothing,
 * so its own messages (a side turn's notice, history and prompt, or the handoff prompt) stay
 * last. Raw old records alone cannot recover a legacy stand-in or a take decision made with
 * the main request's read metadata. Without an observed safe main projection, omit those lists.
 * New Stop records still apply, but the side history and an in-flight assistant never reopen
 * an item the main request held back. Undefined when the request holds no anchor or placed list.
 */
function withSentAnswersOnly(
  messages: readonly unknown[],
  request: SessionAnswersRequest
): unknown[] | undefined {
  const own = sideTurnStart(messages) ?? messages.length - 1;
  const original = messages.slice(0, own);
  const entries = request.branch() ?? [];
  const stripped = withoutPlacedLists(original, [], true);
  const conversation = stripped ?? original;
  const last = projections.get(request.session);
  const projection = last?.id === request.id ? last : undefined;
  const withdrawn = withdrawnMessages(entries);
  const changed = new Set([...withdrawn].filter((id) => projection?.withdrawn.has(id) !== true));
  // The main loop's last request is what the provider cached: a compaction that started after it
  // changed nothing it sent, and one it was made under is in its projection already.
  const records = projection?.records ?? [];
  const sent = rebuilt(conversation, [], changed, undefined, undefined, records);
  if (sent === undefined && stripped === undefined) return undefined;
  const output = [...(sent?.messages ?? conversation), ...messages.slice(own)];
  markDecided(output);
  return output;
}

/** The common request path, including an unsafe rendered list removed from an older copy, with
 *  what older copies of this extension did to it (`older`). */
async function withAnswersContext(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  // An older handler can leave its list after the private prompt. Remove it before classifying
  // the request: legacy recovery is a main-loop read/record path, never a side turn's.
  let withoutTrailingAnswers = messages;
  while (
    endsWithSessionAnswers(withoutTrailingAnswers) &&
    isPerRequestMessage(withoutTrailingAnswers.at(-1))
  ) {
    withoutTrailingAnswers = withoutTrailingAnswers.slice(0, -1);
  }
  if (isPrivateContextRequest(withoutTrailingAnswers)) {
    if (privateDecided.has(messages)) return undefined;
    privateDecided.add(messages);
    markDecided(messages);
    const sent = withSentAnswersOnly(withoutTrailingAnswers, request);
    const output =
      sent ?? (withoutTrailingAnswers === messages ? undefined : [...withoutTrailingAnswers]);
    if (output !== undefined) {
      privateDecided.add(output);
      markDecided(output);
    }
    return output;
  }
  if (decided.has(messages)) {
    // Only a main-loop request's decision is one side turns repeat. A remote compaction's
    // conversion up to its cut, which another copy passed on unchanged, is none, and neither is
    // a request made while the host compacts, whose answers messages that copy did not place.
    if (!request.compacting() && branchPosition(messages, request.branch() ?? []).at !== "before") {
      rememberDecided(messages, request);
    }
    return undefined;
  }
  markDecided(messages);
  if (endsWithSessionAnswers(messages)) return placedLegacy(messages, request, older.unsafeLegacy);
  const entries = request.branch() ?? [];
  const records = sentRecords(entries);
  const stripped = withoutPlacedLists(messages, records);
  if (stripped !== undefined) {
    // A list the older copy rebuilt from a record of its own goes with no list of this copy's in
    // its place, so a read with no structured source tells the session (`legacyOmitted`).
    const theirs = holdsOlderRecord(stripped, records);
    const along = { unsafeLegacy: older.unsafeLegacy || theirs, alongOlder: true };
    return (await withAnswersContext(stripped, request, along)) ?? stripped;
  }
  const position = branchPosition(messages, entries);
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
  const decision = decidedInTurn(messages, entries, earlier, previous, request, older);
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
 * session's request before it (`deciding`), have settled, whichever settles first, and the record
 * its takes come from has been read ahead (`request.readTakes`), with the branch read again then;
 * with `entries`, the branch as the request began, when the second read gives undefined because
 * the host is on another session. A read that throws still waits on `earlier` before this
 * decision fails with its error, so the request after it never decides ahead of the one before it.
 * `previous` is the session's conversion before this request (`conversions`): right after a remote
 * compaction's cut, the request goes through the compaction path.
 */
async function decidedInTurn(
  messages: readonly unknown[],
  entries: readonly unknown[],
  earlier: Promise<void> | undefined,
  previous: Conversion | undefined,
  request: SessionAnswersRequest,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  const [read] = await Promise.allSettled([request.read(), earlier]);
  if (read.status === "rejected") throw read.reason;
  await request.readTakes?.();
  const compacting = previous === "cut" || request.compacting();
  const branch = () => request.branch() ?? entries;
  return decide(messages, branch, read.value, request, compacting, older);
}

/**
 * `messages` for a request that ends with an answers message an older copy of this extension
 * placed (`endsWithSessionAnswers`): that message is taken off, and the request is decided as one
 * an older copy placed answers messages in (`decide`'s `older.alongOlder`), so every answers
 * message that copy placed is taken off and the request carries this copy's records and its read
 * as this copy alone would send them.
 *
 * A list's structured source is taken only from a local raw cache of the same session and
 * Dispatch URL whose re-render equals the whole list (`request.legacySnapshot`), and the host is
 * told which path ran (`legacyFallback`). With no such source, this copy's own ordered read decides
 * the request, and the list is left out unless that read stands in for it (`unsafeLegacy`). A
 * failure line names no message: it is the request's read, unless a Stop withdrew a message or
 * the request carries a person's message as its new input, when this copy's own read decides the
 * request. The failure a list's read line names is its read's reason
 * (`sessionAnswersReadLineFailure`), and a list with no read line ends the session's failure
 * episode.
 */
async function placedLegacy(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  unsafeLegacy: boolean
): Promise<unknown[] | undefined> {
  const last = messages.at(-1);
  const text = leadingText(last, "user");
  // A copy's added list is stamped 0 (`isPerRequestMessage`); a person's own message quoting the
  // marker is never moved.
  const added = isPerRequestMessage(last);
  if (text === undefined || !added) return undefined;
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
      const unsafe = { unsafeLegacy: true, alongOlder: true };
      return (await withAnswersContext(clean, request, unsafe)) ?? clean;
    }
    await request.readTakes?.();
  } else {
    // The Stop's withdrawals and the takes read the branch the read ahead has read.
    await request.readTakes?.();
    const withdrawn = stopWithdrawn(request.branch() ?? []);
    if (withdrawn.size > 0 || newInputMessages(clean, request.takes()).size > 0) {
      return (
        (await withAnswersContext(clean, request, { unsafeLegacy, alongOlder: true })) ?? clean
      );
    }
  }
  // Each path here has read the record its takes come from ahead: a list's once its snapshot was
  // found, a failure line's before its withdrawals and new input were read.
  const recorded = conversions.get(request.session);
  const compacting = (typeof recorded === "object" && recorded.afterCut) || request.compacting();
  const carried: CarriedAnswers = {
    text,
    reason,
    answered: reason === undefined && isList(text),
    ...(snapshot === undefined
      ? {}
      : { snapshot, ...sessionAnswersWindow(snapshot.items, snapshot.options.now) }),
  };
  const along = { unsafeLegacy: false, alongOlder: true };
  return decide(clean, () => request.branch() ?? [], carried, request, compacting, along);
}
