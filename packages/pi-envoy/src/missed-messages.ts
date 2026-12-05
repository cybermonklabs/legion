import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  DELIVERY_LEDGER_TTL_MS,
  type LedgerEntry,
  LedgerEntrySchema,
  type LedgerIdentity,
  type LedgerSnapshot,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import {
  type CarryRuleDeclaration,
  entryPayload,
  withPayload,
} from "@legion/pi-shared/carry-rules";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import { customEntries } from "./custom-entries";

/**
 * Transcript entry recording one frame the replay ledger holds (`{event_id?, dedupe_key?, at}`):
 * one whose card the host wrote, live or replayed, or whose failure notice it wrote. One per
 * record, read back from every entry of the session file with the written cards themselves
 * (`writtenCardIdentity`), so a restarted session neither replays it nor shows a live repeat.
 */
export const REPLAY_DELIVERED_ENTRY = "envoy-replay-delivered";

/**
 * A resume record's fold of the replay ledger's records (`REPLAY_DELIVERED_CARRY`): the records of
 * the 72 hours before the compaction, in the order written, which is every record the restore
 * keeps (`replaySnapshot`, then `DeliveryLedger.restore`); and the first `at` of each event among
 * the records on the compaction's branch, which a card's time reads (`branchTimes` in
 * `./card-age`), of the same 72 hours.
 */
export interface FoldedLedger {
  readonly records: readonly LedgerEntry[];
  readonly pathFirst: Readonly<Record<string, number>>;
}

/** The fold `data` holds, or undefined for a record or anything else. */
export function foldedLedger(data: unknown): FoldedLedger | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const records = Reflect.get(data, "records");
  const pathFirst = Reflect.get(data, "pathFirst");
  if (!Array.isArray(records) || !isTimes(pathFirst)) return undefined;
  return {
    records: records.flatMap((record) => {
      const parsed = LedgerEntrySchema.safeParse(record);
      return parsed.success ? [parsed.data] : [];
    }),
    pathFirst,
  };
}

/** Whether `value` maps names to numbers. */
function isTimes(value: unknown): value is Readonly<Record<string, number>> {
  return (
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Object.values(value).every((time) => typeof time === "number")
  );
}

/** `times` with only the times later than `after`. */
function timesAfter(
  times: Readonly<Record<string, number>>,
  after: number
): Record<string, number> {
  return Object.fromEntries(Object.entries(times).filter(([, time]) => time > after));
}

/** The event and time a record gives a card's time on the branch (`branchTimes` in `./card-age`):
 *  read as that reader reads it, an `event_id` and an `at` of any value of their types. */
export function branchRecordTime(data: unknown): { event: string; at: number } | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const event = Reflect.get(data, "event_id");
  const at = Reflect.get(data, "at");
  return typeof event === "string" && typeof at === "number" ? { event, at } : undefined;
}

/**
 * `newest`, every record folded into one entry (`FoldedLedger`): the restore reads every record of
 * every branch and keeps those of the last 72 hours (`DELIVERY_LEDGER_TTL_MS`), so the fold keeps
 * those of the 72 hours before the compaction, and the first `at` of each event on the branch for
 * a card's time. A record is ~80 bytes folded, one per frame written.
 */
export const REPLAY_DELIVERED_CARRY: CarryRuleDeclaration = {
  name: REPLAY_DELIVERED_ENTRY,
  spec: {
    rule: "newest",
    accepts: (entry) => {
      const data = entryPayload(entry);
      return (
        entry.type === "custom" &&
        (foldedLedger(data) !== undefined ||
          LedgerEntrySchema.safeParse(data).success ||
          branchRecordTime(data) !== undefined)
      );
    },
    fold: (kept, entry, context) => {
      const after = context.now - DELIVERY_LEDGER_TTL_MS;
      const previous = foldedLedger(entryPayload(kept));
      const records = [...(previous?.records ?? [])];
      const pathFirst = { ...previous?.pathFirst };
      const data = entryPayload(entry);
      const own = foldedLedger(data);
      if (own !== undefined) {
        records.push(...own.records);
        for (const [event, at] of Object.entries(own.pathFirst)) pathFirst[event] ??= at;
      } else {
        const parsed = LedgerEntrySchema.safeParse(data);
        if (parsed.success) records.push(parsed.data);
        const time = branchRecordTime(data);
        if (context.onPath === true && time !== undefined) pathFirst[time.event] ??= time.at;
      }
      const recent = records.filter((record) => record.at > after);
      const recentFirst = timesAfter(pathFirst, after);
      return recent.length === 0 && Object.keys(recentFirst).length === 0
        ? undefined
        : withPayload(entry, { records: recent, pathFirst: recentFirst });
    },
  },
};

