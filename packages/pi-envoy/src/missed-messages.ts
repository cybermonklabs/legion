import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  DELIVERY_LEDGER_TTL_MS,
  type LedgerEntry,
  LedgerEntrySchema,
  type LedgerIdentity,
  type LedgerOmissions,
  type LedgerSnapshot,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import { customEntries, customEntryData } from "@legion/pi-shared/custom-entry";
import {
  droppedKeysFormat,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import {
  DROPPED_SLICES_FORMAT,
  type DroppedSlice,
  isDroppedSlices,
  mayHaveDroppedIn,
  sliceLive,
  withDroppedSlices,
} from "./dropped-slices";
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

/** The newest ledger records and written cards a record's state keeps whole, and the most JSON
 *  bytes they take (`replayLedgerReducer`). */
const KEPT_ENTRIES = 128;
const KEPT_ENTRY_BYTES = 16_384;

/** What a bounded state left out of the ledger it answers (`ReplayRead`): the slices that hold an
 *  entry younger than 72 hours at the read, and the written cards whose frame a dropped record or
 *  card may have named, which a read of every entry would then leave out. Each holds its frames
 *  only maybe (`replayOmissions`). */
export interface ReplayOmitted {
  readonly slices: readonly DroppedSlice[];
  readonly uncertain: readonly LedgerEntry[];
}

/** What `replayLedgerReducer` answers: the newest replay state, and for a `restore` or `whole`
 *  read the entries younger than 72 hours it holds whole, with what a bounded state left out of
 *  them. A `state` read answers no entry. */
export interface ReplayRead extends LedgerSnapshot {
  readonly omitted?: ReplayOmitted;
}

/** What a read of `replayLedgerReducer` asks for: the newest state alone, which never throws; the
 *  restore a ledger takes, with what a bounded state left out; or every entry, which throws the
 *  fence where a bounded state left any out. */
export type ReplayQuery = "state" | "restore" | "whole";

/** What `replayLedgerReducer`'s state holds: the ledger records of every branch that name a
 *  frame, the frames of the written cards (`writtenCardIdentity`) with each card's time (null for
 *  an entry whose stamp does not parse, which a read dates by its own time), the newest state,
 *  the time slices of the records and cards a bound dropped, and whether a bound dropped any. */
interface ReplayLedgerState {
  records: LedgerEntry[];
  cards: [identity: LedgerIdentity, at: number | null][];
  state: LedgerState | null;
  slices: DroppedSlice[];
  forgot: boolean;
}

/** `identity`'s keys in a ledger state's filters of dropped identities. */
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
 * read (`DELIVERY_LEDGER_TTL_MS`), all the ledger keeps of them (`DeliveryLedger.restore`).
 *
 * A record's state keeps the newest records and cards whole, and drops each older one into the
 * time slice its time falls in, until every entry the slice can hold is 72 hours old. A read
 * answers the slices that can still hold a young entry as omissions: a frame they may hold is
 * answered only from every entry (`replayOmissions`, `DeliveryLedger.delivered`). Once a bound
 * dropped a record or card, any of them may have named a kept card's frame, which keeps that card
 * out of a read of every entry, so such a card is an omission too. Every entry a bound drops is
 * older than every one it keeps, and a slice's filter holds the same keys however it was built,
 * so a state built on a bounded one is the state built from every entry.
 */
export function replayLedgerReducer(
  fence: HistoryFence
): SessionReducer<ReplayLedgerState, ReplayRead, ReplayQuery> {
  return {
    id: "pi-envoy.replay-ledger",
    version: 4,
    scope: "file",
    retains: `the replay ledger's newest ${KEPT_ENTRIES} records and written cards of every branch younger than 72 hours before the record, within ${KEPT_ENTRY_BYTES} JSON bytes, the newest replay state, whether any record or card was dropped, and the frame identities of the dropped ones in ${DROPPED_SLICES_FORMAT}`,
    init: () => ({ records: [], cards: [], state: null, slices: [], forgot: false }),
    step(state, entry) {
      if (entry.type === "custom") {
        // Only the ledger's own two types are parsed; every other entry passes untouched.
        if (entry.customType === REPLAY_DELIVERED_ENTRY) {
          const record = LedgerEntrySchema.safeParse(entry.data);
          // A record that names no frame holds nothing a restore keeps.
          if (record.success && identityKeys(record.data).length > 0) {
            state.records.push(record.data);
          }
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
      // Newest first: by time, a card whose stamp does not parse newest of all, then a card
      // before a record of the same time (a restore sorts records first), then by place.
      const time = (at: number | null) => at ?? Number.POSITIVE_INFINITY;
      const rows = [
        ...state.records.map((record, place) => ({
          card: false,
          place,
          at: record.at,
          identity: record,
          json: JSON.stringify(record),
        })),
        ...state.cards.map(([identity, at], place) => ({
          card: true,
          place,
          at,
          identity,
          json: JSON.stringify([identity, at]),
        })),
      ].sort(
        (left, right) =>
          time(right.at) - time(left.at) ||
          Number(right.card) - Number(left.card) ||
          right.place - left.place
      );
      const kept = new Set<(typeof rows)[number]>();
      let bytes = 0;
      for (const row of rows) {
        const size = Buffer.byteLength(row.json);
        if (row.at !== null && row.at <= after) break;
        if (kept.size === KEPT_ENTRIES || bytes + size > KEPT_ENTRY_BYTES) break;
        kept.add(row);
        bytes += size;
      }
      const keptRecords = new Set<number>();
      const keptCards = new Set<number>();
      for (const row of kept) (row.card ? keptCards : keptRecords).add(row.place);
      return {
        records: state.records.filter((_, place) => keptRecords.has(place)),
        cards: state.cards.filter((_, place) => keptCards.has(place)),
        state: state.state,
        slices: withDroppedSlices(
          state.slices,
          rows
            .filter((row) => !kept.has(row))
            .map((row) => ({ at: row.at, keys: identityKeys(row.identity) })),
          builtAt
        ),
        forgot: state.forgot || kept.size < rows.length,
      };
    },
    read(state, now, query) {
      const replayState = state.state === null ? {} : { state: state.state };
      if (query === "state") return { ...replayState, ledger: [] };
      const live = (entry: LedgerEntry) => now - entry.at < DELIVERY_LEDGER_TTL_MS;
      const noted = new NotedIdentities();
      for (const record of state.records) noted.note(record);
      const written: LedgerEntry[] = [];
      const uncertain: LedgerEntry[] = [];
      for (const [identity, at] of state.cards) {
        if (noted.has(identity)) continue;
        noted.note(identity);
        (state.forgot ? uncertain : written).push({ ...identity, at: at ?? now });
      }
      const ledger = [...state.records, ...written].filter(live);
      const slices = state.slices.filter(([through]) => sliceLive(through, now));
      const cards = uncertain.filter(live);
      if (slices.length === 0 && cards.length === 0) return { ...replayState, ledger };
      if (query === "whole") {
        throw fence(
          `read pi-envoy.replay-ledger (the entries its record left out: ${slices.length} slices younger than 72 hours and ${cards.length} written cards a dropped record may name)`
        );
      }
      return { ...replayState, ledger, omitted: { slices, uncertain: cards } };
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
      isDroppedSlices(state.slices) &&
      typeof state.forgot === "boolean",
  };
}

/**
 * The omissions a `restore` read's bounded answer hands `DeliveryLedger.restore`: a slice holds a
 * frame maybe while it holds an entry younger than 72 hours and its filter may hold the frame's
 * identity, an uncertain card while it is younger than 72 hours, and `load` reads every entry of
 * the session, as a `whole` read does.
 */
export function replayOmissions(
  omitted: ReplayOmitted,
  load: () => Promise<LedgerSnapshot>
): LedgerOmissions {
  const current = (now: number) => ({
    slices: omitted.slices.filter(([through]) => sliceLive(through, now)),
    cards: omitted.uncertain.filter((entry) => now - entry.at < DELIVERY_LEDGER_TTL_MS),
  });
  return {
    mayHold(identity, now) {
      const { slices, cards } = current(now);
      const named = new NotedIdentities();
      for (const card of cards) named.note(card);
      return named.has(identity) || mayHaveDroppedIn(slices, identityKeys(identity));
    },
    live(now) {
      const { slices, cards } = current(now);
      return slices.reduce((sum, [, count]) => sum + count, 0) + cards.length;
    },
    load,
  };
}

/** The handed notices' ids the window of `heldNoticesReducer` keeps, and the bits of its filter of
 *  the ids that window displaced: 1 KiB. */
const KEPT_HANDED = 16;
const HANDED_BITS = 1 << 13;

type HeldNoticesState = {
  held: [id: string, content: string][];
  handed: string[];
  dropped: string;
  /** Every handed id the window displaced, in a state folded from `init()` alone: `bound` leaves
   *  it out, so a read past a record's bound answers from the full fold. */
  displaced?: string[];
};

/**
 * The replay notices held and not handed, of every branch, in the order first held, each with its
 * first hold's text (`heldReplayNotices`). `step` removes a notice's row when the notice is handed,
 * keeps the 16 ids handed last, a hand again moving its id to the end, and puts each id it
 * displaces in a filter for good, so a record built on the previous record holds the state a
 * record built from every entry holds. A hold of a handed id the window keeps adds no row. A hold
 * of one it displaced does, and a read cannot tell that row from a notice never handed while the
 * filter may hold its id, so the read throws the fence for it.
 */
export function heldNoticesReducer(
  fence: HistoryFence
): SessionReducer<HeldNoticesState, HeldReplayNotice[]> {
  return {
    id: "pi-envoy.held-notices",
    version: 4,
    scope: "file",
    retains: `the replay notices of every branch held and not handed since, the ${KEPT_HANDED} notices' ids handed last, and ${droppedKeysFormat(HANDED_BITS)} of every handed id that window displaced`,
    init: () => ({ held: [], handed: [], dropped: "", displaced: [] }),
    step(state, entry) {
      const data = customEntryData(entry, REPLAY_NOTICE_ENTRY);
      if (typeof data !== "object" || data === null) return;
      const id = stringField(data, "id");
      if (id === undefined) return;
      if (Reflect.get(data, "handed") === true) {
        const row = state.held.findIndex(([held]) => held === id);
        if (row !== -1) state.held.splice(row, 1);
        const at = state.handed.indexOf(id);
        if (at !== -1) state.handed.splice(at, 1);
        state.handed.push(id);
        if (state.handed.length <= KEPT_HANDED) return;
        const displaced = state.handed.splice(0, state.handed.length - KEPT_HANDED);
        state.dropped = withDropped(state.dropped, displaced, HANDED_BITS);
        state.displaced?.push(...displaced);
        return;
      }
      const content = stringField(data, "content");
      if (
        content === undefined ||
        state.handed.includes(id) ||
        state.held.some(([held]) => held === id)
      )
        return;
      state.held.push([id, content]);
    },
    bound: (state) => ({
      held: [...state.held],
      handed: [...state.handed],
      dropped: state.dropped,
    }),
    read(state) {
      const notices: HeldReplayNotice[] = [];
      for (const [id, content] of state.held) {
        if (state.displaced !== undefined) {
          if (state.displaced.includes(id)) continue;
        } else if (mayHaveDropped(state.dropped, id)) {
          throw fence(
            `read pi-envoy.held-notices (whether notice ${id} was handed before the ${KEPT_HANDED} notices handed last)`
          );
        }
        notices.push({ id, content });
      }
      return notices;
    },
    validate: (state): state is HeldNoticesState =>
      isObject(state) &&
      Array.isArray(state.held) &&
      state.held.every(
        (pair) => Array.isArray(pair) && typeof pair[0] === "string" && typeof pair[1] === "string"
      ) &&
      Array.isArray(state.handed) &&
      state.handed.every((id) => typeof id === "string") &&
      isDroppedKeys(state.dropped, HANDED_BITS) &&
      (state.displaced === undefined ||
        (Array.isArray(state.displaced) && state.displaced.every((id) => typeof id === "string"))),
  };
}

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
