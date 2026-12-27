import { randomUUID } from "node:crypto";
import type { ConsumerFrame } from "@legion/envoy-client/consumer-delivery";
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery";
import { messageFor } from "@legion/envoy-client/errors";
import {
  attemptKey,
  type HandledIdentity,
  HandledIdentitySchema,
  identitiesMatch,
  PersonIdentitySchema,
} from "@legion/envoy-client/host/identity";
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  createRecordProjection,
  type DurableEffect,
  type DurableReceipt,
  type HostRead,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type HostRecords,
  type RecordProjection,
  type RecordView,
  type RowReference,
  sameBinding,
  type UnconfirmedHostRecords,
  type UnconfirmedOutcome,
} from "@legion/envoy-client/host/records";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { cardText } from "@legion/pi-shared/card-content";
import { customData } from "@legion/pi-shared/custom-entry";
import {
  HANDLED_ATTEMPT_ENTRY,
  HOST_RECORD_ENTRY,
  hostRecordsFromEntry,
} from "@legion/pi-shared/dispatch-user-turn";
import type { JournalBinding, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { storedFacts, storedTag, stringField } from "@legion/pi-shared/read-once";
import { COMMAND_RECEIPT_ENTRY } from "./dispatch-command-receipts";
import { hostRecordsProof } from "./host-records-proof";
import {
  CONSUMER_STATE_ENTRY,
  ENVOY_MESSAGE,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_STATE_ENTRY,
} from "./missed-messages";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

export type HandledOutcome = ConfirmedOutcome | UnconfirmedOutcome;

export type RecordHost = Pick<
  PiApi,
  "appendEntry" | "appendEntryConfirmed" | "sendMessageConfirmed"
>;

type SessionManager = SessionContext["sessionManager"];

interface ConfirmingManager extends SessionManager {
  readonly getJournalBinding: NonNullable<SessionManager["getJournalBinding"]>;
  readonly getEntryReference: NonNullable<SessionManager["getEntryReference"]>;
  readonly confirmEntry: NonNullable<SessionManager["confirmEntry"]>;
}

/** Oh My Pi gives an extension the two calls only from `session_start` on, so ask no earlier. */
function confirms(host: RecordHost, manager: SessionManager): manager is ConfirmingManager {
  return (
    host.appendEntryConfirmed !== undefined &&
    host.sendMessageConfirmed !== undefined &&
    manager.getJournalBinding !== undefined &&
    manager.getEntryReference !== undefined &&
    manager.confirmEntry !== undefined
  );
}

export interface StoredRow {
  readonly entry: object;
  readonly row: RowReference;
}

/** Only an older plugin writes these, so a new one of them means that such a plugin ran here. */
const OLDER_PLUGIN_ENTRIES: Readonly<Record<string, true>> = {
  [CONSUMER_STATE_ENTRY]: true,
  [HANDLED_ATTEMPT_ENTRY]: true,
  [REPLAY_DELIVERED_ENTRY]: true,
  [REPLAY_STATE_ENTRY]: true,
  [MESSAGE_TAKEN_ENTRY]: true,
  [STOP_WITHDRAWN_ENTRY]: true,
};

/** Oh My Pi writes these before anyone uses a session, so they are no sign of an earlier run. */
const SETTING_ENTRIES: Readonly<Record<string, true>> = {
  credential_pin: true,
  mode_change: true,
  model_change: true,
  service_tier_change: true,
  session_init: true,
  thinking_level_change: true,
};

type EntryLocation = Extract<RowReference["location"], { kind: "entry" }>;

export function entryLocation(row: RowReference): EntryLocation {
  if (row.location.kind !== "entry") throw new Error("an Oh My Pi row is an entry of its journal");
  return row.location;
}

/** One entry's confirmation covers each entry before it, which the journal stored first. */
export function entryReceipt(row: RowReference): DurableReceipt {
  return {
    binding: row.binding,
    journal: row.journal,
    frontier: entryLocation(row),
    fence: { kind: "local" },
  };
}

function entryRow(binding: Binding, entry: object, ordinal: number): RowReference {
  return {
    binding,
    journal: { journalId: binding.journalId, incarnation: binding.journalId },
    // A transcript of the first format gives its entries no id.
    location: { kind: "entry", entryId: stringField(entry, "id") ?? `entry-${ordinal}`, ordinal },
  };
}

const wordsOf = (content: unknown): string | undefined =>
  readInboundCard(cardText(content))?.words?.text;

/** The identity a card's `details` keep: without the words where the card's own text gives them. */
export function cardDetails(identity: HandledIdentity, content: unknown): HandledIdentity {
  if (identity.words === undefined || wordsOf(content) !== identity.words) return identity;
  const { words: _printed, ...rest } = identity;
  return rest;
}

/** Whose message a card shows. A copy of a card counts for the session that holds the copy. */
export function cardIdentity(sessionId: string, card: object): HandledIdentity | undefined {
  if (stringField(card, "customType") !== ENVOY_MESSAGE) return undefined;
  const { details } = storedFacts(card);
  const content: unknown = "content" in card ? card.content : undefined;
  const kept = HandledIdentitySchema.safeParse(details?.envoyIdentity);
  if (kept.success) {
    const words =
      kept.data.words ?? (kept.data.sessionMail === true ? wordsOf(content) : undefined);
    return { ...kept.data, sessionId, ...(words === undefined ? {} : { words }) };
  }
  if (details?.localNotice !== undefined) return undefined;
  const printed = identityFromCard({ sessionId, journalId: sessionId }, cardText(content));
  if (printed === undefined) return undefined;
  const dedupeKey = stringField(details, "dedupe_key");
  return { ...printed, ...(dedupeKey === undefined ? {} : { dedupeKey }) };
}

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

interface CardKeys {
  readonly event?: string | undefined;
  readonly dedupe?: string | undefined;
  readonly person?: string | undefined;
}

const keysOf = ({ event, dedupe, person }: CardKeys): readonly string[] => [
  ...(event === undefined ? [] : [`event:${event}`]),
  ...(dedupe === undefined ? [] : [`dedupe:${dedupe}`]),
  ...(person === undefined ? [] : [`person:${person}`]),
];

/** The keys to look a card up by, read from its `details` so that no old card's text is loaded. */
function storedCardKeys(card: object): readonly string[] {
  const { details, cardEvent } = storedFacts(card);
  const kept: unknown = details?.envoyIdentity;
  return keysOf({
    event: stringField(kept, "eventId") ?? stringField(details, "event_id") ?? cardEvent,
    dedupe: stringField(kept, "dedupeKey") ?? stringField(details, "dedupe_key"),
    person: stringField(field(kept, "person"), "id"),
  });
}

function editedAt(payload: string | undefined): string | undefined {
  if (payload === undefined) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(payload);
  } catch {
    return undefined;
  }
  const edited = field(field(field(value, "event") ?? value, "payload"), "edited_at");
  const parsed = PersonIdentitySchema.shape.edited_at.safeParse(edited);
  return parsed.success ? parsed.data : undefined;
}