/**
 * Transcript entry holding the ledger state (`LedgerState`: `{topics, unfollowed?}`), written only
 * when it changed; the newest one is the state. Its topics are every subject the session followed,
 * so a restart after the listener reaped its interests still follows its topics, and `unfollowed`
 * the person's unfollows whose release is still owed, which a resume releases
 * (`releasedOnResume`).
 */
export const REPLAY_STATE_ENTRY = "envoy-replay-state";

/** `newest` of the states that parse: the restore and the recovery of followed topics read the
 * newest state that parses, on any branch (`newestReplayState`). */
export const REPLAY_STATE_CARRY: CarryRuleDeclaration = {
  name: REPLAY_STATE_ENTRY,
  spec: {
    rule: "newest",
    accepts: (entry) =>
      entry.type === "custom" && LedgerStateSchema.safeParse(entryPayload(entry)).success,
  },
};

/**
 * Transcript entry recording a replay notice (`stream_recreated`, `retention_gap`) held until the
 * host settled (`UnwrittenFrames.sendNotice`): `{id, content}` when it is held, `{id, handed:
 * true}` once it is handed. A notice still held when the process ended is held again from it on
 * restore (`heldReplayNotices`), since the replay state that raised it no longer shows its cause.
 */
export const REPLAY_NOTICE_ENTRY = "envoy-replay-notice";

/** The notices a resume record's fold of the notice records holds (`REPLAY_NOTICE_CARRY`): those
 *  held and not handed, by id, in the order first held, each with its first hold's text. */
function foldedHeld(data: unknown): Readonly<Record<string, string>> | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const held = Reflect.get(data, "held");
  if (typeof held !== "object" || held === null || Array.isArray(held)) return undefined;
  return Object.values(held).every((content) => typeof content === "string")
    ? (held as Readonly<Record<string, string>>)
    : undefined;
}

/** `newest`, the records folded into the notices still held, in the order first held, each with
 * its first hold's text: all the restore reads of them (`heldReplayNotices`, over every branch).
 * The writer holds a notice once and hands it at most once, after its hold. */
export const REPLAY_NOTICE_CARRY: CarryRuleDeclaration = {
  name: REPLAY_NOTICE_ENTRY,
  spec: {
    rule: "newest",
    accepts: (entry) => {
      const data = entryPayload(entry);
      return (
        entry.type === "custom" &&
        data !== undefined &&
        (foldedHeld(data) !== undefined || stringField(data, "id") !== undefined)
      );
    },
    fold: (kept, entry) => {
      const held = { ...foldedHeld(entryPayload(kept)) };
      const data = entryPayload(entry);
      const own = foldedHeld(data);
      if (own !== undefined) {
        for (const [id, content] of Object.entries(own)) if (!(id in held)) held[id] = content;
      } else if (data !== undefined) {
        const id = stringField(data, "id");
        const content = stringField(data, "content");
        if (id !== undefined && data.handed === true) delete held[id];
        else if (id !== undefined && content !== undefined && !(id in held)) held[id] = content;
      }
      return Object.keys(held).length === 0 ? undefined : withPayload(entry, { held });
    },
  },
};

/**
 * Transcript entry holding a session's consumer delivery snapshot (`ConsumerDeliverySnapshot`: the
 * resume point, and when each followed topic was first followed) beside the session id it is for,
 * written whenever it changed after a frame was written or the followed topics changed; a session
 * restores the newest resume point and the newest follows map its entries hold. The follows map
 * goes with an entry only when it changed, so a frame costs an entry of a resume point alone, not
 * one of every topic the session follows. A restart restores it before it registers, so its first
 * registration names where the session was up to and frames stored before a follow stay dropped.
 * A fork's transcript copies its parent's, whose consumer is not the fork's, so only an entry for
 * the session restoring it counts.
 */
