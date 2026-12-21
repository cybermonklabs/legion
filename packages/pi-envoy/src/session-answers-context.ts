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
  type BranchPosition,
  branchPosition,
  entryMessage,
  failedCalls,
  isHandoffPrompt,
  isPerRequestMessage,
  isSideTurn,
  leadingText,
  messageKey,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { customEntries, customEntryData } from "@legion/pi-shared/custom-entry";
import {
  DROPPED_KEYS_FORMAT,
  DROPPED_MESSAGE_KEYS_FORMAT,
  DROPPED_POSITIONS_FORMAT,
  type DroppedMessageKeys,
  type DroppedPositions,
  isDroppedKeys,
  isDroppedMessageKeys,
  isDroppedPositions,
  mayHaveDropped,
  mayHaveDroppedMessageKey,
  mayHaveDroppedPosition,
  NO_DROPPED_MESSAGE_KEYS,
  withDropped,
  withDroppedMessageKeys,
  withDroppedPositions,
} from "@legion/pi-shared/dropped-keys";
import type {
  HistoryFence,
  HostEntry,
  SessionContext,
  SessionReducer,
  SessionTranscriptStorage,
} from "@legion/pi-shared/pi-types";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import { pushRow, rowAt } from "./keyed-rows";
import { answersDelta, emptyAnswersUpdate, wasReadCut } from "./session-answers-delta";
import { withdrawalChange, withdrawnMessages } from "./stop-withdrawn";
import {
  MESSAGE_TAKEN_ENTRY,
  NO_TAKES,
  newInputMessages,
  type SessionTakes,
  sessionTakes,
} from "./untaken-messages";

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

/** The historical answers a request needs: its position on the branch; every valid answers
 *  record of the branch whose anchor (`after`) is the `messageKey` of one of the request's
 *  messages, in branch order: the only records `rebuilt` places; and the message ids the branch's
 *  Stop records withdrew that no later tagged user turn delivered (`withdrawnMessages`), which no
 *  list the request carries may show. No transcript is reconstructed from reducer state. */
export interface AnswersOnBranch {
  readonly position: BranchPosition;
  readonly records: readonly AnswersSent[];
  readonly withdrawn: ReadonlySet<string>;
  /** The target identity and final outcome every list of the branch, anchored or not, gives
   *  each Dispatch id the decision checks (`factIds`), by id; absent where it checks none. */
  readonly targeted?: readonly TargetFact[];
  /** Set where `targeted`, a read of every target fact, holds only the facts the reducer's window
   *  keeps: a target was displaced, so a fact may lack an outcome or a list's targeted marking a
   *  full read gives. Only the request's first branch read asks for every fact. */
  readonly incomplete?: true;
}

/** The records of `records` whose anchor one of `messages` holds, in their order. */
function anchoredIn(messages: readonly unknown[], records: readonly AnswersSent[]): AnswersSent[] {
  const keys = new Set(messages.map(messageKey));
  return records.filter((record) => keys.has(record.after));
}

/** Independent full-history reference for the answers reducer, read for `messages` and the
 *  message ids the request's read lists (`AnswersQuery.listed`). */
