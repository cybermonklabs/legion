import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  type LedgerIdentity,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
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

export function deliveredByOlderPlugin(
  entries: readonly unknown[],
  { eventId, dedupeKey }: Pick<HandledIdentity, "dedupeKey" | "eventId">
): boolean {
  return customEntries(entries, REPLAY_DELIVERED_ENTRY).some(
    (data) =>
      (eventId !== undefined && stringField(data, "event_id") === eventId) ||
      (dedupeKey !== undefined && stringField(data, "dedupe_key") === dedupeKey)
  );
}

export interface ReplayNotices {
  readonly held: readonly HeldReplayNotice[];
  readonly handed: ReadonlySet<string>;
}

export const hasLastingId = (noticeId: string): boolean =>
  /^(?:answer-lost|answer-waits|gap):/.test(noticeId);

function writtenNoticeId(entry: unknown): string | undefined {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (stringField(entry, "customType") !== ENVOY_MESSAGE) return undefined;
  const identity: unknown = storedFacts(entry).details?.envoyIdentity;
  return stringField(identity, "source") === "envoy" ? stringField(identity, "eventId") : undefined;
}

export function replayNotices(entries: readonly unknown[]): ReplayNotices {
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
  for (const entry of entries) {
    const id = writtenNoticeId(entry);
    if (id !== undefined) handed.add(id);
  }
  const notices: HeldReplayNotice[] = [];
  for (const [id, content] of held) {
    if (!handed.has(id)) notices.push({ id, content });
  }
  return { held: notices, handed };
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