export const CONSUMER_STATE_ENTRY = "envoy-consumer-state";

/** `newest` of the session's own entries that parse, for three keys: the newest of them, the newest
 * holding a resume point, and the newest holding a follows map. The restore reads the newest resume
 * point and, apart, the newest follows map, and whether the session has any entry at all
 * (`consumerSnapshot`); a frame's entry holds a resume point alone. */
export const CONSUMER_STATE_CARRY: CarryRuleDeclaration = {
  name: CONSUMER_STATE_ENTRY,
  spec: {
    rule: "newest",
    accepts: (entry, context) => {
      const data = entryPayload(entry);
      return (
        entry.type === "custom" &&
        data !== undefined &&
        stringField(data, "session_id") === context.sessionId &&
        ConsumerDeliverySnapshotSchema.safeParse(data).success
      );
    },
    key: (entry) => {
      const data = entryPayload(entry);
      return [
        "newest",
        ...(data?.resume === undefined ? [] : ["resume"]),
        ...(data !== undefined && "follows" in data ? ["follows"] : []),
      ];
    },
  },
};

/**
 * The cards a resume record's fold of the written cards holds (`ENVOY_MESSAGE_CARRY`): each card
 * with a frame's identity of the 72 hours before the compaction, in the order written, dated by
 * its entry (`writtenCards`); and the time each event's first card on the compaction's branch
 * takes from its place there (`branchTimes` in `./card-age`), of the same 72 hours.
 */
export interface FoldedCards {
  readonly cards: readonly LedgerEntry[];
  readonly positions: Readonly<Record<string, number>>;
}

/** The fold `entry`, an `envoy-message` entry, holds, or undefined for a card or anything else. */
export function foldedCards(entry: unknown): FoldedCards | undefined {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (Reflect.get(entry, "customType") !== ENVOY_MESSAGE) return undefined;
  const details = entryPayload(entry);
  if (details === undefined) return undefined;
  const { cards, positions } = details;
  if (!Array.isArray(cards) || !isTimes(positions)) return undefined;
  return {
    cards: cards.flatMap((card) => {
      const parsed = LedgerEntrySchema.safeParse(card);
      return parsed.success ? [parsed.data] : [];
    }),
    positions,
  };
}

/**
 * `newest`, the cards that name a frame folded into one entry (`FoldedCards`): a card is read from
 * before the cut only where its frame's ledger record was never written, by the replay ledger's
 * restore (`writtenCards`), which keeps 72 hours, and by a card's time from its place
 * (`branchTimes` in `./card-age`). A card holds a whole message: carried whole, one per message,
 * they would put the record over its cap; folded, each is ~90 bytes.
 */
export const ENVOY_MESSAGE_CARRY: CarryRuleDeclaration = {
  name: ENVOY_MESSAGE,
  spec: {
    rule: "newest",
    accepts: (entry) =>
      entry.type === "custom_message" &&
      (foldedCards(entry) !== undefined || writtenCardIdentity(entry) !== undefined),
    fold: (kept, entry, context) => {
      const after = context.now - DELIVERY_LEDGER_TTL_MS;
      const previous = foldedCards(kept);
      const cards = [...(previous?.cards ?? [])];
      const positions = { ...previous?.positions };
      const own = foldedCards(entry);
      if (own !== undefined) {
        cards.push(...own.cards);
        for (const [event, at] of Object.entries(own.positions)) positions[event] ??= at;
      } else {
        const identity = writtenCardIdentity(entry);
        const written = Date.parse(typeof entry.timestamp === "string" ? entry.timestamp : "");
        if (identity !== undefined) {
          cards.push({ ...identity, at: Number.isNaN(written) ? context.now : written });
          const event = identity.event_id;
          if (context.onPath === true && context.pathTime !== undefined && event !== undefined) {
            positions[event] ??= context.pathTime;
          }
        }
      }
      const recent = cards.filter((card) => card.at > after);
      const recentPositions = timesAfter(positions, after);
      return recent.length === 0 && Object.keys(recentPositions).length === 0
        ? undefined
        : withPayload(entry, { cards: recent, positions: recentPositions });
    },
  },
};