export function onWholeBranch(
  branch: readonly unknown[],
  messages: readonly unknown[],
  listed?: readonly string[] | "every"
): AnswersOnBranch {
  const records = customEntries(branch, ANSWERS_SENT_ENTRY).filter(isAnswersSent);
  const anchored = anchoredIn(messages, records);
  const targeted =
    listed === undefined ? [] : factsOf(targetFacts(records), factIds(anchored, listed));
  return {
    position: branchPosition(messages, branch),
    records: anchored,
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

/** The Dispatch ids of the message items `snapshot` lists. */
function listedMessages(snapshot: SessionAnswersSnapshot | undefined): string[] {
  return (snapshot?.items ?? []).flatMap((item) => (item.kind === "message" ? [item.id] : []));
}

/**
 * The Dispatch ids whose target facts a request's decision checks (`takeGate`): `listed`, those of
 * its own read, which a legacy record's stand-in (`standIn`) carries too, and those of every
 * message each of `records`, the anchored ones, lists, by its snapshot (`markedTargeted`) or its
 * words (`takenSent`); every id (`"every"`) where `listed` asks for every one, or where one of the
 * records is a list with neither, which `takenSent` checks against every target of the branch.
 */
function factIds(
  records: readonly AnswersSent[],
  listed: readonly string[] | "every"
): ReadonlySet<string> | "every" {
  if (listed === "every") return "every";
  const ids = new Set(listed);
  for (const sent of records) {
    if (sent.snapshot !== undefined) {
      for (const id of listedMessages(sent.snapshot)) ids.add(id);
    } else if (sent.words !== undefined) {
      for (const word of sent.words) {
        const item = decodeSessionAnswerWord(word);
        if (item?.kind === "message" && item.id !== undefined) ids.add(item.id);
      }
    } else if (isList(sent.blocks[0])) {
      return "every";
    }
  }
  return ids;
}

/** The facts of `facts` that `ids` names, as an answer gives them: by id, whatever order the
 *  facts were kept in. */
function factsOf(facts: readonly TargetFact[], ids: ReadonlySet<string> | "every"): TargetFact[] {
  return facts
    .filter((fact) => ids === "every" || ids.has(fact.id))
    .map(({ id, ended }) => ({ id, ended }))
    .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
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

/** The records written by a copy applying the take rule. */
function ownRecords(records: readonly AnswersSent[]): AnswersSent[] {
  return records.filter((sent) => sent.taken_rule === true);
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
  records: readonly AnswersSent[],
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

/** Suppress answers addressed to another session, including a list an older handler placed.
 *  `records` are the answers records the session's answers reducer anchors in `messages`. */
export function withoutSessionAnswers(
  messages: readonly unknown[],
  records: readonly AnswersSent[]
): unknown[] | undefined {
  let clean = withoutPlacedLists(messages, records);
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
  readonly targeted: ReadonlyMap<string, boolean>;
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
 *  Its placed bytes are safe even when its records cannot recover that decision. Preserve
 *  structured sources only on an exact match; a later Stop omits an unverifiable list. Where the
 *  request ends, the records anchored in it and the Stop state come from the answers reducer, as
 *  the request's own decision reads them: a conversion up to a remote compaction's cut is no
 *  main-loop request, and a request whose host left the session changes no projection. */
function rememberDecided(
  messages: readonly unknown[],
  request: SessionAnswersRequest
): undefined | Promise<undefined> {
  const last = projections.get(request.session);
  if (last?.id === request.id && (last.input === messages || last.output === messages)) {
    return undefined;
  }
  const reading = request.branch(messages, true);
  if (reading instanceof Promise) return reading.then(() => rememberDecided(messages, request));
  if (reading === undefined || reading.position.at === "before") return undefined;
  const recorded = reading.records;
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
    withdrawn: reading.withdrawn,
    input: messages,
    output: messages,
  });
  return undefined;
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
 * With a take gate, each is rebuilt without a message Stop withdrew (`safeSent`), and then
 * without a targeted message the list holds back (`takenSent`); a legacy record neither can
 * rebuild is left out, and `omitted` says why (`LegacyOmission`). Without a gate, `recorded`
 * is the main request's already-safe projection and `withdrawn` contains only newer Stops:
 * keep its bytes, or omit an affected list rather than rerender a larger cut.
 */
function rebuilt(
  messages: readonly unknown[],
  recorded: readonly AnswersSent[],
  withdrawn: ReadonlySet<string>,
  carried: CarriedAnswers | undefined,
  gate: TakeGate | undefined
):
  | {
      readonly messages: unknown[];
      readonly present: readonly AnswersSent[];
      readonly visible: readonly AnswersSent[];
      readonly omitted: LegacyOmission | undefined;
      readonly records: readonly AnswersSent[];
    }
  | undefined {
  if (recorded.length === 0) return undefined;
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) lastAt.set(messageKey(message), index);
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
 * message the branch records (`records`) whose anchor the request holds is rebuilt where it went,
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
  records: readonly AnswersSent[],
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
  older: OlderCopies,
  takes: SessionTakes
): unknown[] | undefined {
  const all = onBranch.records;
  const stripped = withoutPlacedLists(messages, all);
  const conversation = stripped ?? messages;
  const records = older.alongOlder || stripped !== undefined ? ownRecords(all) : all;
  const withdrawn = onBranch.withdrawn;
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
  const gate = takeGate(conversation, carried, records, takes, onBranch.targeted);
  const result = compacting
    ? whileCompacting(
        conversation,
        takenOnly(withoutWithdrawn(current, withdrawn), gate),
        request,
        withdrawn
      )
    : withAnswersSent(conversation, records, current, request, withdrawn, gate, omittedLegacy);
  const output = result ?? stripped;
  if (output !== undefined) markDecided(output);
  return output;
}

export interface SessionAnswersRequest {
  /** What the request reads of the session's branch for `messages` (`AnswersOnBranch`), or
   *  undefined once the host is on another session than the one the request was built from
   *  (`id`), whose branch holds none of this request's answers messages. `withSessionAnswers`
   *  reads it before anything is recorded, with `position` true, for where the request ends
   *  (`branchPosition`; false for a request an older copy already gave its list), with every
   *  target fact (`listed` `"every"`), and again after the read, with `position` false and
   *  `listed`, the Dispatch ids of the message items the read lists (`AnswersQuery.listed`), once
   *  every earlier request of the session has decided, for every answers message an earlier
   *  request of the session sent (`ANSWERS_SENT_ENTRY`) and the target facts its decision checks.
   *  Undefined means the host left this session: the request then reads the session's stored
   *  transcript (`left`), and where nothing read it, decides from its first branch read, whose
   *  target facts cover whatever the read lists unless that read is `incomplete`, when the
   *  request carries no list (`decideAfterRead`). A side turn or the handoff reads it for no
   *  message, for the Stop withdrawals alone, and only where the main loop's last request sent a
   *  list (`withSentAnswersOnly`); a request another copy decided reads it, with `position` true,
   *  for that copy's output (`rememberDecided`). Neither reads the stored transcript (`left`):
   *  undefined leaves the side request's lists out, and the observed decision unrecorded. A read
   *  needing older entries either throws the canonical fence synchronously or returns the
   *  `readHistory` promise that loads them on its manager. After any load, every branch read
   *  runs again before the decision; Dispatch's read and every decision effect run only once. */
  readonly branch: (
    messages: readonly unknown[],
    position: boolean,
    listed?: readonly string[] | "every"
  ) => AnswersOnBranch | undefined | Promise<AnswersOnBranch | undefined>;
  /** The request's read of the session it was built from once `branch` gives undefined
   *  (`LeftSessionRead`). */
  readonly left?: LeftSessionRead;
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
 * `request.branch` gives undefined, and the request reads that session's stored transcript
 * (`LeftSessionRead`), else decides from the branch as it began, and the extension's `record`
 * writes nothing.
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
 *   holds: such a request reads no list and records nothing, and its own prompt stays last.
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
  return withAnswersContext(messages, request, ALONE);
}

/** `request.branch`, or once the host is on another session, the read of the session's stored
 *  transcript (`SessionAnswersRequest.left`). */
function branchRead(
  request: SessionAnswersRequest,
  messages: readonly unknown[],
  position: boolean,
  listed: readonly string[] | "every"
): AnswersOnBranch | undefined | Promise<AnswersOnBranch | undefined> {
  const reading = request.branch(messages, position, listed);
  return reading === undefined ? request.left?.answers({ messages, position, listed }) : reading;
}

/** Whether the request holds an anchor of a record an older copy wrote. */
function holdsOlderRecord(messages: readonly unknown[], records: readonly AnswersSent[]): boolean {
  const keys = new Set(messages.map(messageKey));
  return records.some((sent) => sent.taken_rule !== true && keys.has(sent.after));
}

/**
 * `messages` for a side turn or the handoff, which go out over the conversation the main loop
 * sent: its observed safe answers messages whose anchors the conversation holds, rebuilt where
 * they went with their bytes (`rebuilt`), and nothing more. Without them the request would change
 * bytes from the first of them on, and the provider would write the whole conversation after it
 * to its cache again. The request reads no list, appends nothing and records nothing,
 * so its own messages (a side turn's notice, history and prompt, or the handoff prompt) stay
 * last. Records alone cannot recover a legacy stand-in or a take decision made with
 * the main request's read metadata. Without an observed safe main projection, omit those lists.
 * New Stop records still apply, read as the main request reads them, from the answers reducer.
 * Where that Stop state cannot be read, the lists are left out.
 * The side history and an in-flight assistant never reopen an item the main request held back.
 * Undefined when the request holds no anchor or placed list.
 */
function withSentAnswersOnly(
  messages: readonly unknown[],
  request: SessionAnswersRequest
): unknown[] | undefined | Promise<unknown[] | undefined> {
  const own = sideTurnStart(messages) ?? messages.length - 1;
  const original = messages.slice(0, own);
  const stripped = withoutPlacedLists(original, [], true);
  const conversation = stripped ?? original;
  const last = projections.get(request.session);
  const projection = last?.id === request.id ? last : undefined;
  // The main loop's last request is what the provider cached: a compaction that started after it
  // changed nothing it sent, and one it was made under is in its projection already.
  let records = projection?.records ?? [];
  let changed: ReadonlySet<string> = new Set<string>();
  // Only a list can show a message a later Stop withdrew.
  if (records.some((sent) => isList(sent.blocks[0]))) {
    const reading = request.branch([], false);
    if (reading instanceof Promise) {
      return reading.then(() => withSentAnswersOnly(messages, request));
    }
    const withdrawn = reading?.withdrawn;
    if (withdrawn === undefined) {
      records = records.filter((sent) => !isList(sent.blocks[0]));
    } else {
      changed = new Set([...withdrawn].filter((id) => projection?.withdrawn.has(id) !== true));
    }
  }
  const sent = rebuilt(conversation, records, changed, undefined, undefined);
  if (sent === undefined && stripped === undefined) return undefined;
  return [...(sent?.messages ?? conversation), ...messages.slice(own)];
}

/** Read historical state before marking a request decided: a canonical fence has no effects.
 *  `earlier` is the request's first branch read where this decision begins after an await on it
 *  (`placedLegacy`'s cache read), when the host may have left the session since. */
function withAnswersContext(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  older: OlderCopies,
  earlier?: AnswersOnBranch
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
    if (privateDecided.has(messages)) return Promise.resolve(undefined);
    return Promise.resolve(withSentAnswersOnly(withoutTrailingAnswers, request)).then((sent) => {
      privateDecided.add(messages);
      markDecided(messages);
      const output =
        sent ?? (withoutTrailingAnswers === messages ? undefined : [...withoutTrailingAnswers]);
      if (output !== undefined) {
        privateDecided.add(output);
        markDecided(output);
      }
      return output;
    });
  }
  if (decided.has(messages)) {
    // Only a main-loop request's decision is one side turns repeat. A remote compaction's
    // conversion up to its cut, which another copy passed on unchanged, is none, and neither is
    // a request made while the host compacts, whose answers messages that copy did not place.
    return Promise.resolve(request.compacting() ? undefined : rememberDecided(messages, request));
  }
  const legacy = endsWithSessionAnswers(messages);
  const reading = branchRead(request, legacy ? messages.slice(0, -1) : messages, !legacy, "every");
  if (reading instanceof Promise) {
    return reading.then(() => withAnswersContext(messages, request, older, earlier));
  }
  // As in `decideAfterRead`: the host left after an incomplete first read, or the store failed to
  // give the left session's transcript, and nothing read it. As on `placedLegacy`'s path, the
  // request carries no list an older copy placed, the one it put last included.
  if (
    reading === undefined &&
    (earlier?.incomplete === true || request.left?.unreadable === true)
  ) {
    markDecided(messages);
    const records = earlier?.records ?? [];
    if (!legacy || olderCopyList(messages) === undefined) {
      return Promise.resolve(withoutPlacedLists(messages, records));
    }
    const clean = messages.slice(0, -1);
    return Promise.resolve(withoutPlacedLists(clean, records) ?? clean);
  }
  const branch = reading ?? NO_BRANCH;
  const olderList = legacy ? olderCopyList(messages) : undefined;
  if (olderList !== undefined && branch.withdrawn.size > 0) {
    const clean = messages.slice(0, -1);
    const decision = withAnswersContext(clean, request, {
      unsafeLegacy: older.unsafeLegacy || isList(olderList),
      alongOlder: true,
    });
    markDecided(messages);
    return decision.then((result) => result ?? clean);
  }
  if (!legacy) {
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
  return decideRequest(messages, request, legacy, branch, older);
}

/** What a request reads when the host is on another session. */
const NO_BRANCH: AnswersOnBranch = {
  position: { at: "absent" },
  records: [],
  withdrawn: new Set<string>(),
};

/** Continue once the branch has answered. */
async function decideRequest(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  legacy: boolean,
  branch: AnswersOnBranch,
  older: OlderCopies
): Promise<unknown[] | undefined> {
  markDecided(messages);
  if (legacy) return placedLegacy(messages, request, branch, older);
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
  const reading = branchRead(request, messages, false, listedMessages(carried?.snapshot));
  if (reading instanceof Promise) return reading.then(retry);
  // The host left the session and nothing read its stored transcript (`LeftSessionRead`), so its
  // history cannot be loaded here, and the first read's kept facts can lack the ended outcome or
  // the targeted marking of a fact the window displaced: a decision from them could hold back a
  // message the session took or show one it did not. Where the store failed to give that
  // transcript, the first read can also lack what the session wrote since, such as a Stop. The
  // request then carries no list, which shows neither.
  if (reading === undefined && (initial.incomplete === true || request.left?.unreadable === true)) {
    return undefined;
  }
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
 * Its structured source comes only from a local cache whose full re-render equals the list, and
 * with one, the list is the request's read by its items. Without one, this copy uses its ordinary
 * ordered read. After the cache await, every reducer read runs again before filtering and
 * recording. A Stop instead selects the ordinary read, as does a failure line beside newly
 * delivered input.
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
        (await withAnswersContext(
          clean,
          request,
          { unsafeLegacy: true, alongOlder: true },
          initial
        )) ?? clean
      );
    }
  }
  const finish = (): unknown[] | undefined | Promise<unknown[] | undefined> => {
    const reading = branchRead(request, clean, false, listedMessages(snapshot));
    if (reading instanceof Promise) return reading.then(finish);
    // As in `decideAfterRead`, no list from the kept facts alone or from a first read the store
    // could not bring up to date, and none an older copy placed.
    if (
      reading === undefined &&
      (initial.incomplete === true || request.left?.unreadable === true)
    ) {
      return withoutPlacedLists(clean, initial.records) ?? clean;
    }
    const branch = reading ?? initial;
    if (branch.withdrawn.size > 0) {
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
    const carried: CarriedAnswers = {
      text,
      reason,
      answered: reason === undefined && isList(text),
      ...(snapshot === undefined
        ? {}
        : { snapshot, ...sessionAnswersWindow(snapshot.items, snapshot.options.now) }),
    };
    return decide(
      clean,
      branch,
      carried,
      request,
      compacting,
      { unsafeLegacy: false, alongOlder: true },
      takes
    );
  };
  return finish();
}

/** The text of the list an older copy of this extension put last in `messages`, or undefined when
 *  their last message is no such list. The list a copy adds is stamped 0 (`isPerRequestMessage`);
 *  a person's own message quoting the marker is theirs, never moved. */
function olderCopyList(messages: readonly unknown[]): string | undefined {
  const last = messages.at(-1);
  return isPerRequestMessage(last) ? leadingText(last, "user") : undefined;
}

interface AnswerMessagePosition {
  id: string;
  role: unknown;
  timestamp: unknown;
  failed: boolean;
  call: string;
}

function isTargetFact(value: unknown): value is TargetFact {
  return (
    typeof value === "object" &&
    value !== null &&
    "id" in value &&
    typeof value.id === "string" &&
    "ended" in value &&
    typeof value.ended === "boolean"
  );
}

interface AnswersState {
  /** The positions, answers records and failed calls met since the cut: a record keeps none. */
  messages: AnswerMessagePosition[];
  records: AnswersSent[];
  failedCalls: string[];
  droppedPositions: DroppedPositions[];
  /** A dropped position held a value JSON does not keep, or its roles passed their bound. */
  uncertainPositions: boolean;
  droppedAnchors: DroppedMessageKeys;
  droppedCalls: string;
  /** Complete outstanding ids, or an empty list plus a fence once they passed their bound. */
  withdrawn: string[];
  withdrawalsDropped: boolean;
  /** The outstanding ids passed their id or byte bound at some entry; never cleared, so a fold
   *  from every entry and one on a record agree on `withdrawalsDropped`. */
  withdrawalsOverflowed: boolean;
  /** The window of target facts `step` keeps, the newest mentioned last, each holding only the
   *  mentions since its id last entered the window. */
  targeted: TargetFact[];
  /** Every target id the window displaced. */
  droppedTargets: string;
  /** Each fact the window displaced, in a state folded from `init()` alone: `bound` leaves it
   *  out, so a read past a record's bound answers from the full fold. */
  displacedTargets?: TargetFact[];
}

/** What a request reads of the answers reducer: its `messages`; whether it needs where the last
 *  of them sits on the branch (`position`), which an answer read without it holds `absent`, which
 *  no caller reads; and `listed`, the Dispatch ids of the message items the request's own read
 *  lists, or `"every"` for every target fact, for a read that decides takes, whose answer gives
 *  `targeted` (`factIds`). */
export interface AnswersQuery {
  readonly messages: readonly unknown[];
  readonly position: boolean;
  readonly listed?: readonly string[] | "every";
}

// Two fully reserved Stop batches (100 each), with headroom; cap bytes too, since ids are opaque.
const WITHDRAWN_IDS_KEPT = 256;
const WITHDRAWN_IDS_BYTES = 16 * 1024;
const TARGETS_KEPT = 256;
const TARGET_ID_BYTES = 16 * 1024;

const targetIdBytes = (id: string) => Buffer.byteLength(JSON.stringify(id), "utf8");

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
    if (!mayHaveDropped(state.droppedCalls, message.call)) return true;
    uncertain = true;
  }
  if (uncertain) throw fence("read pi-envoy.answers (whether a call before the cut failed)");
  return false;
}