const named = (value: string | undefined): string | undefined => (value === "" ? undefined : value);

export function deliveryTarget(sessionId: string, delivery: DispatchDelivery): string {
  return delivery.replyFields.target ?? `session:${sessionId}`;
}

/** The identity a frame carries. Its source comes from the envelope and never from the words. */
export function frameIdentity(
  sessionId: string,
  rendered: RenderInboundResult,
  frame: Pick<ConsumerFrame, "streamID" | "streamSeq">
): HandledIdentity {
  const { envelope, delivery } = rendered;
  const source = named(envelope?.source) ?? "envoy";
  const sourceEventId = named(envelope?.source_event_id);
  const dedupeKey = named(envelope?.dedupe_key);
  const edited = delivery === undefined ? undefined : editedAt(envelope?.payload);
  const person =
    delivery === undefined || source !== "dispatch"
      ? undefined
      : PersonIdentitySchema.safeParse({
          resource: delivery.resource,
          id: delivery.id,
          target: deliveryTarget(sessionId, delivery),
          attempt: delivery.attempt,
          mode: delivery.mode,
          ...(edited === undefined ? {} : { edited_at: edited }),
        }).data;
  return {
    sessionId,
    source,
    ...(source === "agent" || source === "envoy"
      ? {
          sessionMail: true,
          sender: envelope?.source_session ?? source,
          words:
            wordsOf(rendered.content) ??
            envelope?.payload ??
            envelope?.payload_summary ??
            rendered.content,
        }
      : {}),
    eventId: named(envelope?.event_id) ?? `relay:${frame.streamID}:${frame.streamSeq}`,
    ...(sourceEventId === undefined ? {} : { sourceEventId }),
    ...(dedupeKey === undefined ? {} : { dedupeKey }),
    ...(person === undefined ? {} : { person }),
  };
}

