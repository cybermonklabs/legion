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

const ENVOY_MESSAGE = "envoy-message";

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

function stringField(value: object, field: string): string | undefined {
  const found: unknown = field in value ? Reflect.get(value, field) : undefined;
  return typeof found === "string" && found !== "" ? found : undefined;
}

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
