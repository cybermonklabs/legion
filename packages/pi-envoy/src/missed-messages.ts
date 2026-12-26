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
import { customData, customEntries } from "@legion/pi-shared/custom-entry";
import {
  droppedKeysFormat,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";
import { storedFacts, stringField } from "@legion/pi-shared/read-once";
import {
  DROPPED_SLICES_FORMAT,
  type DroppedSlice,
  isDroppedSlices,
  mayHaveDroppedIn,
  sliceLive,
  withDroppedSlices,
} from "./dropped-slices";
import { entryTime } from "./session-records";

const ENVOY_MESSAGE = "envoy-message";

export const REPLAY_DELIVERED_ENTRY = "envoy-replay-delivered";

export function branchRecordTime(data: unknown): { event: string; at: number } | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const event = "event_id" in data ? data.event_id : undefined;
  const at = "at" in data ? data.at : undefined;
  return typeof event === "string" && typeof at === "number" ? { event, at } : undefined;
}

export const REPLAY_STATE_ENTRY = "envoy-replay-state";

export const REPLAY_NOTICE_ENTRY = "envoy-replay-notice";

export const CONSUMER_STATE_ENTRY = "envoy-consumer-state";

export interface HeldReplayNotice {
  readonly id: string;
  readonly content: string;
}

export function newestReplayState(entries: readonly unknown[]): LedgerState | undefined {
  const states = customEntries(entries, REPLAY_STATE_ENTRY);
  for (let index = states.length - 1; index >= 0; index -= 1) {
    const parsed = LedgerStateSchema.safeParse(states[index]);
    if (parsed.success) return parsed.data;
  }
  return undefined;
}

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

export function writtenCardIdentity(message: unknown): LedgerIdentity | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (stringField(message, "customType") !== ENVOY_MESSAGE) return undefined;
  const { cardEvent, details } = storedFacts(message);
  const eventID = stringField(details, "event_id");
  const key = stringField(details, "dedupe_key");
  if (eventID !== undefined || key !== undefined) {
    return {
      ...(eventID === undefined ? {} : { event_id: eventID }),
      ...(key === undefined ? {} : { dedupe_key: key }),
    };
  }
  return cardEvent === undefined ? undefined : { event_id: cardEvent };
}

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

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

const KEPT_ENTRIES = 128;
const KEPT_ENTRY_BYTES = 16_384;

export interface ReplayOmitted {
  readonly slices: readonly DroppedSlice[];
  readonly uncertain: readonly LedgerEntry[];
}

export interface ReplayRead extends LedgerSnapshot {
  readonly omitted?: ReplayOmitted;
}

export type ReplayQuery = "state" | "restore" | "whole";

interface ReplayLedgerState {
  records: LedgerEntry[];
  cards: [identity: LedgerIdentity, at: number | null][];
  state: LedgerState | null;
  slices: DroppedSlice[];
  forgot: boolean;
}

function identityKeys(identity: LedgerIdentity): string[] {
  return [
    ...(identity.event_id === undefined ? [] : [`event:${identity.event_id}`]),
    ...(identity.dedupe_key === undefined ? [] : [`key:${identity.dedupe_key}`]),
  ];
}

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
        if (entry.customType === REPLAY_DELIVERED_ENTRY) {
          const record = LedgerEntrySchema.safeParse(entry.data);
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

const KEPT_HANDED = 16;
const HANDED_BITS = 1 << 13;

type HeldNoticesState = {
  held: [id: string, content: string][];
  handed: string[];
  dropped: string;
  displaced?: string[];
};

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
      const data = customData(entry, REPLAY_NOTICE_ENTRY);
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

interface ConsumerRecord {
  resume?: ConsumerDeliverySnapshot["resume"];
  follows?: ConsumerDeliverySnapshot["follows"];
}

type ConsumerState = { sessions: [session: string, record: ConsumerRecord][] };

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
    const data = customData(entry, CONSUMER_STATE_ENTRY);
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
