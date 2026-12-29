import type { LedgerState } from "@legion/envoy-client/delivery-ledger";
import { decideDelivery, type HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  computeLegacyTakeover,
  type LegacyTakeoverInput,
  type LegacyTrace,
  legacyAttempts,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover";
import type {
  Binding,
  CommandPayload,
  DurableEffect,
  DurableReceipt,
  HostRead,
  HostRecord,
  LegacyEvidence,
  RecordView,
  RowReference,
  TakeoverCheckpoint,
} from "@legion/envoy-client/host/records";
import { relayPosition } from "@legion/envoy-client/host/saved-follows";
import { rememberedTopics } from "@legion/envoy-client/stream-topics";
import { customData, customEntries } from "@legion/pi-shared/custom-entry";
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
  tagOf,
} from "./host-records";
import { consumerSnapshot, newestReplayState, REPLAY_DELIVERED_ENTRY } from "./missed-messages";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

const OLDER_PLUGIN = "pi-transcript";

const MODES = ["aside", "steer"] as const;

function personIdentity(
  { sessionId }: Binding,
  id: string,
  attempt: number,
  mode: (typeof MODES)[number],
  editedAt?: string
): HandledIdentity {
  return {
    sessionId,
    source: "dispatch",
    dedupeKey: `agent.${sessionId}.${id}:${mode}`,
    person: {
      resource: "message",
      id,
      attempt,
      mode,
      target: `session:${sessionId}`,
      ...(editedAt === undefined ? {} : { edited_at: editedAt }),
    },
  };
}

function writtenAt({ entry }: { readonly entry: unknown }, otherwise: number): number {
  const at = Date.parse(stringField(entry, "timestamp") ?? "");
  return Number.isNaN(at) ? otherwise : at;
}

interface PrintedCard {
  readonly identity: HandledIdentity;
  readonly stored: StoredRow;
}

function printedCards(
  { sessionId }: Binding,
  { cards, entries }: JournalSurvey
): readonly PrintedCard[] {
  const keysByEvent = new Map<string, string>();
  for (const data of customEntries(entries, REPLAY_DELIVERED_ENTRY)) {
    const eventId = stringField(data, "event_id");
    const dedupeKey = stringField(data, "dedupe_key");
    if (eventId !== undefined && dedupeKey !== undefined) keysByEvent.set(eventId, dedupeKey);
  }
  return cards.flatMap((stored) => {
    const printed = cardIdentity(sessionId, stored.entry);
    if (printed === undefined) return [];
    const dedupeKey = printed.dedupeKey ?? keysByEvent.get(printed.eventId ?? "");
    return [
      { stored, identity: { ...printed, ...(dedupeKey === undefined ? {} : { dedupeKey }) } },
    ];
  });
}

type PlacedTrace = readonly [ordinal: number, trace: LegacyTrace<StoredRow>];

/** What the older plugin left of each message of which it noted an attempt, in the journal's order. */
function personTraces(
  { sessionId }: Binding,
  { entries, tagged }: JournalSurvey,
  cards: readonly PrintedCard[],
  now: number
): ReadonlyMap<string, readonly LegacyTrace<StoredRow>[]> {
  const found = new Map<string, PlacedTrace[]>();
  for (const [ordinal, entry] of entries.entries()) {
    const data = customData(entry, HANDLED_ATTEMPT_ENTRY);
    const id = stringField(data, "message_id");
    const attempt =
      typeof data === "object" && data !== null && "attempt" in data ? data.attempt : undefined;
    if (id === undefined || typeof attempt !== "number") continue;
    if (!Number.isSafeInteger(attempt) || attempt < 1) continue;
    const noted: PlacedTrace = [ordinal, { kind: "noted", attempt }];
    const traces = found.get(id);
    if (traces === undefined) found.set(id, [noted]);
    else traces.push(noted);
  }
  if (found.size === 0) return new Map();
  const add = (id: unknown, ...placed: PlacedTrace): void => {
    if (typeof id === "string") found.get(id)?.push(placed);
  };
  for (const [ordinal, entry] of entries.entries()) {
    const taken = customData(entry, MESSAGE_TAKEN_ENTRY);
    if (stringField(taken, "session_id") === sessionId) {
      add(stringField(taken, "message_id"), ordinal, { kind: "shown" });
    }
    const stop = customData(entry, STOP_WITHDRAWN_ENTRY);
    const ids: unknown =
      typeof stop === "object" && stop !== null && "messageIds" in stop ? stop.messageIds : [];
    if (!Array.isArray(ids)) continue;
    for (const id of ids) add(id, ordinal, { kind: "stopped", at: writtenAt({ entry }, now) });
  }
  for (const row of tagged) {
    add(tagOf(row), entryLocation(row.row).ordinal, { kind: "shown", row });
  }
  const personKey = `agent.${sessionId}.`;
  for (const { identity, stored: row } of cards) {
    const key = identity.dedupeKey;
    if (key?.startsWith(personKey) !== true) continue;
    const id = key.slice(personKey.length, key.lastIndexOf(":"));
    add(id, entryLocation(row.row).ordinal, { kind: "shown", row });
  }
  return new Map(
    [...found].map(([id, traces]) => [
      id,
      traces.toSorted(([one], [other]) => one - other).map(([, trace]) => trace),
    ])
  );
}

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
  survey: JournalSurvey,
  checkpoint: TakeoverCheckpoint,
  now: number
): Promise<HostRead<readonly HostRecord[]>> {
  const { binding } = records;
  const { entries } = survey;
  const cards = printedCards(binding, survey);
  const traces = personTraces(binding, survey, cards, now);
  const lines = [...traces.values()]
    .flat()
    .flatMap((trace) => (trace.kind === "shown" && trace.row !== undefined ? [trace.row] : []));
  const covering = await coveringReceipt(records, [...survey.cards, ...lines]);
  if (covering.kind === "unavailable") return covering;
  const effect = (stored: StoredRow): DurableEffect | undefined =>
    covering.kind === "found"
      ? {
          kind: "conversation",
          row: stored.row,
          receipt: covering.value,
          confirmedAt: writtenAt(stored, now),
        }
      : undefined;

  const evidenceOf = (id: string, row: StoredRow | undefined): LegacyEvidence => {
    const shown = row === undefined ? undefined : effect(row);
    if (shown !== undefined) return { kind: "conversation", effect: shown };
    return {
      kind: "take",
      source: OLDER_PLUGIN,
      fingerprint: id,
      ...(row === undefined ? {} : { takenAt: writtenAt(row, now) }),
    };
  };
  const people: { readonly identity: HandledIdentity; readonly evidence?: LegacyEvidence }[] = [];
  for (const [id, left] of traces) {
    for (const [attempt, end] of legacyAttempts(left)) {
      const stoppedAt = end?.kind === "stopped" ? new Date(end.at).toISOString() : undefined;
      const row = end?.kind === "shown" ? end.row : undefined;
      for (const mode of MODES) {
        people.push({
          identity: personIdentity(binding, id, attempt, mode, stoppedAt),
          ...(end === undefined ? {} : { evidence: evidenceOf(id, row) }),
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
  for (const { identity, stored } of cards) {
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
    batch.push(
      record.kind === "follow-change" && record.payload.operation === "replace"
        ? { ...record, payload: { ...record.payload, ...unfollowedIn(state) } }
        : record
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
