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
import { customEntries, customEntryData } from "@legion/pi-shared/custom-entry";
import {
  DROPPED_KEYS_FORMAT,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { entryTime } from "./session-records";

/**
 * Transcript entry recording one frame the replay ledger holds (`{event_id?, dedupe_key?, at}`):
 * one whose card the host wrote, live or replayed, or whose failure notice it wrote. One per
 * record, read back from every entry of the session file with the written cards themselves
 * (`writtenCardIdentity`), so a restarted session neither replays it nor shows a live repeat.
 */
export const REPLAY_DELIVERED_ENTRY = "envoy-replay-delivered";

/** The event and time a record gives a card's time on the branch (`branchTimes` in `./card-age`):
 *  an `event_id` and an `at` of any value of their types, as that reader reads a record. */
export function branchRecordTime(data: unknown): { event: string; at: number } | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const event = "event_id" in data ? data.event_id : undefined;
  const at = "at" in data ? data.at : undefined;
  return typeof event === "string" && typeof at === "number" ? { event, at } : undefined;
}

/**
 * Transcript entry holding the ledger state (`LedgerState`: `{topics, unfollowed?}`), written only
 * when it changed; the newest one is the state. Its topics are every subject the session followed,
 * so a restart after the listener reaped its interests still follows its topics, and `unfollowed`
 * the person's unfollows whose release is still owed, which a resume releases
 * (`releasedOnResume`).
 */
export const REPLAY_STATE_ENTRY = "envoy-replay-state";

/**
 * Transcript entry recording a replay notice (`stream_recreated`, `retention_gap`) held until the
 * host settled (`UnwrittenFrames.sendNotice`): `{id, content}` when it is held, `{id, handed:
 * true}` once it is handed. A notice still held when the process ended is held again from it on
 * restore (`heldReplayNotices`), since the replay state that raised it no longer shows its cause.
 */
export const REPLAY_NOTICE_ENTRY = "envoy-replay-notice";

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
 * expired ones), with every written card's frame (`writtenCardIdentity`), and the newest state. An
 * entry that does not parse is passed over.
 */
