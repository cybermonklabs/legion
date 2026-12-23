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

const PRIVATE_DECIDED_KEY: unique symbol = Symbol.for(
  "legion.pi-envoy.session-answers-private-requests.v1"
);
const privateGlobal = globalThis as typeof globalThis & {
  [PRIVATE_DECIDED_KEY]?: WeakSet<object>;
};
const privateDecided = privateGlobal[PRIVATE_DECIDED_KEY] ?? new WeakSet<object>();
privateGlobal[PRIVATE_DECIDED_KEY] = privateDecided;

function markDecided(messages: readonly unknown[]): void {
  decided.add(messages);
  legacyDecided.add(messages);
}

function endsWithSessionAnswers(messages: readonly unknown[]): boolean {
  const text = leadingText(messages.at(-1), "user");
  return text !== undefined && isSessionAnswersText(text);
}

export function isPrivateContextRequest(messages: readonly unknown[]): boolean {
  return isSideTurn(messages) || isHandoffPrompt(messages);
}

type Conversion = "cut" | { readonly key: string | undefined; readonly afterCut: boolean };

const CONVERSIONS_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-conversions.v1");
const conversionsGlobal = globalThis as typeof globalThis & {
  [CONVERSIONS_KEY]?: WeakMap<object, Conversion>;
};
const conversions = conversionsGlobal[CONVERSIONS_KEY] ?? new WeakMap<object, Conversion>();
conversionsGlobal[CONVERSIONS_KEY] = conversions;

const DECIDING_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-deciding.v1");
const decidingGlobal = globalThis as typeof globalThis & {
  [DECIDING_KEY]?: WeakMap<object, Promise<void>>;
};
const deciding = decidingGlobal[DECIDING_KEY] ?? new WeakMap<object, Promise<void>>();
decidingGlobal[DECIDING_KEY] = deciding;

export interface CarriedAnswers {
  readonly text: string | undefined;
  readonly words?: readonly string[] | undefined;
  readonly since?: string | undefined;
  readonly reason?: string | undefined;
  readonly answered?: boolean | undefined;
  readonly omittedAtCut?: boolean | undefined;
  readonly snapshot?: SessionAnswersSnapshot;
}

type ShownAnswers = CarriedAnswers & { readonly text: string };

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

export const ANSWERS_SENT_ENTRY = "envoy-answers-sent";

export interface AnswersSent {
  readonly after: string;
  readonly blocks: readonly [string, ...string[]];
  readonly words?: readonly string[];
  readonly snapshot?: SessionAnswersSnapshot;
  readonly invalidated?: readonly string[];
  readonly readCutoff?: number | null;
  readonly taken_rule?: true;
}

type TargetedItem = Pick<SessionAnswer, "id" | "kind" | "targeted" | "command_outcome">;

interface SentRecord {
  readonly entry: object;
  readonly after: string;
  readonly takenRule: boolean;
  readonly targeted: readonly TargetedItem[];
}

const WHOLE_RECORDS_KEPT = 64;

const wholeKept = new Map<object, AnswersSent>();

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

export function isAnswersSentRecord(entry: unknown): boolean {
  return isAnswersSentEntry(entry) && sentRecordOnce(entry) !== undefined;
}

export function answersSentRecord(entry: unknown): AnswersSent | undefined {
  return isAnswersSentEntry(entry) ? wholeRecord(entry) : undefined;
}

const answersEntries = grownWalk((entry) => (isAnswersSentEntry(entry) ? entry : undefined));

function sentRecords(entries: readonly unknown[]): SentRecord[] {
  const records: SentRecord[] = [];
  for (const entry of answersEntries(entries)) {
    const record = sentRecordOnce(entry);
    if (record !== undefined) records.push(record);
  }
  return records;
}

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

function ownRecords(records: readonly SentRecord[]): SentRecord[] {
  return records.filter((sent) => sent.takenRule);
}

export const SESSION_ANSWERS_REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";

export const SESSION_ANSWERS_NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

const EPISODES_KEY: unique symbol = Symbol.for("legion.pi-envoy.session-answers-episodes.v1");
const episodesGlobal = globalThis as typeof globalThis & {
  [EPISODES_KEY]?: WeakMap<object, Set<string>>;
};
const episodes = episodesGlobal[EPISODES_KEY] ?? new WeakMap<object, Set<string>>();
episodesGlobal[EPISODES_KEY] = episodes;

const LEGACY_NOTICES_KEY: unique symbol = Symbol.for("legion.pi-envoy.answers-legacy-notices.v1");
const legacyNoticesGlobal = globalThis as typeof globalThis & {
  [LEGACY_NOTICES_KEY]?: WeakMap<object, Set<string>>;
};
const legacyNotices = legacyNoticesGlobal[LEGACY_NOTICES_KEY] ?? new WeakMap<object, Set<string>>();
legacyNoticesGlobal[LEGACY_NOTICES_KEY] = legacyNotices;