export function hostRecord<Kind extends HostRecordKind>(
  binding: Binding,
  kind: Kind,
  payload: HostRecordPayloads[Kind],
  recordedAt: number
): HostRecord<Kind> {
  return {
    format: 1,
    required: true,
    ...binding,
    id: randomUUID(),
    recordedAt,
    kind,
    payload,
  } as HostRecord<Kind>;
}

/** A copied journal also holds the records of the session it was copied from. */
function isForeign(binding: Binding, record: unknown): boolean {
  const sessionId = stringField(record, "sessionId");
  const journalId = stringField(record, "journalId");
  return (
    sessionId !== undefined &&
    journalId !== undefined &&
    !sameBinding(binding, { sessionId, journalId })
  );
}

function identityIn(records: readonly HostRecord[]): HandledIdentity | undefined {
  for (const { payload } of records) if ("identity" in payload) return payload.identity;
  return undefined;
}

interface Fold {
  length: number;
  tip: unknown;
  leaf: string | null | undefined;
  readonly projection: RecordProjection;
  readonly applied: Set<string>;
  readonly cards: StoredRow[];
  readonly cardsByKey: Map<string, StoredRow[]>;
  readonly tagged: Map<string, StoredRow[]>;
  readonly accepted: Map<string, { readonly attempt: string; readonly ordinal: number }[]>;
  /** The entries of records that the journal lists and has not confirmed, by record id. */
  readonly unsaved: Map<string, RowReference>;
  lastRecord: RowReference | undefined;
  olderEntries: number;
  used: boolean;
  failure: Extract<HostRead<never>, { kind: "unavailable" }> | undefined;
}

function push<T>(index: Map<string, T[]>, key: string, value: T): void {
  const found = index.get(key);
  if (found === undefined) index.set(key, [value]);
  else found.push(value);
}

const unavailable = (reason: string) => ({ kind: "unavailable" as const, reason });

export interface JournalSurvey {
  readonly entries: readonly unknown[];
  readonly cards: readonly StoredRow[];
  readonly tagged: ReadonlyMap<string, readonly StoredRow[]>;
  /** How many entries an older plugin wrote. */
  readonly olderEntries: number;
  /** Whether anyone used the session before its first record. */
  readonly used: boolean;
}

export interface EntryRecords {
  readonly binding: Binding;
  readonly journal: JournalBinding | undefined;
  readonly store: HostRecords;
  /** False once the session writes another journal than the one these records are kept in. */
  isOpen(): boolean;
  survey(): Promise<HostRead<JournalSurvey>>;
  rowOf(entryId: string): Promise<HostRead<RowReference>>;
  /** Confirms the newest entry of records, and so each entry before it. */
  confirmRecords(): Promise<HostRead<undefined>>;
  /** The branch moved, which a journal can do without a new last entry. */
  branchMoved(): void;
}