export function replaySnapshot(entries: readonly unknown[], now = Date.now()): LedgerSnapshot {
  const ledger: LedgerEntry[] = [];
  for (const data of customEntries(entries, REPLAY_DELIVERED_ENTRY)) {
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

/** The identities a ledger state's records and the cards it keeps, from the first, name: what a
 *  later card of one of them adds nothing over (`writtenCards`). */
class NotedIdentities {
  readonly #events = new Set<string>();
  readonly #keys = new Set<string>();

  note(identity: LedgerIdentity): void {
    if (identity.event_id !== undefined) this.#events.add(identity.event_id);
    if (identity.dedupe_key !== undefined) this.#keys.add(identity.dedupe_key);
  }

  has(identity: LedgerIdentity): boolean {
    return (
      (identity.event_id !== undefined && this.#events.has(identity.event_id)) ||
      (identity.dedupe_key !== undefined && this.#keys.has(identity.dedupe_key))
    );
  }
}

/**
 * The ledger records the written cards among a session's entries add (`writtenCardIdentity`):
 * a card the host wrote whose record was not, the process having ended in between, or written
 * while its record waited on a turn that never took it. Each is dated by its entry, or `now`.
 */
function writtenCards(
  entries: readonly unknown[],
  recorded: readonly LedgerEntry[],
  now: number
): LedgerEntry[] {
  const noted = new NotedIdentities();
  for (const entry of recorded) noted.note(entry);
  const found: LedgerEntry[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (stringField(entry, "type") !== "custom_message") continue;
    const identity = writtenCardIdentity(entry);
    if (identity === undefined || noted.has(identity)) continue;
    noted.note(identity);
    const written = Date.parse(stringField(entry, "timestamp") ?? "");
    found.push({ ...identity, at: Number.isNaN(written) ? now : written });
  }
  return found;
}

/** The replay notices a session's entries record as held and not as handed, in the order held
 *  (`REPLAY_NOTICE_ENTRY`). An entry that does not parse is passed over. */
export function heldReplayNotices(entries: readonly unknown[]): HeldReplayNotice[] {
  const held = new Map<string, string>();
  const handed = new Set<string>();
  for (const data of customEntries(entries, REPLAY_NOTICE_ENTRY)) {
    if (typeof data !== "object" || data === null) continue;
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

/** Whether `value` is a plain object. */
function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** What `REPLAY_LEDGER`'s state holds: the ledger records of every branch, the frames of the
 *  written cards that might add one (`writtenCards`) with each card's time (null for an entry
 *  whose stamp does not parse, which a read dates by its own time), the newest state, and the
 *  identities (`event:<id>`, `key:<dedupe key>`) of the records and cards a bound dropped. */
interface ReplayLedgerState {
  records: LedgerEntry[];
  cards: [identity: LedgerIdentity, at: number | null][];
  state: LedgerState | null;
  dropped: string;
}

/** `identity`'s keys in a ledger state's filter of dropped identities. */
function identityKeys(identity: LedgerIdentity): string[] {
  return [
    ...(identity.event_id === undefined ? [] : [`event:${identity.event_id}`]),
    ...(identity.dedupe_key === undefined ? [] : [`key:${identity.dedupe_key}`]),
  ];
}

/**
 * The replay ledger's restore (`replaySnapshot`, of every branch): the records, the frames of the
 * written cards no record or earlier card names, each dated by its entry, and the newest state
 * that parses, at any age. The answer holds only the records and cards of the 72 hours before the
 * read (`DELIVERY_LEDGER_TTL_MS`), all the ledger keeps of them (`DeliveryLedger.restore`). A
 * record's state keeps the records and cards of the 72 hours before its build, the cards among
 * them only where no record or earlier card names their frame, and the identities of what it drops
 * (`@legion/pi-shared/dropped-keys`): a card the read would add, whose frame a dropped record or card may have
 * named, throws the fence rather than be added on a shorter history.
 */
export function replayLedgerReducer(
  fence: HistoryFence
): SessionReducer<ReplayLedgerState, LedgerSnapshot> {
  return {
    id: "pi-envoy.replay-ledger",
    version: 1,
    scope: "file",
    retains: `the replay ledger's records and unrecorded written cards of every branch of the 72 hours before the record, the newest replay state, and ${DROPPED_KEYS_FORMAT} of the older frame identities`,
    init: () => ({ records: [], cards: [], state: null, dropped: "" }),
    step(state, entry) {
      if (entry.type === "custom") {
        // Only the ledger's own two types are parsed; every other entry passes untouched.
        if (entry.customType === REPLAY_DELIVERED_ENTRY) {
          const record = LedgerEntrySchema.safeParse(entry.data);
          if (record.success) state.records.push(record.data);
        } else if (entry.customType === REPLAY_STATE_ENTRY) {
          const replayState = LedgerStateSchema.safeParse(entry.data);
          if (replayState.success) state.state = replayState.data;
        }
        return;
      }
      if (entry.type !== "custom_message") return;
      const identity = writtenCardIdentity(entry);
      if (identity !== undefined) state.cards.push([identity, entryTime(entry)]);
    },
    bound(state, builtAt) {
      const after = builtAt - DELIVERY_LEDGER_TTL_MS;
      const dropped: string[] = [];
      const records = state.records.filter((record) => {
        if (record.at > after) return true;
        dropped.push(...identityKeys(record));
        return false;
      });
      const noted = new NotedIdentities();
      for (const record of records) noted.note(record);
      const cards = state.cards.filter(([identity, at]) => {
        // A card a kept record or kept card names adds nothing to any read: whatever names it
        // goes into the dropped identities when it is dropped itself.
        if (noted.has(identity)) return false;
        if (at === null || at > after) {
          noted.note(identity);
          return true;
        }
        dropped.push(...identityKeys(identity));
        return false;
      });
      return { records, cards, state: state.state, dropped: withDropped(state.dropped, dropped) };
    },
    read(state, now) {
      const noted = new NotedIdentities();
      for (const record of state.records) noted.note(record);
      const written: LedgerEntry[] = [];
      for (const [identity, at] of state.cards) {
        if (noted.has(identity)) continue;
        const named = identityKeys(identity).find((key) => mayHaveDropped(state.dropped, key));
        if (named !== undefined) {
          throw fence(
            `read pi-envoy.replay-ledger (whether a record older than its 72 hours named ${named})`
          );
        }
        noted.note(identity);
        written.push({ ...identity, at: at ?? now });
      }
      const ledger = [...state.records, ...written].filter(
        (entry) => now - entry.at < DELIVERY_LEDGER_TTL_MS
      );
      return state.state === null ? { ledger } : { state: state.state, ledger };
    },
    validate: (state): state is ReplayLedgerState =>
      isObject(state) &&
      Array.isArray(state.records) &&
      state.records.every((record) => LedgerEntrySchema.safeParse(record).success) &&
      Array.isArray(state.cards) &&
      state.cards.every(
        (card) =>
          Array.isArray(card) &&
          isObject(card[0]) &&
          (card[1] === null || typeof card[1] === "number")
      ) &&
      (state.state === null || LedgerStateSchema.safeParse(state.state).success) &&
      isDroppedKeys(state.dropped),
  };
}

type HeldNoticesState = { held: [id: string, content: string][]; handed: string[] };

/**
 * The replay notices held and not handed, of every branch, in the order first held, each with its
 * first hold's text (`heldReplayNotices`). A record's state drops a notice once handed and keeps
 * every handed id, so a later hold of one is not held again: a notice is handed at most once, and
 * rarely.
 */
export const HELD_NOTICES: SessionReducer<HeldNoticesState, HeldReplayNotice[]> = {
  id: "pi-envoy.held-notices",
  version: 1,
  scope: "file",
  retains: "the replay notices still held of every branch, and every handed notice's id",
  init: () => ({ held: [], handed: [] }),
  step(state, entry) {
    const data = customEntryData(entry, REPLAY_NOTICE_ENTRY);
    if (typeof data !== "object" || data === null) return;
    const id = stringField(data, "id");
    if (id === undefined) return;
    if (Reflect.get(data, "handed") === true) {
      if (!state.handed.includes(id)) state.handed.push(id);
      return;
    }
    const content = stringField(data, "content");
    if (content !== undefined && !state.held.some(([held]) => held === id)) {
      state.held.push([id, content]);
    }
  },
  bound: (state) => ({
    held: state.held.filter(([id]) => !state.handed.includes(id)),
    handed: state.handed,
  }),
  read: (state) =>
    state.held
      .filter(([id]) => !state.handed.includes(id))
      .map(([id, content]) => ({ id, content })),
  validate: (state): state is HeldNoticesState =>
    isObject(state) &&
    Array.isArray(state.held) &&
    state.held.every(
      (pair) => Array.isArray(pair) && typeof pair[0] === "string" && typeof pair[1] === "string"
    ) &&
    Array.isArray(state.handed) &&
    state.handed.every((id) => typeof id === "string"),
};

/** One session's newest resume point and newest follows map, and whether it has an entry. */
interface ConsumerRecord {
  resume?: ConsumerDeliverySnapshot["resume"];
  follows?: ConsumerDeliverySnapshot["follows"];
}

type ConsumerState = { sessions: [session: string, record: ConsumerRecord][] };

/**
 * Each session's newest resume point and, apart, its newest follows map, at any age, read for the
 * session the query names (`consumerSnapshot`): a fork's transcript holds its parent's entries,
 * whose consumer is not the fork's, and a reducer's step knows no session. One record per session,
 * so no bound.
 */
export const CONSUMER_STATE: SessionReducer<
  ConsumerState,
  ConsumerDeliverySnapshot | undefined,
  string
> = {
  id: "pi-envoy.consumer-state",
  version: 1,
  scope: "file",
  retains: "each session's newest consumer resume point and newest follows map",
  init: () => ({ sessions: [] }),
  step(state, entry) {
    const data = customEntryData(entry, CONSUMER_STATE_ENTRY);
    if (typeof data !== "object" || data === null) return;
    const session = stringField(data, "session_id");
    if (session === undefined) return;
    const parsed = ConsumerDeliverySnapshotSchema.safeParse(data);
    if (!parsed.success) return;
    let record = state.sessions.find(([id]) => id === session)?.[1];
    if (record === undefined) {
      record = {};
      state.sessions.push([session, record]);
    }
    if (parsed.data.resume !== undefined) record.resume = parsed.data.resume;
    if ("follows" in data) record.follows = parsed.data.follows;
  },
  read: (state, _now, session) => {
    const record = state.sessions.find(([id]) => id === session)?.[1];
    if (record === undefined) return undefined;
    const { resume, follows } = record;
    return { ...(resume === undefined ? {} : { resume }), follows: follows ?? {} };
  },
  validate: (state): state is ConsumerState =>
    isObject(state) &&
    Array.isArray(state.sessions) &&
    state.sessions.every(
      (pair) =>
        Array.isArray(pair) &&
        typeof pair[0] === "string" &&
        ConsumerDeliverySnapshotSchema.safeParse(pair[1]).success
    ),
};