/** The target facts a read for `listed` gives with `anchored`, the records it answers, and whether
 *  they may lack facts the window displaced (`AnswersOnBranch.incomplete`). A fold from `init()`
 *  merges them with the facts the window displaced. Any other state gives a read of every fact
 *  (`listed` `"every"`, the request's first) the kept facts, incomplete once a target was
 *  displaced; a read for the ids a request's lists name throws the fence where a fact the window
 *  displaced may make the answer differ from a full read's. */
function targetsRead(
  state: AnswersState,
  anchored: readonly AnswersSent[],
  listed: readonly string[] | "every",
  fence: HistoryFence
): { readonly facts: TargetFact[]; readonly incomplete: boolean } {
  const ids = factIds(anchored, listed);
  if (state.displacedTargets !== undefined) {
    const merged = new Map<string, boolean>();
    for (const fact of [...state.displacedTargets, ...state.targeted]) {
      merged.set(fact.id, merged.get(fact.id) === true || fact.ended);
    }
    return {
      facts: factsOf(
        [...merged].map(([id, ended]) => ({ id, ended })),
        ids
      ),
      incomplete: false,
    };
  }
  if (ids === "every") {
    const incomplete = state.droppedTargets !== "";
    if (incomplete && listed !== "every") {
      throw fence("read pi-envoy.answers (every target's outcome, after a target was displaced)");
    }
    return { facts: factsOf(state.targeted, ids), incomplete };
  }
  for (const id of ids) {
    const ended = state.targeted.find((row) => row.id === id)?.ended === true;
    if (!ended && mayHaveDropped(state.droppedTargets, id)) {
      throw fence("read pi-envoy.answers (a target's outcome the window displaced)");
    }
  }
  return { facts: factsOf(state.targeted, ids), incomplete: false };
}

