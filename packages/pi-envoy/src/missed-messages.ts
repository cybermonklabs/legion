import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import {
  type LedgerIdentity,
  type LedgerState,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import { UNREACHED_RETRY_TEXT } from "@legion/envoy-client/inbound-outage";
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity";
import { customEntries } from "@legion/pi-shared/custom-entry";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import { storedFacts, stringField } from "@legion/pi-shared/read-once";
import { decode } from "@toon-format/toon";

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

const RESTORED_AUTOMATIC_DETAILS: ReadonlySet<string> = new Set([
  "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now.",
  "The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.",
  "Envoy can use this session's message records again, and each message that waited arrives now.",
]);

const KNOWN_CONNECTION_BASE_DETAILS: ReadonlySet<string> = new Set([
  "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted.",
  "This session's registration is not recorded for certain: the listener's message bus did not answer in time, so the listener may or may not have recorded it. Envoy messages may still reach the session, but nothing confirms it until a registration is accepted. Everything else works, and the session registers again at every heartbeat.",
]);

const UNREACHED_SHAPE_PREFIX =
  "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works; ";
const UNREACHED_SHAPE_SUFFIX =
  "; what the stream stored meanwhile arrives once a registration is accepted.";
const UNREACHED_RETRY_ONCE_PREFIX = "retrying once in ";
const UNREACHED_RETRY_ONCE_SUFFIX = " s, then every heartbeat";

const TELLING_SUFFIX_PATTERN =
  /^ Inbound was unavailable (\d+) times since (\d{4}-\d{2}-\d{2}T\d{2}:\d{2})Z; each one is logged, and a later card comes only where none came in the hour before or the outage worsened\.$/;

const RECORDS_ROUTINE_OUTER_PREFIX = "Envoy cannot use this session's message records (";
const RECORDS_ROUTINE_OUTER_SUFFIX =
  "). Messages wait until it can, and none is lost. Everything else works.";

function isKnownRetrying(retrying: string): boolean {
  if (retrying === UNREACHED_RETRY_TEXT) return true;
  if (
    retrying.startsWith(UNREACHED_RETRY_ONCE_PREFIX) &&
    retrying.endsWith(UNREACHED_RETRY_ONCE_SUFFIX)
  ) {
    const n = retrying.slice(
      UNREACHED_RETRY_ONCE_PREFIX.length,
      retrying.length - UNREACHED_RETRY_ONCE_SUFFIX.length
    );
    return n.length > 0 && /^\d+$/.test(n);
  }
  return false;
}

function isKnownTellingSuffix(suffix: string): boolean {
  const match = TELLING_SUFFIX_PATTERN.exec(suffix);
  return match !== null && parseInt(match[1]!, 10) >= 2;
}

function isAutomaticUnavailableDetail(detail: string): boolean {
  for (const base of KNOWN_CONNECTION_BASE_DETAILS) {
    if (detail === base) return true;
    if (detail.startsWith(base) && isKnownTellingSuffix(detail.slice(base.length))) return true;
  }
  if (detail.startsWith(UNREACHED_SHAPE_PREFIX)) {
    const rest = detail.slice(UNREACHED_SHAPE_PREFIX.length);
    const suffixStart = rest.indexOf(UNREACHED_SHAPE_SUFFIX);
    if (suffixStart >= 0) {
      const retrying = rest.slice(0, suffixStart);
      const afterBase = rest.slice(suffixStart + UNREACHED_SHAPE_SUFFIX.length);
      if (isKnownRetrying(retrying)) {
        return afterBase === "" || isKnownTellingSuffix(afterBase);
      }
    }
  }
  if (
    detail.startsWith(RECORDS_ROUTINE_OUTER_PREFIX) &&
    detail.endsWith(RECORDS_ROUTINE_OUTER_SUFFIX)
  ) {
    const place = detail.slice(
      RECORDS_ROUTINE_OUTER_PREFIX.length,
      detail.length - RECORDS_ROUTINE_OUTER_SUFFIX.length
    );
    return place.length > 0;
  }
  return false;
}

function isObsoleteConnectionNotice(content: string): boolean {
  let decoded: unknown;
  try {
    decoded = decode(content);
  } catch {
    return false;
  }
  if (typeof decoded !== "object" || decoded === null) return false;
  const envoy = Reflect.get(decoded, "envoy");
  if (typeof envoy !== "object" || envoy === null) return false;
  const notice = Reflect.get(envoy, "notice");
  if (typeof notice !== "string") return false;
  const detail = Reflect.get(envoy, "detail");
  if (typeof detail !== "string") return false;
  if (notice === "Envoy inbound restored") return RESTORED_AUTOMATIC_DETAILS.has(detail);
  if (notice === "Envoy inbound unavailable") return isAutomaticUnavailableDetail(detail);
  return false;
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
    if (content !== undefined && !held.has(id) && !isObsoleteConnectionNotice(content)) {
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
