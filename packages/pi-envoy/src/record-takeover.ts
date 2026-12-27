import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery";
import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import {
  decideDelivery,
  type HandledIdentity,
  type PersonIdentity,
} from "@legion/envoy-client/host/identity";
import {
  computeLegacyTakeover,
  type LegacyTakeoverInput,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover";
import type {
  Binding,
  CommandPayload,
  DurableEffect,
  DurableReceipt,
  HostRead,
  HostRecord,
  HostRecordPayloads,
  LegacyEvidence,
  RecordView,
  RowReference,
  TakeoverCheckpoint,
} from "@legion/envoy-client/host/records";
import { rememberedTopics } from "@legion/envoy-client/stream-topics";
import { customEntries } from "@legion/pi-shared/custom-entry";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { stringField } from "@legion/pi-shared/read-once";
import { commandReceipts } from "./dispatch-command-receipts";
import {
  cardIdentity,
  type EntryRecords,
  entryLocation,
  hostRecord,
  type JournalSurvey,
  type StoredRow,
} from "./host-records";
import { consumerSnapshot, newestReplayState, REPLAY_DELIVERED_ENTRY } from "./missed-messages";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

const OLDER_PLUGIN = "pi-transcript";

/** The stream name of a position saved before the session learned its stream. */
const UNBOUND_STREAM = "legacy-unbound";

const MODES = ["aside", "steer"] as const;

function personIdentity(
  { sessionId }: Binding,
  id: string,
  attempt: number,
  mode: (typeof MODES)[number],
  resource: PersonIdentity["resource"] = "message"
): HandledIdentity {
  return {
    sessionId,
    source: "dispatch",
    dedupeKey: `agent.${sessionId}.${id}:${mode}`,
    person: {
      resource,
      id,
      attempt,
      mode,
      target: `session:${sessionId}`,
      ...(resource === "comment" ? { direct: true } : {}),
    },
  };
}

function writtenAt({ entry }: StoredRow, otherwise: number): number {
  const at = Date.parse(stringField(entry, "timestamp") ?? "");
  return Number.isNaN(at) ? otherwise : at;
}

/** The messages an older plugin recorded as taken by a run, or as withdrawn by a Stop. */
function settledMessages(entries: readonly unknown[], sessionId: string): ReadonlySet<string> {
  const settled = new Set<string>();
  for (const taken of customEntries(entries, MESSAGE_TAKEN_ENTRY)) {
    const id = stringField(taken, "message_id");
    if (id !== undefined && stringField(taken, "session_id") === sessionId) settled.add(id);
  }
  for (const stop of customEntries(entries, STOP_WITHDRAWN_ENTRY)) {
    const ids: unknown =
      typeof stop === "object" && stop !== null && "messageIds" in stop ? stop.messageIds : [];
    if (!Array.isArray(ids)) continue;
    for (const id of ids) if (typeof id === "string" && id !== "") settled.add(id);
  }
  return settled;
}

/** One confirmation of the newest imported row, which covers each row before it. */
async function coveringReceipt(
  { binding, store }: EntryRecords,
  rows: readonly StoredRow[]
): Promise<HostRead<DurableReceipt>> {
  if (store.capability !== "confirmed") return { kind: "absent" };
  let newest: RowReference | undefined;
  for (const { row } of rows) {
    if (newest === undefined || entryLocation(row).ordinal > entryLocation(newest).ordinal) {
      newest = row;
    }
  }
  if (newest === undefined) return { kind: "absent" };
  const confirmed = await store.confirmRow(binding, newest);
  if (confirmed.kind === "absent") {
    return { kind: "unavailable", reason: "a row changed while its journal was taken over" };
  }
  return confirmed.kind === "found" ? { kind: "found", value: confirmed.value.receipt } : confirmed;
}

function olderCommands(
  binding: Binding,
  entries: readonly unknown[],
  now: number
): readonly CommandPayload[] {
  const commands: CommandPayload[] = [];
  for (const receipt of commandReceipts(entries, binding.sessionId).values()) {
    const { message_id: id, attempt, state } = receipt;
    const launched = state === "shell-launching" || state === "shell-started" || state === "spent";
    if (receipt.host_records === true || (!launched && state !== "answered")) continue;
    for (const mode of MODES) {
      const identity = personIdentity(binding, id, attempt, mode);
      const command = "!an older plugin's command";
      commands.push(
        launched
          ? { identity, command, state: "started" }
          : {
              identity,
              command,
              state: "answered",
              answer: {
                kind: "dispatch-answer",
                resource: "message",
                id,
                attempt,
                mode,
                target: `session:${binding.sessionId}`,
                confirmedAt: now,
              },
            }
      );
    }
  }
  return commands;
}

/**
 * The records of a session as its deliveries may use them. A journal that was used before its first
 * record, or that an older plugin wrote since, is first read whole into them.
 */
export async function takeOverRecords(
  records: EntryRecords,
  now: number
): Promise<HostRead<RecordView>> {
  const { binding, store } = records;
  const confirmed = await records.confirmRecords();
  if (confirmed.kind === "unavailable") return confirmed;
  if (confirmed.kind === "absent") {
    return { kind: "unavailable", reason: "the newest entry of records left the journal" };
  }
  const read = await store.read(binding);
  if (read.kind !== "found") return read;
  const surveyed = await records.survey();
  if (surveyed.kind !== "found") return surveyed;
  const view = read.value;
  const { olderEntries, used } = surveyed.value;
  if (view.initialization === undefined && !used) return read;
  const checkpoint: TakeoverCheckpoint = {
    sources:
      olderEntries === 0
        ? []
        : [{ source: OLDER_PLUGIN, incarnation: binding.journalId, position: olderEntries }],
  };
  if (!needsLegacyTakeover(view, checkpoint)) return read;
  const batch = await takeoverBatch(records, view, surveyed.value, checkpoint, now);
  if (batch.kind !== "found") return batch;
  const saved = await store.append(binding, batch.value);
  return saved.kind === "unavailable" ? saved : store.read(binding);
}

async function takeoverBatch(
  records: EntryRecords,
  view: RecordView,
  { entries, cards, tagged }: JournalSurvey,
  checkpoint: TakeoverCheckpoint,
  now: number
): Promise<HostRead<readonly HostRecord[]>> {
  const { binding } = records;
  const typed = new Map<string, StoredRow>();
  const attempts = customEntries(entries, HANDLED_ATTEMPT_ENTRY).flatMap((data) => {
    const id = stringField(data, "message_id");
    const attempt =
      typeof data === "object" && data !== null && "attempt" in data ? data.attempt : undefined;
    return id !== undefined &&
      typeof attempt === "number" &&
      Number.isSafeInteger(attempt) &&
      attempt > 0
      ? [{ id, attempt }]
      : [];
  });
  for (const { id } of attempts) {
    const row = tagged.get(id)?.at(-1);
    if (row !== undefined) typed.set(id, row);
  }
  const covering = await coveringReceipt(records, [...cards, ...typed.values()]);
  if (covering.kind === "unavailable") return covering;
  const effect = (stored: StoredRow): DurableEffect | undefined =>
    covering.kind === "found"
      ? {
          kind: "conversation",
          row: stored.row,
          receipt: covering.value,
          // A Retry counts its 72 hours from when the message was shown, and not from this start.
          confirmedAt: writtenAt(stored, now),
        }
      : undefined;

  const settled = settledMessages(entries, binding.sessionId);
  const people: { readonly identity: HandledIdentity; readonly evidence?: LegacyEvidence }[] = [];
  for (const { id, attempt } of attempts) {
    const row = typed.get(id);
    const shown = row === undefined ? undefined : effect(row);
    const taken: LegacyEvidence = {
      kind: "take",
      source: OLDER_PLUGIN,
      fingerprint: id,
      ...(row === undefined ? {} : { takenAt: writtenAt(row, now) }),
    };
    const evidence: LegacyEvidence | undefined =
      shown !== undefined
        ? { kind: "conversation", effect: shown }
        : row !== undefined || settled.has(id)
          ? taken
          : undefined;
    // An older entry names a person's words by id alone, and a message and a comment never share one.
    for (const resource of ["message", "comment"] as const) {
      for (const mode of MODES) {
        people.push({
          identity: personIdentity(binding, id, attempt, mode, resource),
          ...(evidence === undefined ? {} : { evidence }),
        });
      }
    }
  }

  const state = newestReplayState(entries);
  const follows: LegacyTakeoverInput["follows"] =
    state === undefined
      ? { kind: "retain" }
      : { kind: "replace", topics: rememberedTopics(state.topics) };
  const computed = computeLegacyTakeover({
    binding,
    view,
    now,
    checkpoint,
    follows,
    rows: [],
    people,
    commands: olderCommands(binding, entries, now),
  });
  if (computed.kind !== "found") return computed;

  const batch: HostRecord[] = [];
  const imported = new Set<string>();
  const keysByEvent = new Map<string, string>();
  for (const data of customEntries(entries, REPLAY_DELIVERED_ENTRY)) {
    const eventId = stringField(data, "event_id");
    const dedupeKey = stringField(data, "dedupe_key");
    if (eventId !== undefined && dedupeKey !== undefined) keysByEvent.set(eventId, dedupeKey);
  }
  for (const stored of cards) {
    const printed = cardIdentity(binding.sessionId, stored.entry);
    if (printed === undefined) continue;
    const dedupeKey = printed.dedupeKey ?? keysByEvent.get(printed.eventId ?? "");
    const identity = dedupeKey === undefined ? printed : { ...printed, dedupeKey };
    const exact = JSON.stringify([identity.source, identity.sender, identity.eventId]);
    if (imported.has(exact)) continue;
    imported.add(exact);
    if (decideDelivery(view, identity, undefined, now).kind === "handled") continue;
    const shown = effect(stored);
    batch.push(
      hostRecord(
        binding,
        "completion",
        shown === undefined
          ? {
              identity,
              confirmation: "unconfirmed-host",
              outcome: {
                kind: "conversation",
                shown: true,
                row: stored.row,
                writtenAt: writtenAt(stored, now),
              },
            }
          : {
              identity,
              confirmation: "confirmed",
              outcome: {
                kind: "legacy-unknown",
                shown: "unknown",
                evidence: { kind: "conversation", effect: shown },
              },
            },
        now
      )
    );
  }
  const position = consumerSnapshot(entries, binding.sessionId);
  if (position !== undefined) {
    batch.push(hostRecord(binding, "relay-position", relayPosition(position), now));
  }
  for (const record of computed.value) {
    // A later takeover can compute the same content again, which must not reuse this one's id.
    const id = crypto.randomUUID();
    batch.push(
      record.kind === "follow-change" && record.payload.operation === "replace"
        ? { ...record, id, payload: { ...record.payload, ...unfollowedIn(state) } }
        : { ...record, id }
    );
  }
  return { kind: "found", value: batch };
}

function unfollowedIn(state: LedgerState | undefined) {
  return {
    unfollowed: state?.unfollowed ?? [],
    unreleasedShortKeys: state?.unreleasedShortKeys ?? [],
  };
}

/** One record holds the position with every follow time, so that a crash cannot part them. */
export function relayPosition({
  resume,
  ...position
}: ConsumerDeliverySnapshot): HostRecordPayloads["relay-position"] {
  return {
    ...position,
    consumer: resume?.stream_id ?? UNBOUND_STREAM,
    sequence: resume?.seq ?? 0,
  };
}

export function followChange(state: LedgerState): HostRecordPayloads["follow-change"] {
  return { operation: "replace", topics: state.topics, ...unfollowedIn(state) };
}

export interface SavedFollows {
  readonly state: LedgerState | undefined;
  readonly position: ConsumerDeliverySnapshot | undefined;
}

/** The follows, their times and the relay position that a session's records hold. */
export function savedFollows(view: RecordView): SavedFollows {
  let state: LedgerState | undefined;
  let position: ConsumerDeliverySnapshot | undefined;
  for (const { record } of view.records) {
    if (record?.kind === "follow-change" && record.payload.operation === "replace") {
      const { topics, unfollowed = [], unreleasedShortKeys = [] } = record.payload;
      state = {
        topics: [...topics],
        ...(unfollowed.length === 0 ? {} : { unfollowed: [...unfollowed] }),
        ...(unreleasedShortKeys.length === 0
          ? {}
          : { unreleasedShortKeys: [...unreleasedShortKeys] }),
      };
    }
    if (record?.kind !== "relay-position") continue;
    const { consumer, sequence, ...times } = record.payload;
    const resume =
      consumer === UNBOUND_STREAM ? position?.resume : { stream_id: consumer, seq: sequence };
    position = ConsumerDeliverySnapshotSchema.parse({
      // A position saved without its follows leaves the ones saved before it as they are.
      ...(times.follows === undefined ? position : times),
      resume,
    });
  }
  return { state, position };
}