/** One session's records, kept in the entries of its own Oh My Pi journal. */
export function createEntryRecords(host: RecordHost, manager: SessionManager): EntryRecords {
  const confirmer = confirms(host, manager) ? manager : undefined;
  const journal = confirmer?.getJournalBinding();
  const sessionId = manager.getSessionId();
  const binding: Binding = {
    sessionId,
    journalId: journal?.journalId ?? manager.getHeader?.()?.journalId ?? sessionId,
  };
  const saving = new Set<string>();
  const saved: HostRecord[] = [];
  const foundFor = new WeakMap<RowReference, HandledIdentity>();
  let entries: readonly unknown[] = [];
  let fold: Fold | undefined;

  const start = (): Fold => ({
    length: 0,
    tip: undefined,
    leaf: undefined,
    projection: createRecordProjection(binding),
    applied: new Set(),
    cards: [],
    cardsByKey: new Map(),
    tagged: new Map(),
    accepted: new Map(),
    unsaved: new Map(),
    lastRecord: undefined,
    olderEntries: 0,
    used: false,
    failure: undefined,
  });

  const apply = (into: Fold, records: readonly unknown[], ordinal: number): void => {
    for (const record of records) {
      const id = stringField(record, "id");
      if (id !== undefined) into.applied.add(id);
      if (stringField(record, "kind") !== "acceptance-attempt") continue;
      const identity = HandledIdentitySchema.safeParse(field(field(record, "payload"), "identity"));
      if (!identity.success || identity.data.person === undefined) continue;
      const attempt = attemptKey(identity.data);
      if (attempt !== undefined) {
        push(into.accepted, identity.data.person.id, { attempt, ordinal });
      }
    }
    const applied = into.projection.append(records as readonly (string | HostRecord)[]);
    if (applied.kind === "unavailable") into.failure = applied;
  };

  const stepRecords = (into: Fold, entry: object, ordinal: number): void => {
    const records = hostRecordsFromEntry(entry);
    if (records === undefined) {
      into.failure = unavailable("an entry of host records holds no list of records");
      return;
    }
    const own = records.filter((record) => !isForeign(binding, record));
    if (own.length === 0) return;
    const row = entryRow(binding, entry, ordinal);
    into.lastRecord = row;
    const settled = own.filter((record) => {
      const id = stringField(record, "id");
      if (id === undefined) return true;
      if (!saving.has(id)) return !into.applied.has(id);
      into.unsaved.set(id, row);
      return false;
    });
    if (settled.length > 0) apply(into, settled, ordinal);
  };

  const step = (into: Fold, entry: unknown, ordinal: number): void => {
    if (typeof entry !== "object" || entry === null) return;
    const type = stringField(entry, "type") ?? "";
    const customType = stringField(entry, "customType") ?? "";
    if (type === "custom" && customType === HOST_RECORD_ENTRY) {
      stepRecords(into, entry, ordinal);
      return;
    }
    if (!Object.hasOwn(SETTING_ENTRIES, type)) into.used = true;
    if (type === "custom") {
      const receipt = customData(entry, COMMAND_RECEIPT_ENTRY);
      if (
        Object.hasOwn(OLDER_PLUGIN_ENTRIES, customType) ||
        (receipt !== undefined && field(receipt, "host_records") !== true)
      ) {
        into.olderEntries += 1;
      }
      return;
    }
    const tag = storedTag(type === "message" ? field(entry, "message") : entry);
    const card = type === "custom_message" && customType === ENVOY_MESSAGE;
    if (tag === undefined && !card) return;
    const stored = { entry, row: entryRow(binding, entry, ordinal) };
    if (tag !== undefined) push(into.tagged, tag, stored);
    if (!card) return;
    into.cards.push(stored);
    for (const key of storedCardKeys(entry)) push(into.cardsByKey, key, stored);
  };

  const isOpen = (): boolean => {
    if (manager.getSessionId() !== binding.sessionId) return false;
    if (confirmer !== undefined) return sameBinding(binding, confirmer.getJournalBinding());
    return (manager.getHeader?.()?.journalId ?? binding.journalId) === binding.journalId;
  };

  const walk = async (address: Binding): Promise<HostRead<Fold>> => {
    try {
      if (!sameBinding(address, binding) || !isOpen()) {
        return unavailable("the session no longer writes the journal of these records");
      }
      if (manager.isHistoryLoaded?.() === false) await manager.loadHistory?.();
      const leaf = manager.getLeafId?.();
      // Oh My Pi copies its whole list for each call, so ask only once the journal has moved.
      if (fold !== undefined && typeof leaf === "string" && leaf === fold.leaf) {
        return fold.failure ?? { kind: "found", value: fold };
      }
      entries = manager.getEntries();
      const grown =
        fold !== undefined &&
        fold.failure === undefined &&
        fold.length <= entries.length &&
        (fold.length === 0 || entries[fold.length - 1] === fold.tip);
      const next = grown && fold !== undefined ? fold : start();
      while (next.length < entries.length && next.failure === undefined) {
        step(next, entries[next.length], next.length);
        next.length += 1;
      }
      next.tip = entries[next.length - 1];
      next.leaf = leaf;
      const unlisted = saved.filter(({ id }) => !next.applied.has(id));
      if (unlisted.length > 0 && next.failure === undefined) apply(next, unlisted, next.length);
      fold = next;
      return next.failure ?? { kind: "found", value: next };
    } catch (error) {
      return unavailable(messageFor(error));
    }
  };

  const typedRow = (into: Fold, identity: HandledIdentity): RowReference | undefined => {
    const attempt = attemptKey(identity);
    const person = identity.person;
    if (attempt === undefined || person?.resource !== "message") return undefined;
    const accepted = into.accepted.get(person.id) ?? [];
    const index = accepted.findLastIndex((entry) => entry.attempt === attempt);
    const from = accepted[index]?.ordinal;
    if (from === undefined) return undefined;
    // The tag names the message and not the attempt, so an attempt's row is the one between its
    // own acceptance and the next.
    const until = accepted[index + 1]?.ordinal ?? Number.POSITIVE_INFINITY;
    return into.tagged.get(person.id)?.find(({ row }) => {
      const { ordinal } = entryLocation(row);
      return ordinal > from && ordinal < until;
    })?.row;
  };

  const shownRow = (into: Fold, identity: HandledIdentity): RowReference | undefined => {
    const keys = keysOf({
      event: identity.eventId,
      dedupe: identity.dedupeKey,
      person: identity.person?.id,
    });
    for (const key of keys) {
      for (const { entry, row } of into.cardsByKey.get(key) ?? []) {
        const shown = cardIdentity(binding.sessionId, entry);
        if (shown !== undefined && identitiesMatch(shown, identity)) return row;
      }
    }
    return undefined;
  };

  const reader = {
    async read(address: Binding): Promise<HostRead<RecordView>> {
      const refused = await hostRecordsProof("read", { binding });
      if (refused !== undefined) return refused;
      const walked = await walk(address);
      return walked.kind === "found" ? walked.value.projection.read() : walked;
    },
    async findRow(address: Binding, identity: HandledIdentity): Promise<HostRead<RowReference>> {
      const refused = await hostRecordsProof("findRow", { binding, identity });
      if (refused !== undefined) return refused;
      const walked = await walk(address);
      if (walked.kind !== "found") return walked;
      const row = typedRow(walked.value, identity) ?? shownRow(walked.value, identity);
      if (row === undefined) return { kind: "absent" };
      foundFor.set(row, identity);
      return { kind: "found", value: row };
    },
  };

  /** Checks a batch against the projection, so that no invalid record reaches the journal. */
  const prepare = async (
    address: Binding,
    records: readonly HostRecord[]
  ): Promise<Exclude<HostRead<readonly HostRecord[]>, { kind: "absent" }>> => {
    const walked = await walk(address);
    if (walked.kind !== "found") return unavailable(reasonOf(walked));
    const view = walked.value.projection.read();
    if (view.kind !== "found") return unavailable(reasonOf(view));
    // The takeover sets this record for a journal that was used before, so here none was.
    const batch =
      view.value.initialization !== undefined ||
      records.some(({ kind }) => kind === "initialization")
        ? records
        : [
            hostRecord(
              binding,
              "initialization",
              { firstUpgradedAt: 0, checkpoint: { sources: [] } },
              Date.now()
            ),
            ...records,
          ];
    const valid = walked.value.projection.prepare(batch);
    return valid.kind === "found" ? { kind: "found", value: batch } : unavailable(reasonOf(valid));
  };

  let appending: Promise<unknown> = Promise.resolve();
  /** In turn, since each batch is checked against the projection that the one before it leaves. */
  const inTurn = <T>(append: () => Promise<T>): Promise<T> => {
    const run = appending.then(append);
    appending = run.catch(() => undefined);
    return run;
  };

  const unconfirmedStore = (): UnconfirmedHostRecords => ({
    ...reader,
    capability: "unconfirmed-host",
    append: (address, records) =>
      inTurn(async () => {
        const prepared = await prepare(address, records);
        if (prepared.kind !== "found") return prepared;
        try {
          host.appendEntry(HOST_RECORD_ENTRY, { records: prepared.value });
        } catch (error) {
          return unavailable(messageFor(error));
        }
        saved.push(...prepared.value);
        if (fold !== undefined) apply(fold, prepared.value, fold.length);
        return { kind: "written" as const };
      }),
  });

  const confirmedStore = (
    source: ConfirmingManager,
    held: JournalBinding
  ): ConfirmedHostRecords & { confirm(row: RowReference): Promise<HostRead<DurableEffect>> } => {
    const batches = new Map<string, readonly HostRecord[]>();
    const confirm = async (row: RowReference): Promise<HostRead<DurableEffect>> => {
      const { entryId, ordinal } = entryLocation(row);
      if (
        !sameBinding(row.binding, binding) ||
        row.journal.incarnation !== binding.journalId ||
        stringField(entries[ordinal], "id") !== entryId
      ) {
        return { kind: "absent" };
      }
      try {
        await source.confirmEntry(source.getEntryReference(held, entryId));
      } catch (error) {
        return unavailable(messageFor(error));
      }
      return {
        kind: "found",
        value: {
          kind: "conversation",
          row,
          receipt: entryReceipt(row),
          confirmedAt: Date.now(),
        },
      };
    };
    const append = async (address: Binding, records: readonly HostRecord[]) => {
      const key = JSON.stringify(records.map(({ id }) => id));
      const walked = await walk(address);
      if (walked.kind !== "found") return unavailable(reasonOf(walked));
      let batch = batches.get(key);
      if (batch === undefined) {
        const prepared = await prepare(address, records);
        if (prepared.kind !== "found") return prepared;
        batch = prepared.value;
        batches.set(key, batch);
      }
      const [first] = batch;
      if (first === undefined) return unavailable("a batch of host records holds none");
      const listed = walked.value.unsaved.get(first.id);
      if (listed !== undefined) {
        // The last try left its entry in the journal, so confirm that one and add no second.
        const confirmed = await confirm(listed);
        if (confirmed.kind !== "found") return unavailable(reasonOf(confirmed));
      } else {
        for (const { id } of batch) saving.add(id);
        try {
          if (host.appendEntryConfirmed === undefined)
            throw new Error("the host stopped confirming");
          await host.appendEntryConfirmed(held, HOST_RECORD_ENTRY, { records: batch });
        } catch (error) {
          return unavailable(messageFor(error));
        }
      }
      const seen = await walk(address);
      if (seen.kind !== "found") return unavailable(reasonOf(seen));
      const row = seen.value.unsaved.get(first.id);
      if (row === undefined) return unavailable("the journal does not list an entry it saved");
      batches.delete(key);
      for (const { id } of batch) {
        saving.delete(id);
        seen.value.unsaved.delete(id);
      }
      apply(seen.value, batch, entryLocation(row).ordinal);
      return { kind: "committed" as const, receipt: entryReceipt(row) };
    };
    return {
      ...reader,
      capability: "confirmed",
      confirm,
      async confirmRow(address, row) {
        const identity = foundFor.get(row);
        const point = { binding, row, ...(identity === undefined ? {} : { identity }) };
        const refused = await hostRecordsProof("confirmRow", point);
        if (refused !== undefined) return refused;
        const walked = await walk(address);
        if (walked.kind !== "found") return walked;
        const confirmed = await confirm(row);
        if (confirmed.kind !== "found") return confirmed;
        return (await hostRecordsProof("after-confirmRow", point)) ?? confirmed;
      },
      append: (address, records) =>
        inTurn(async () => {
          const identity = identityIn(records);
          const point = {
            binding,
            recordIds: records.map(({ id }) => id),
            ...(identity === undefined ? {} : { identity }),
          };
          const refused = await hostRecordsProof("append", point);
          if (refused !== undefined) return refused;
          const written = await append(address, records);
          if (written.kind !== "committed") return written;
          return (await hostRecordsProof("after-append", point)) ?? written;
        }),
    };
  };

  const confirmed =
    confirmer === undefined || journal === undefined
      ? undefined
      : confirmedStore(confirmer, journal);

  return {
    binding,
    journal,
    store: confirmed ?? unconfirmedStore(),
    isOpen,
    async survey() {
      const walked = await walk(binding);
      if (walked.kind !== "found") return walked;
      const { cards, tagged, olderEntries, used } = walked.value;
      return { kind: "found", value: { entries, cards, tagged, olderEntries, used } };
    },
    async rowOf(entryId) {
      const walked = await walk(binding);
      if (walked.kind !== "found") return walked;
      const ordinal = entries.findLastIndex((entry) => stringField(entry, "id") === entryId);
      const entry = entries[ordinal];
      return typeof entry === "object" && entry !== null
        ? { kind: "found", value: entryRow(binding, entry, ordinal) }
        : { kind: "absent" };
    },
    async confirmRecords() {
      const walked = await walk(binding);
      if (walked.kind !== "found") return walked;
      const newest = walked.value.lastRecord;
      if (confirmed === undefined || newest === undefined) {
        return { kind: "found", value: undefined };
      }
      const settled = await confirmed.confirm(newest);
      return settled.kind === "found" ? { kind: "found", value: undefined } : settled;
    },
    branchMoved() {
      if (fold !== undefined) fold.leaf = undefined;
    },
  };
}

function reasonOf(read: Exclude<HostRead<unknown>, { kind: "found" }>): string {
  return read.kind === "unavailable" ? read.reason : "the journal no longer lists the entry";
}

/** When each card that an entry's records name was shown, by event id. */
export function recordedCardTimes(entry: unknown): readonly (readonly [string, number])[] {
  const times: (readonly [string, number])[] = [];
  for (const record of hostRecordsFromEntry(entry) ?? []) {
    if (stringField(record, "kind") !== "completion") continue;
    const payload = field(record, "payload");
    const event = stringField(field(payload, "identity"), "eventId");
    const outcome = field(payload, "outcome");
    const effect = field(outcome, "effect") ?? field(field(outcome, "evidence"), "effect");
    const at = field(effect, "confirmedAt") ?? field(outcome, "writtenAt");
    if (event !== undefined && typeof at === "number") times.push([event, at]);
  }
  return times;
}
