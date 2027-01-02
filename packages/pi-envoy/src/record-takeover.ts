import { type LedgerState, LedgerStateSchema } from "@legion/envoy-client/delivery-ledger";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  type LegacyTakeoverInput,
  type LegacyTrace,
  legacyAttempts,
  legacyCardIdentity,
  legacyTakeoverSteps,
  needsLegacyTakeover,
} from "@legion/envoy-client/host/legacy-takeover";
import {
  type Binding,
  type CommandPayload,
  type DurableEffect,
  decodeHostRecord,
  type HostRead,
  type HostRecord,
  hostRecord,
  type LegacyEvidence,
  type RecordView,
  type TakeoverCheckpoint,
} from "@legion/envoy-client/host/records";
import {
  relayPosition,
  savedFollows,
  withoutEmptyTopics,
} from "@legion/envoy-client/host/saved-follows";
import { rememberedTopics } from "@legion/envoy-client/stream-topics";
import { customData, customEntries } from "@legion/pi-shared/custom-entry";
import {
  HANDLED_ATTEMPT_ENTRY,
  HOST_RECORD_ENTRY,
  hostRecordsFromEntry,
} from "@legion/pi-shared/dispatch-user-turn";
import { stringField } from "@legion/pi-shared/read-once";
import { commandReceipts } from "./dispatch-command-receipts";
import {
  cardIdentity,
  type EntryRecords,
  entryLocation,
  entryReceipt,
  type JournalSurvey,
  type RecordSlice,
  type StoredRow,
  tagOf,
} from "./host-records";
import {
  consumerSnapshot,
  newestReplayState,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_STATE_ENTRY,
} from "./missed-messages";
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
      resource: "comment",
      id,
      attempt,
      mode,
      target: `session:${sessionId}`,
      direct: true,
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

async function printedCards(
  { sessionId }: Binding,
  { cards, entries }: JournalSurvey,
  pace: RecordSlice
): Promise<readonly PrintedCard[]> {
  const keysByEvent = new Map<string, string>();
  for (const data of customEntries(entries, REPLAY_DELIVERED_ENTRY)) {
    const eventId = stringField(data, "event_id");
    const dedupeKey = stringField(data, "dedupe_key");
    if (eventId !== undefined && dedupeKey !== undefined) keysByEvent.set(eventId, dedupeKey);
  }
  const printed: PrintedCard[] = [];
  for (const stored of cards) {
    if (pace.spent) await pace.next();
    const identity = cardIdentity(sessionId, stored.entry);
    if (identity === undefined) continue;
    const dedupeKey = identity.dedupeKey ?? keysByEvent.get(identity.eventId ?? "");
    printed.push({ stored, identity: legacyCardIdentity(identity, dedupeKey) });
  }
  return printed;
}

type PlacedTrace = readonly [ordinal: number, trace: LegacyTrace<StoredRow>];