/**
 * A record keeps no position, answers record or failed call. Of the dropped positions it keeps
 * each role's timestamp span (`DroppedPositions`): a request ends at the branch's last message or
 * one not yet written, both after the cut, so only a request that ends at a pre-cut message, a
 * reused or stamp-0 key among them, reads the history. Of the dropped records it keeps their
 * anchors' time span and filter (`DroppedMessageKeys`), and of the failed calls a filter of their
 * own. Outstanding withdrawals fit in 256 ids and 16 KiB of JSON; once they pass either, the
 * record stores only a fence flag, so no withdrawal read can mistake a truncated set for the full
 * set. `step` keeps the target facts of the 256 ids mentioned last within 16 KiB of ids, and puts
 * each id it displaces in a filter for good: an id mentioned again after that starts a fresh fact,
 * so a record built on the previous record holds the state a record built from every entry holds.
 * A read of a fact that has not ended and whose id the filter may hold throws the fence, and so
 * does a read of every fact once one was displaced, but for the request's first read (`listed`
 * `"every"`), which gets the kept facts marked incomplete; an ended fact answers alone. A full
 * fold keeps the displaced facts until `bound`, so it answers every read.
 */
export function answersReducer(
  fence: HistoryFence
): SessionReducer<AnswersState, AnswersOnBranch, AnswersQuery> {
  return {
    id: "pi-envoy.answers",
    version: 7,
    scope: "path",
    retains: `no message position, answers record or failed call; of the dropped positions, ${DROPPED_POSITIONS_FORMAT}, or a fence for a position value JSON does not keep; of the dropped answers records' anchors, ${DROPPED_MESSAGE_KEYS_FORMAT}; ${DROPPED_KEYS_FORMAT} of the dropped failed calls; complete outstanding Stop ids, or a fence for good once they passed 256 ids or 16384 JSON bytes; target identities and final outcomes of the ids mentioned last up to 256 ids and 16384 JSON bytes of ids, each since its id last entered that window, and ${DROPPED_KEYS_FORMAT} of every target id that window displaced`,
    init: () => ({
      messages: [],
      records: [],
      failedCalls: [],
      droppedPositions: [],
      uncertainPositions: false,
      droppedAnchors: NO_DROPPED_MESSAGE_KEYS,
      droppedCalls: "",
      withdrawn: [],
      withdrawalsDropped: false,
      withdrawalsOverflowed: false,
      targeted: [],
      droppedTargets: "",
      displacedTargets: [],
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
        const facts = targetFacts([record]);
        if (facts.length > 0) {
          let bytes = 0;
          for (const row of state.targeted) bytes += targetIdBytes(row.id);
          const displaced: TargetFact[] = [];
          for (const fact of facts) {
            const index = state.targeted.findIndex((row) => row.id === fact.id);
            if (index === -1) {
              state.targeted.push(fact);
              bytes += targetIdBytes(fact.id);
            } else {
              const ended = state.targeted.splice(index, 1)[0]?.ended === true || fact.ended;
              state.targeted.push({ id: fact.id, ended });
            }
            let first = 0;
            for (const row of state.targeted) {
              if (state.targeted.length - first <= TARGETS_KEPT && bytes <= TARGET_ID_BYTES) break;
              bytes -= targetIdBytes(row.id);
              first += 1;
            }
            if (first > 0) displaced.push(...state.targeted.splice(0, first));
          }
          if (displaced.length > 0) {
            state.droppedTargets = withDropped(
              state.droppedTargets,
              displaced.map(({ id }) => id)
            );
            state.displacedTargets?.push(...displaced);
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
      state.withdrawalsOverflowed ||=
        state.withdrawn.length > WITHDRAWN_IDS_KEPT ||
        Buffer.byteLength(JSON.stringify(state.withdrawn), "utf8") > WITHDRAWN_IDS_BYTES;
    },
    bound(state) {
      const positions = state.uncertainPositions
        ? undefined
        : withDroppedPositions(state.droppedPositions, state.messages);
      const withdrawalsDropped = state.withdrawalsDropped || state.withdrawalsOverflowed;
      return {
        messages: [],
        records: [],
        failedCalls: [],
        droppedPositions: positions ?? [],
        uncertainPositions: positions === undefined,
        droppedAnchors: withDroppedMessageKeys(
          state.droppedAnchors,
          state.records.map((record) => record.after)
        ),
        droppedCalls: withDropped(state.droppedCalls, state.failedCalls),
        withdrawn: withdrawalsDropped ? [] : [...state.withdrawn],
        withdrawalsDropped,
        withdrawalsOverflowed: state.withdrawalsOverflowed,
        targeted: [...state.targeted],
        droppedTargets: state.droppedTargets,
      };
    },
    read(state, _now, query) {
      if (state.withdrawalsDropped) {
        throw fence(
          "read pi-envoy.answers (Stop withdrawals exceeded the stored id or byte bound)"
        );
      }
      for (const message of query.messages) {
        if (mayHaveDroppedMessageKey(state.droppedAnchors, messageKey(message))) {
          throw fence("read pi-envoy.answers (an answer anchor before the cut)");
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
        } else if (mayHaveDroppedPosition(state.droppedPositions, last.role, last.timestamp)) {
          throw fence("read pi-envoy.answers (a request position before the cut)");
        }
      }
      const records = anchoredIn(query.messages, state.records);
      const { facts, incomplete } =
        query.listed === undefined
          ? { facts: [], incomplete: false }
          : targetsRead(state, records, query.listed, fence);
      return {
        position,
        records,
        withdrawn: new Set(state.withdrawn),
        ...(facts.length === 0 ? {} : { targeted: facts }),
        ...(incomplete ? { incomplete: true as const } : {}),
      };
    },
    validate: (state): state is AnswersState =>
      typeof state === "object" &&
      state !== null &&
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
      isDroppedPositions(state.droppedPositions) &&
      "uncertainPositions" in state &&
      typeof state.uncertainPositions === "boolean" &&
      "droppedAnchors" in state &&
      isDroppedMessageKeys(state.droppedAnchors) &&
      "droppedCalls" in state &&
      isDroppedKeys(state.droppedCalls) &&
      "withdrawn" in state &&
      isTexts(state.withdrawn) &&
      "withdrawalsDropped" in state &&
      typeof state.withdrawalsDropped === "boolean" &&
      "withdrawalsOverflowed" in state &&
      typeof state.withdrawalsOverflowed === "boolean" &&
      "targeted" in state &&
      Array.isArray(state.targeted) &&
      state.targeted.every(isTargetFact) &&
      "droppedTargets" in state &&
      isDroppedKeys(state.droppedTargets) &&
      (!("displacedTargets" in state) ||
        (Array.isArray(state.displacedTargets) && state.displacedTargets.every(isTargetFact))),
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
    version: 2,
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

/** The members of a session's manager a read of a session it left uses: Oh My Pi's
 *  `SessionManager.getLeftSessions` and `getStorage`, absent on a build before them. */
export type LeftSessionManager = Pick<
  SessionContext["sessionManager"],
  "getLeftSessions" | "getStorage"
>;

/** Oh My Pi's lock-free read of a stored transcript, the root exports `omp-host.d.ts` declares, and
 *  its count of whole reads by reason (`SessionManager.historyFallbacks`), where a read past a
 *  reducer's bound counts. */
export interface TranscriptReader {
  loadEntriesFromFile(filePath: string, storage: SessionTranscriptStorage): Promise<unknown[]>;
  migrateToCurrentVersion(entries: unknown[]): unknown;
  applyToolResultPrunes(entries: readonly unknown[]): unknown;
  applyEntryPatches(entries: readonly unknown[]): unknown;
  resolveSessionLeafId(entries: readonly unknown[]): string | null;
  readonly SessionManager: { readonly historyFallbacks: Record<string, number> };
}

interface LeftStates {
  readonly answers: AnswersState;
  readonly takes: TakesState;
}

/**
 * A request's read of the session it was built from, once the host serves another: the answers
 * and take states folded from every entry of that session's stored transcript, along the branch to
 * the leaf a resume of it opens at, so the request decides as a read of every entry does. Its
 * first answers or takes read reads the transcript and gives a promise of its answer; every read
 * after that settled answers at once, as the request's reads after a history load do. Oh My Pi
 * records each session a manager leaves with the file it left it at (`getLeftSessions`), and an
 * entry that lands in the session before the move is in that file by then: file storage writes an
 * append before it returns, and an indexed store's queued writes are waited for here (`drain`). An
 * entry written after the move lands in the session the host moved to. A read that finds the
 * transcript is a whole read past the reducers' bound, so it counts once per request in Oh My Pi's
 * whole reads by reason, as a history load for a read past the bound does; a store that fails to
 * give it counts under a reason of its own and leaves the read `unreadable`. Undefined where
 * nothing reads the left session (a session with no file or none written yet, a host without the
 * read) and where the read failed (`failed`).
 */
export class LeftSessionRead {
  readonly #manager: LeftSessionManager;
  readonly #id: string;
  readonly #answers: SessionReducer<AnswersState, AnswersOnBranch, AnswersQuery>;
  readonly #takes: SessionReducer<TakesState, SessionTakes, TakesQuery>;
  readonly #reader: TranscriptReader | undefined;
  readonly #failed: (error: unknown) => void;
  #loading: Promise<LeftStates | undefined> | undefined;
  #loaded: { readonly states: LeftStates | undefined } | undefined;
  #unreadable = false;

  constructor(options: {
    readonly manager: LeftSessionManager;
    readonly id: string;
    readonly answers: SessionReducer<AnswersState, AnswersOnBranch, AnswersQuery>;
    readonly takes: SessionReducer<TakesState, SessionTakes, TakesQuery>;
    readonly reader: TranscriptReader | undefined;
    readonly failed: (error: unknown) => void;
  }) {
    this.#manager = options.manager;
    this.#id = options.id;
    this.#answers = options.answers;
    this.#takes = options.takes;
    this.#reader = options.reader;
    this.#failed = options.failed;
  }

  /** Whether the left session's store failed to give its transcript: its `drain` or the load
   *  threw. The request then carries no list, as after an incomplete first read: the branch as it
   *  began lacks what the session wrote since, such as a later Stop. A transcript the store gave
   *  is never unreadable, whatever it holds. */
  get unreadable(): boolean {
    return this.#unreadable;
  }

  /** The answers read of the session the host left, or undefined where nothing read it. */
  answers(query: AnswersQuery): AnswersOnBranch | undefined | Promise<AnswersOnBranch | undefined> {
    const states = this.#read();
    return states instanceof Promise
      ? states.then((loaded) => this.#answersOf(loaded, query))
      : this.#answersOf(states, query);
  }

  /** The takes read of the session the host left, or undefined where nothing read it. */
  takes(query: TakesQuery): SessionTakes | undefined | Promise<SessionTakes | undefined> {
    const states = this.#read();
    return states instanceof Promise
      ? states.then((loaded) => this.#takesOf(loaded, query))
      : this.#takesOf(states, query);
  }

  #answersOf(states: LeftStates | undefined, query: AnswersQuery): AnswersOnBranch | undefined {
    return states === undefined ? undefined : this.#answers.read(states.answers, Date.now(), query);
  }

  #takesOf(states: LeftStates | undefined, query: TakesQuery): SessionTakes | undefined {
    return states === undefined ? undefined : this.#takes.read(states.takes, Date.now(), query);
  }

  #read(): LeftStates | undefined | Promise<LeftStates | undefined> {
    if (this.#loaded !== undefined) return this.#loaded.states;
    this.#loading ??= this.#fold().then(
      (states) => {
        this.#loaded = { states };
        return states;
      },
      (error: unknown) => {
        this.#failed(error);
        this.#loaded = { states: undefined };
        return undefined;
      }
    );
    return this.#loading;
  }

  async #fold(): Promise<LeftStates | undefined> {
    const reader = this.#reader;
    const storage = this.#manager.getStorage?.();
    if (reader === undefined || storage === undefined) return undefined;
    const file = await this.#leftFile();
    if (file === undefined) return undefined;
    let entries: unknown[];
    try {
      await storage.drain(file);
      entries = await reader.loadEntriesFromFile(file, storage);
    } catch (error) {
      this.#unreadable = true;
      this.#count(reader, "its stored transcript could not be read");
      throw error;
    }
    // A stored session holds its header at least. A session the host left before it wrote its
    // file (Oh My Pi writes none until an assistant message) is still listed under its path, and
    // the host's load gives no entries for a missing path: nothing to read.
    if (entries.length === 0) return undefined;
    this.#count(reader, "its stored transcript");
    try {
      reader.migrateToCurrentVersion(entries);
      reader.applyToolResultPrunes(entries);
      reader.applyEntryPatches(entries);
      const body = entries.filter(
        (entry): entry is HostEntry =>
          typeof entry === "object" && entry !== null && "type" in entry && entry.type !== "session"
      );
      const branch = branchTo(body, reader.resolveSessionLeafId(body));
      return {
        answers: foldReducer(
          this.#answers as SessionReducer<AnswersState, unknown, never>,
          [],
          branch
        ),
        takes: foldReducer(this.#takes as SessionReducer<TakesState, unknown, never>, body, branch),
      };
    } catch (error) {
      // Only a defect throws on a transcript the store gave; the count lets a check fail on it.
      this.#count(reader, "its stored transcript failed to fold");
      throw error;
    }
  }

  /** Counts this request's read in Oh My Pi's whole reads by reason, as a read past the reducers'
   *  bound: `what` says what it read. */
  #count(reader: TranscriptReader, what: string): void {
    const fallbacks = reader.SessionManager.historyFallbacks;
    const reason = `read ${this.#answers.id} and ${this.#takes.id} (a request whose host left the session: ${what})`;
    fallbacks[reason] = (fallbacks[reason] ?? 0) + 1;
  }

  /** The file the manager last left the session at. A resume records the session it left once
   *  its load has adopted the new id, a few promise turns after `getSessionId` names that id; one
   *  turn of the event loop is past them. */
  async #leftFile(): Promise<string | undefined> {
    const find = () =>
      this.#manager.getLeftSessions?.().findLast((left) => left.id === this.#id)?.file;
    const file = find();
    if (file !== undefined) return file;
    const turn = Promise.withResolvers<void>();
    setImmediate(turn.resolve);
    await turn.promise;
    return find();
  }
}

/** The entries from the root of `entries` to the one `leaf` names, root first. A parent chain that
 *  loops, which only a damaged file holds, ends once it has passed every entry. */
function branchTo(entries: readonly HostEntry[], leaf: string | null): HostEntry[] {
  const byId = new Map(entries.map((entry) => [entry.id, entry]));
  const branch: HostEntry[] = [];
  for (
    let entry = byId.get(leaf);
    entry !== undefined && branch.length < entries.length;
    entry = byId.get(entry.parentId)
  ) {
    branch.push(entry);
  }
  return branch.reverse();
}