/** A replay notice recorded as held (`REPLAY_NOTICE_ENTRY`), by the id its records share. */
export interface HeldReplayNotice {
  readonly id: string;
  readonly content: string;
}

/** The newest `REPLAY_STATE_ENTRY` that parses, at any age. */
export function newestReplayState(entries: readonly unknown[]): LedgerState | undefined {
  const states = customEntries(entries, REPLAY_STATE_ENTRY);
  for (let index = states.length - 1; index >= 0; index -= 1) {
    const parsed = LedgerStateSchema.safeParse(states[index]);
    if (parsed.success) return parsed.data;
  }
  return undefined;
}

/**
 * What a session's entries hold for its replay engine: every ledger record (the engine drops the
 * expired ones), a resume record's fold of them included (`FoldedLedger`), with every written
 * card's frame (`writtenCardIdentity`), and the newest state. An entry that does not parse is
 * passed over.
 */
export function replaySnapshot(entries: readonly unknown[], now = Date.now()): LedgerSnapshot {
  const ledger: LedgerEntry[] = [];
  for (const data of customEntries(entries, REPLAY_DELIVERED_ENTRY)) {
    const folded = foldedLedger(data);
    if (folded !== undefined) {
      ledger.push(...folded.records);
      continue;
    }
    const parsed = LedgerEntrySchema.safeParse(data);
    if (parsed.success) ledger.push(parsed.data);
  }
  ledger.push(...writtenCards(entries, ledger, now));
  const state = newestReplayState(entries);
  return state === undefined ? { ledger } : { state, ledger };
}

/** A non-empty string field of `value`, if it has one. */
function stringField(value: object, field: string): string | undefined {
  const found: unknown = field in value ? Reflect.get(value, field) : undefined;
  return typeof found === "string" && found !== "" ? found : undefined;
}

/** A card's text: its text, or its text blocks joined, when it carries pictures. */
function cardText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const texts: string[] = [];
  for (const block of content) {
    if (typeof block !== "object" || block === null) continue;
    if (stringField(block, "type") !== "text") continue;
    const text = stringField(block, "text");
    if (text !== undefined) texts.push(text);
  }
  return texts.join("\n");
}

/**
 * The event a card's rendered text names: the `id` of the `envoy:` block `renderInbound` renders
 * a frame as, or the `event_id` of a failure notice's. A TOON value is bare, or quoted as JSON.
 */
function cardEventID(text: string): string | undefined {
  const lines = text.split("\n");
  if (lines[0] !== "envoy:") return undefined;
  for (const line of lines.slice(1)) {
    const match = /^ {2}(id|event_id): (.+)$/.exec(line);
    const raw = match?.[2];
    if (raw === undefined) continue;
    let value: unknown = raw;
    if (raw.startsWith('"')) {
      try {
        value = JSON.parse(raw);
      } catch {
        return undefined;
      }
    }
    return typeof value === "string" && value !== "" && value !== "unknown" ? value : undefined;
  }
  return undefined;
}

/**
 * The frame an `envoy-message` card shows, or names in a failure notice, read from a message the
 * host wrote or the `custom_message` entry it wrote it as: the identity its `details` carry (the
 * frame's `ledgerIdentity`, which the extension puts there), else the event id its rendered
 * text names. Undefined for anything else, the extension's own notices included.
 */
export function writtenCardIdentity(message: unknown): LedgerIdentity | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (stringField(message, "customType") !== ENVOY_MESSAGE) return undefined;
  const details: unknown = "details" in message ? message.details : undefined;
  if (typeof details === "object" && details !== null) {
    const eventID = stringField(details, "event_id");
    const key = stringField(details, "dedupe_key");
    if (eventID !== undefined || key !== undefined) {
      return {
        ...(eventID === undefined ? {} : { event_id: eventID }),
        ...(key === undefined ? {} : { dedupe_key: key }),
      };
    }
  }
  const eventID = cardEventID(cardText("content" in message ? message.content : undefined));
  return eventID === undefined ? undefined : { event_id: eventID };
}

