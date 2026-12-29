import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  type LedgerEntry,
  LedgerEntrySchema,
  type LedgerIdentity,
  type LedgerSnapshot,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import { customEntries } from "@legion/pi-shared/custom-entry";
import { storedFacts, stringField } from "@legion/pi-shared/read-once";

export const ENVOY_MESSAGE = "envoy-message";

export const REPLAY_DELIVERED_ENTRY = "envoy-replay-delivered";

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
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null) continue;
    if (stringField(entry, "type") !== "custom_message") continue;
    const identity = writtenCardIdentity(entry);
    if (identity === undefined) continue;
    if (
      (identity.event_id !== undefined && events.has(identity.event_id)) ||
      (identity.dedupe_key !== undefined && keys.has(identity.dedupe_key))
    ) {
      continue;
    }
    note(identity);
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
  let gap_floor: ConsumerDeliverySnapshot["gap_floor"];
  let gap_pending: ConsumerDeliverySnapshot["gap_pending"];
  let gapResolved = false;
  let follows: ConsumerDeliverySnapshot["follows"] | undefined;
  for (let index = states.length - 1; index >= 0; index -= 1) {
    const state = states[index];
    if (typeof state !== "object" || state === null) continue;
    if (stringField(state, "session_id") !== sessionID) continue;
    const parsed = ConsumerDeliverySnapshotSchema.safeParse(state);
    if (!parsed.success) continue;
    found = true;
    if (resume === undefined) resume = parsed.data.resume;
    if (!gapResolved) {
      gap_floor = parsed.data.gap_floor;
      gap_pending = parsed.data.gap_pending;
      gapResolved = true;
    }
    if (follows === undefined && "follows" in state) follows = parsed.data.follows;
    if (resume !== undefined && follows !== undefined && gapResolved) break;
  }
  if (!found) return undefined;
  return {
    ...(resume === undefined ? {} : { resume }),
    ...(gap_floor === undefined ? {} : { gap_floor }),
    ...(gap_pending ? { gap_pending: true } : {}),
    follows: follows ?? {},
  };
}
