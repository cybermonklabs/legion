import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  type LedgerIdentity,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { customEntries } from "@legion/pi-shared/custom-entry";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import { storedFacts, stringField } from "@legion/pi-shared/read-once";

export const ENVOY_MESSAGE = "envoy-message";

export function withRepeatNote(
  content: string | readonly ContentBlock[]
): string | readonly ContentBlock[] {
  return typeof content === "string"
    ? `${content}\n${MAY_BE_A_REPEAT}`
    : [...content, { type: "text", text: MAY_BE_A_REPEAT }];
}

export const REPLAY_DELIVERED_ENTRY = "envoy-replay-delivered";

export const REPLAY_STATE_ENTRY = "envoy-replay-state";

export const REPLAY_NOTICE_ENTRY = "envoy-replay-notice";

export const CONSUMER_STATE_ENTRY = "envoy-consumer-state";

export interface HeldReplayNotice {
  readonly id: string;
  readonly content: string;
  readonly once: boolean;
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

export interface ReplayNotices {
  readonly held: readonly HeldReplayNotice[];
  readonly handed: ReadonlySet<string>;
}

export function writtenNoticeId(entry: unknown): string | undefined {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (stringField(entry, "customType") !== ENVOY_MESSAGE) return undefined;
  const { details } = storedFacts(entry);
  return details?.localNotice === true ? stringField(details.envoyIdentity, "eventId") : undefined;
}

export function replayNotices(entries: readonly unknown[]): ReplayNotices {
  const held = new Map<string, HeldReplayNotice>();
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
    if (content !== undefined && !held.has(id)) {
      held.set(id, { id, content, once: Reflect.get(data, "once") === true });
    }
  }
  for (const entry of entries) {
    const id = writtenNoticeId(entry);
    if (id !== undefined) handed.add(id);
  }
  return { held: [...held.values()].filter(({ id }) => !handed.has(id)), handed };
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