/**
 * The ledger records the written cards among a session's entries add (`writtenCardIdentity`), a
 * resume record's fold of them included (`FoldedCards`): a card the host wrote whose record was
 * not, the process having ended in between, or written while its record waited on a turn that
 * never took it. Each is dated by its entry, or `now`.
 */
function writtenCards(
  entries: readonly unknown[],
  recorded: readonly LedgerEntry[],
  now: number
): LedgerEntry[] {
  const events = new Set<string>();
  const keys = new Set<string>();
  const note = (identity: LedgerIdentity) => {
    if (identity.event_id !== undefined) events.add(identity.event_id);
    if (identity.dedupe_key !== undefined) keys.add(identity.dedupe_key);
  };
  for (const entry of recorded) note(entry);
  const found: LedgerEntry[] = [];
  const add = (identity: LedgerIdentity, at: number) => {
    if (
      (identity.event_id !== undefined && events.has(identity.event_id)) ||
      (identity.dedupe_key !== undefined && keys.has(identity.dedupe_key))
    ) {
      return;
    }
    note(identity);
    found.push({ ...identity, at });
  };
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (stringField(entry, "type") !== "custom_message") continue;
    const folded = foldedCards(entry);
    if (folded !== undefined) {
      for (const { at, ...identity } of folded.cards) add(identity, at);
      continue;
    }
    const identity = writtenCardIdentity(entry);
    if (identity === undefined) continue;
    const written = Date.parse(stringField(entry, "timestamp") ?? "");
    add(identity, Number.isNaN(written) ? now : written);
  }
  return found;
}

/** The replay notices a session's entries record as held and not as handed, in the order held
 *  (`REPLAY_NOTICE_ENTRY`), a resume record's fold of them included. An entry that does not parse
 *  is passed over. */
export function heldReplayNotices(entries: readonly unknown[]): HeldReplayNotice[] {
  const held = new Map<string, string>();
  const handed = new Set<string>();
  for (const data of customEntries(entries, REPLAY_NOTICE_ENTRY)) {
    if (typeof data !== "object" || data === null) continue;
    const folded = foldedHeld(data);
    if (folded !== undefined) {
      for (const [id, content] of Object.entries(folded)) if (!held.has(id)) held.set(id, content);
      continue;
    }
    const id = stringField(data, "id");
    if (id === undefined) continue;
    if (Reflect.get(data, "handed") === true) {
      handed.add(id);
      continue;
    }
    const content = stringField(data, "content");
    if (content !== undefined && !held.has(id)) held.set(id, content);
  }
  const notices: HeldReplayNotice[] = [];
  for (const [id, content] of held) {
    if (!handed.has(id)) notices.push({ id, content });
  }
  return notices;
}

/** What a session's entries record for `sessionID` to restore its consumer delivery with
 *  (`CONSUMER_STATE_ENTRY`): the newest resume point they hold, and the newest follows map, which
 *  an entry carries only when it changed. An entry that does not parse, or is another session's,
 *  is passed over; a session with no entry of its own restores nothing. */
export function consumerSnapshot(
  entries: readonly unknown[],
  sessionID: string
): ConsumerDeliverySnapshot | undefined {
  const states = customEntries(entries, CONSUMER_STATE_ENTRY);
  let found = false;
  let resume: ConsumerDeliverySnapshot["resume"];
  let follows: ConsumerDeliverySnapshot["follows"] | undefined;
  for (let index = states.length - 1; index >= 0; index -= 1) {
    const state = states[index];
    if (typeof state !== "object" || state === null) continue;
    if (stringField(state, "session_id") !== sessionID) continue;
    const parsed = ConsumerDeliverySnapshotSchema.safeParse(state);
    if (!parsed.success) continue;
    found = true;
    if (resume === undefined) resume = parsed.data.resume;
    if (follows === undefined && "follows" in state) follows = parsed.data.follows;
    if (resume !== undefined && follows !== undefined) break;
  }
  if (!found) return undefined;
  return { ...(resume === undefined ? {} : { resume }), follows: follows ?? {} };
}