function withoutReadLine(text: string): string {
  const lines = text.split("\n");
  return lines[1]?.startsWith(SESSION_ANSWERS_READ_LINE_PREFIX) === true
    ? [lines[0], ...lines.slice(2)].join("\n")
    : text;
}

function isList(text: string): boolean {
  return text.startsWith(SESSION_ANSWERS_MARKER);
}

function showsNew(sent: AnswersSent, next: ShownAnswers): boolean {
  const [shown] = sent.blocks;
  if (isList(shown) !== isList(next.text)) return true;
  if (!isList(next.text)) return false;
  if (sent.words === undefined || next.words === undefined) {
    return withoutReadLine(shown) !== withoutReadLine(next.text);
  }
  return sessionAnswersChanged(sent.words, next.words, next.since);
}

function isTexts(value: unknown): value is readonly string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string");
}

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

function hasStructuredSource(
  carried: CarriedAnswers | undefined
): carried is CarriedAnswers & { readonly snapshot: SessionAnswersSnapshot } {
  return carried?.snapshot !== undefined && carried.omittedAtCut !== true;
}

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

interface TakeGate {
  readonly targeted: ReadonlyMap<string, TargetedItem>;
  readonly takes: () => SessionAnswersTakes;
}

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

export type LegacyOmission = "stop" | "untaken";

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
    present.push(recordedSent);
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
  return last?.snapshot !== undefined && wasReadCut(last.snapshot);
}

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
  const missingBase =
    visible.some((sent) => isList(sent.blocks[0])) &&
    !visible.some((sent) => isList(sent.blocks[0]) && sent.blocks[1] === SESSION_ANSWERS_REPLACES);
  const source = read?.snapshot;
  const cutoff = source !== undefined && wasReadCut(source) ? cutBoundary(source) : undefined;
  const rendersUpdate =
    (full !== undefined || missingBase) && eligible?.text !== undefined && isList(eligible.text);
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

interface OlderCopies {
  readonly unsafeLegacy: boolean;
  readonly alongOlder: boolean;
}

const ALONE: OlderCopies = { unsafeLegacy: false, alongOlder: false };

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
  readonly branch: () => readonly unknown[] | undefined;
  readonly session: object;
  readonly id: string;
  readonly compacting: () => boolean;
  readonly read: () => Promise<CarriedAnswers | undefined>;
  readonly takes: () => SessionTakes;
  readonly readTakes?: () => Promise<void>;
  readonly record: (entry: AnswersSent) => void;
  readonly readFailed: (reason: string, shown: boolean) => void;
  readonly legacyOmitted?: (cause: LegacyOmission) => void;
  readonly legacySnapshot: (
    text: string,
    reason: string | undefined
  ) => Promise<SessionAnswersSnapshot | undefined>;
  readonly legacyFallback?: (source: "cache" | "read") => void;
}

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

function holdsOlderRecord(messages: readonly unknown[], records: readonly SentRecord[]): boolean {
  const keys = new Set(messages.map(messageKey));
  return records.some((sent) => !sent.takenRule && keys.has(sent.after));
}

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
  const records = projection?.records ?? [];
  const sent = rebuilt(conversation, [], changed, undefined, undefined, records);
  if (sent === undefined && stripped === undefined) return undefined;
  const output = [...(sent?.messages ?? conversation), ...messages.slice(own)];
  markDecided(output);
  return output;
}

async function withAnswersContext(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  older: OlderCopies
): Promise<unknown[] | undefined> {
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

async function placedLegacy(
  messages: readonly unknown[],
  request: SessionAnswersRequest,
  unsafeLegacy: boolean
): Promise<unknown[] | undefined> {
  const last = messages.at(-1);
  const text = leadingText(last, "user");
  const added = isPerRequestMessage(last);
  if (text === undefined || !added) return undefined;
  const clean = messages.slice(0, -1);
  const reason = sessionAnswersReadLineFailure(text);
  let snapshot: SessionAnswersSnapshot | undefined;
  if (isList(text)) {
    try {
      snapshot = await request.legacySnapshot(text, reason);
    } catch {}
    request.legacyFallback?.(snapshot === undefined ? "read" : "cache");
    if (snapshot === undefined) {
      const unsafe = { unsafeLegacy: true, alongOlder: true };
      return (await withAnswersContext(clean, request, unsafe)) ?? clean;
    }
    await request.readTakes?.();
  } else {
    await request.readTakes?.();
    const withdrawn = stopWithdrawn(request.branch() ?? []);
    if (withdrawn.size > 0 || newInputMessages(clean, request.takes()).size > 0) {
      return (
        (await withAnswersContext(clean, request, { unsafeLegacy, alongOlder: true })) ?? clean
      );
    }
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
  const along = { unsafeLegacy: false, alongOlder: true };
  return decide(clean, () => request.branch() ?? [], carried, request, compacting, along);
}