async function personTraces(
  { sessionId }: Binding,
  { entries, tagged, copiedThrough, olderCopiedThrough }: JournalSurvey,
  cards: readonly PrintedCard[],
  now: number,
  pace: RecordSlice
): Promise<ReadonlyMap<string, readonly LegacyTrace<StoredRow>[]>> {
  const found = new Map<string, PlacedTrace[]>();
  for (const [ordinal, entry] of entries.entries()) {
    if (pace.spent) await pace.next();
    const data = customData(entry, HANDLED_ATTEMPT_ENTRY);
    const id = stringField(data, "message_id");
    const attempt =
      typeof data === "object" && data !== null && "attempt" in data ? data.attempt : undefined;
    if (id === undefined || typeof attempt !== "number") continue;
    if (!Number.isSafeInteger(attempt) || attempt < 1) continue;
    if (copiedThrough >= 0 || ordinal <= olderCopiedThrough) {
      const following = entries.slice(ordinal + 1);
      const next = following.findIndex(
        (candidate) =>
          stringField(customData(candidate, HANDLED_ATTEMPT_ENTRY), "message_id") === id
      );
      const own = (next < 0 ? following : following.slice(0, next)).some((candidate) => {
        const taken = customData(candidate, MESSAGE_TAKEN_ENTRY);
        return (
          stringField(taken, "session_id") === sessionId && stringField(taken, "message_id") === id
        );
      });
      if (!own) continue;
    }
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
    if (pace.spent) await pace.next();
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
    if (identity.source !== "dispatch" || key?.startsWith(personKey) !== true) continue;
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
                resource: "comment",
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

type NamedOnly = <Saved extends object>(saved: Saved) => Saved;

async function copiedFollows(
  binding: Binding,
  entries: readonly unknown[],
  named: NamedOnly,
  pace: RecordSlice
): Promise<LedgerState | undefined> {
  const records: RecordView["records"][number][] = [];
  const taken = new Set<string>();
  for (const entry of entries) {
    if (pace.spent) await pace.next();
    const data = customData(entry, REPLAY_STATE_ENTRY);
    const state = data === undefined ? undefined : LedgerStateSchema.safeParse(data);
    if (state?.success === true) {
      records.length = 0;
      records.push({
        raw: "",
        record: hostRecord(
          binding,
          "follow-change",
          { operation: "replace", ...named(state.data) },
          0
        ),
      });
    }
    if (stringField(entry, "customType") !== HOST_RECORD_ENTRY) continue;
    for (const raw of hostRecordsFromEntry(entry) ?? []) {
      if (stringField(raw, "kind") !== "follow-change") continue;
      const decoded = decodeHostRecord(raw);
      if (decoded.kind !== "found" || decoded.value.record?.kind !== "follow-change") continue;
      const { id } = decoded.value.record;
      if (taken.has(id)) continue;
      taken.add(id);
      records.push(decoded.value);
    }
  }
  return savedFollows({ records }).state;
}

export async function takeOverRecords(
  records: EntryRecords,
  now: number,
  emptyTopicLeftOut: () => void,
  partRecords: number
): Promise<HostRead<RecordView>> {
  const named: NamedOnly = (older) => withoutEmptyTopics(older, emptyTopicLeftOut);
  const { binding, store } = records;
  const saved = await records.untilSaved();
  if (saved.kind !== "found") return saved;
  const read = await store.read(binding);
  if (read.kind !== "found") return read;
  const surveyed = await records.survey();
  if (surveyed.kind !== "found") return surveyed;
  const pace = records.slice();
  const view = read.value;
  const { olderEntries, used } = surveyed.value;
  if (
    view.initialization === undefined &&
    !used &&
    (await copiedFollows(binding, surveyed.value.entries, named, pace)) === undefined
  )
    return read;
  const checkpoint: TakeoverCheckpoint = {
    sources:
      olderEntries === 0
        ? []
        : [{ source: OLDER_PLUGIN, incarnation: binding.journalId, position: olderEntries }],
  };
  if (!needsLegacyTakeover(view, checkpoint)) return read;
  const batch = await takeoverBatch(records, view, surveyed.value, checkpoint, now, named, pace);
  if (batch.kind !== "found") return batch;
  const completions = batch.value.filter(({ kind }) => kind === "completion");
  const parts: (readonly HostRecord[])[] = [];
  for (let at = 0; at < completions.length; at += partRecords) {
    parts.push(completions.slice(at, at + partRecords));
  }
  parts.push(batch.value.filter(({ kind }) => kind !== "completion"));
  for (const part of parts) {
    if (pace.spent) await pace.next();
    const appended = await records.appendPart(part);
    if (appended.kind === "unavailable") return appended;
  }
  return store.read(binding);
}

async function takeoverBatch(
  records: EntryRecords,
  view: RecordView,
  survey: JournalSurvey,
  checkpoint: TakeoverCheckpoint,
  now: number,
  named: NamedOnly,
  pace: RecordSlice
): Promise<HostRead<readonly HostRecord[]>> {
  const { binding } = records;
  const { entries } = survey;
  const cards = await printedCards(binding, survey, pace);
  const traces = await personTraces(binding, survey, cards, now, pace);
  const effect = (stored: StoredRow): DurableEffect => ({
    kind: "conversation",
    row: stored.row,
    receipt: entryReceipt(stored.row),
    confirmedAt: writtenAt(stored, now),
  });

  const evidenceOf = (id: string, row: StoredRow | undefined): LegacyEvidence => {
    if (row !== undefined) return { kind: "conversation", effect: effect(row) };
    return { kind: "take", source: OLDER_PLUGIN, fingerprint: id };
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

  const newest = newestReplayState(entries);
  const state =
    view.initialization === undefined
      ? await copiedFollows(binding, entries, named, pace)
      : newest && named(newest);
  const follows: LegacyTakeoverInput["follows"] =
    state === undefined
      ? { kind: "retain" }
      : {
          ...state,
          kind: "replace",
          topics: rememberedTopics(state.topics),
          unfollowed: state.unfollowed ?? [],
          unreleasedShortKeys: state.unreleasedShortKeys ?? [],
        };
  const steps = legacyTakeoverSteps({
    binding,
    view,
    now,
    checkpoint,
    follows,
    rows: cards.map(({ identity, stored }) => ({ identity, effect: effect(stored) })),
    people,
    commands: olderCommands(binding, entries, now),
  });
  let step = steps.next();
  while (step.done !== true) {
    if (pace.spent) await pace.next();
    step = steps.next();
  }
  const computed = step.value;
  if (computed.kind !== "found") return computed;

  const batch: HostRecord[] = [];
  const position =
    survey.copiedThrough < 0 ? consumerSnapshot(entries, binding.sessionId) : undefined;
  if (position !== undefined) {
    batch.push(hostRecord(binding, "relay-position", relayPosition(named(position)), now));
  }
  batch.push(...computed.value);
  return { kind: "found", value: batch };
}
