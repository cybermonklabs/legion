import { randomUUID } from "node:crypto";
import { messageFor } from "@legion/envoy-client/errors";
import {
  attemptKey,
  findRepeat,
  type HandledIdentity,
  HandledIdentitySchema,
  heldAs,
  namesOf,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  createRecordProjection,
  type DurableEffect,
  type DurableReceipt,
  type FoundRow,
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
import { cardText } from "@legion/pi-shared/card-content";
import { customData } from "@legion/pi-shared/custom-entry";
import {
  HANDLED_ATTEMPT_ENTRY,
  HOST_RECORD_ENTRY,
  handledAttemptKey,
  hostRecordsFromEntry,
  isTargetedPost,
} from "@legion/pi-shared/dispatch-user-turn";
import type { JournalBinding, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { storedFacts, storedTag, stringField } from "@legion/pi-shared/read-once";
import { COMMAND_RECEIPT_ENTRY } from "./dispatch-command-receipts";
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

const OLDER_PLUGIN_ENTRIES: Readonly<Record<string, true>> = {
  [CONSUMER_STATE_ENTRY]: true,
  [HANDLED_ATTEMPT_ENTRY]: true,
  [REPLAY_DELIVERED_ENTRY]: true,
  [REPLAY_STATE_ENTRY]: true,
  [MESSAGE_TAKEN_ENTRY]: true,
  [STOP_WITHDRAWN_ENTRY]: true,
};

const ENTRIES_BEFORE_FIRST_USE: Readonly<Record<string, true>> = {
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
    location: { kind: "entry", entryId: stringField(entry, "id") ?? `entry-${ordinal}`, ordinal },
  };
}

/** When the entry was written, which is when the agent saw it, or nothing where it names no time. */
function entryTime(entry: unknown): number | undefined {
  const at = Date.parse(stringField(entry, "timestamp") ?? "");
  return Number.isNaN(at) ? undefined : at;
}

export function cardIdentity(sessionId: string, card: object): HandledIdentity | undefined {
  if (stringField(card, "customType") !== ENVOY_MESSAGE) return undefined;
  const { details } = storedFacts(card);
  const content: unknown = "content" in card ? card.content : undefined;
  const kept = HandledIdentitySchema.safeParse(details?.envoyIdentity);
  if (kept.success) return { ...kept.data, sessionId };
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
  readonly publication?: string | undefined;
  readonly person?: string | undefined;
}

const keysOf = ({ event, dedupe, publication, person }: CardKeys): readonly string[] => [
  ...(event === undefined ? [] : [`event:${event}`]),
  ...(dedupe === undefined ? [] : [`dedupe:${dedupe}`]),
  ...(publication === undefined ? [] : [`publication:${publication}`]),
  ...(person === undefined ? [] : [`person:${person}`]),
];

function storedCardKeys(card: object): readonly string[] {
  const { details, cardEvent } = storedFacts(card);
  const kept: unknown = details?.envoyIdentity;
  return keysOf({
    event: stringField(kept, "eventId") ?? stringField(details, "event_id") ?? cardEvent,
    dedupe: stringField(kept, "dedupeKey") ?? stringField(details, "dedupe_key"),
    publication: stringField(kept, "publicationDigest"),
    person: stringField(field(kept, "person"), "id"),
  });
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

function isForeign(binding: Binding, record: unknown): boolean {
  const sessionId = stringField(record, "sessionId");
  const journalId = stringField(record, "journalId");
  return (
    sessionId !== undefined &&
    journalId !== undefined &&
    !sameBinding(binding, { sessionId, journalId })
  );
}

function reboundCheckpoint({ sessionId, journalId }: Binding, checkpoint: object): object {
  const sources = field(checkpoint, "sources");
  if (!Array.isArray(sources)) return checkpoint;
  return {
    ...checkpoint,
    sources: sources.map((source: unknown) =>
      stringField(source, "incarnation") === sessionId
        ? { ...(source as object), incarnation: journalId }
        : source
    ),
  };
}

function rebound(binding: Binding, record: unknown): unknown {
  const { sessionId, journalId } = binding;
  if (typeof record !== "object" || record === null) return record;
  if (stringField(record, "sessionId") !== sessionId) return record;
  if (stringField(record, "journalId") !== sessionId) return record;
  const payload = field(record, "payload");
  const checkpoint = field(payload, "checkpoint");
  if (typeof checkpoint === "object" && checkpoint !== null) {
    const moved = reboundCheckpoint(binding, checkpoint);
    return { ...record, journalId, payload: { ...(payload as object), checkpoint: moved } };
  }
  const outcome = field(payload, "outcome");
  const row = field(outcome, "row");
  if (row === undefined) return { ...record, journalId };
  const journal = { journalId, incarnation: journalId };
  return {
    ...record,
    journalId,
    payload: {
      ...(payload as object),
      outcome: { ...(outcome as object), row: { ...(row as object), binding, journal } },
    },
  };
}

interface AcceptedPost {
  readonly identity: HandledIdentity;
  readonly ordinal: number;
}

interface ShownRow {
  readonly shown: HandledIdentity;
  readonly stored: StoredRow;
}

/** A typed line names its message alone. `owner` is missing where the journal cannot tell which of `attempts` it is. */
interface TypedLine {
  readonly stored: StoredRow;
  readonly attempts: readonly HandledIdentity[];
  readonly owner: HandledIdentity | undefined;
}

const tagHolder = (entry: object): unknown =>
  stringField(entry, "type") === "message" ? field(entry, "message") : entry;

/** Oh My Pi parses an older message's whole stored record for its tag, so only a search for a message reads it. */
export const tagOf = ({ entry }: StoredRow): string | undefined => storedTag(tagHolder(entry));

interface Fold {
  length: number;
  tip: unknown;
  leaf: string | null | undefined;
  readonly projection: RecordProjection;
  readonly applied: Set<string>;
  readonly cards: StoredRow[];
  readonly cardsByKey: Map<string, StoredRow[]>;
  readonly tagged: StoredRow[];
  readonly accepted: Map<string, AcceptedPost[]>;
  readonly acceptedNames: Map<string, string[]>;
  readonly unconfirmed: Map<string, RowReference>;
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
  readonly tagged: readonly StoredRow[];
  readonly olderEntries: number;
  readonly used: boolean;
}

export interface EntryRecords {
  readonly binding: Binding;
  readonly journal: JournalBinding | undefined;
  readonly store: HostRecords;
  isOpen(): boolean;
  survey(): Promise<HostRead<JournalSurvey>>;
  rowOf(entryId: string): Promise<HostRead<RowReference>>;
  /** Dispatch gave this session that attempt of its message, and it gives a session one. */
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<HostRead<boolean>>;
  confirmRecords(): Promise<HostRead<undefined>>;
  branchMoved(): void;
}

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
  const taken = new Set<string>();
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
    tagged: [],
    accepted: new Map(),
    acceptedNames: new Map(),
    unconfirmed: new Map(),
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
      const payload = field(record, "payload");
      if (field(payload, "stoppedAt") !== undefined) continue;
      const identity = HandledIdentitySchema.safeParse(field(payload, "identity"));
      if (!identity.success || identity.data.person === undefined) continue;
      const { id: post } = identity.data.person;
      push(into.accepted, post, { identity: identity.data, ordinal });
      for (const { text } of namesOf(identity.data)) push(into.acceptedNames, text, post);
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
    const own = records
      .map((record) => rebound(binding, record))
      .filter((record) => !isForeign(binding, record));
    if (own.length === 0) return;
    const row = entryRow(binding, entry, ordinal);
    into.lastRecord = row;
    const settled = own.filter((record) => {
      const id = stringField(record, "id");
      if (id === undefined) return true;
      if (!saving.has(id)) return !into.applied.has(id);
      into.unconfirmed.set(id, row);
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
    if (!Object.hasOwn(ENTRIES_BEFORE_FIRST_USE, type)) into.used = true;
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
    const holder = tagHolder(entry);
    const hasTag = typeof holder === "object" && holder !== null && "tag" in holder;
    const card = type === "custom_message" && customType === ENVOY_MESSAGE;
    if (!hasTag && !card) return;
    const stored = { entry, row: entryRow(binding, entry, ordinal) };
    if (hasTag) into.tagged.push(stored);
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

  const isTaken = ({ person }: HandledIdentity): boolean =>
    person !== undefined && taken.has(handledAttemptKey(person.id, person.attempt));

  /** How an attempt ended by the journal: as a typed line, in another way, or not yet. */
  const endOf = (into: Fold, identity: HandledIdentity): "typed" | "otherwise" | undefined => {
    const { person } = identity;
    const hasCard = into.cardsByKey.get(`person:${person?.id}`)?.some(({ entry }) => {
      const shown = cardIdentity(binding.sessionId, entry)?.person;
      return shown?.id === person?.id && shown?.attempt === person?.attempt;
    });
    if (hasCard === true) return "otherwise";
    const view = into.projection.read();
    const ends =
      view.kind === "found" ? view.value.completionsByName.get(attemptKey(identity) ?? "") : [];
    if (ends === undefined || ends.length === 0) return undefined;
    return ends.some(({ outcome }) => outcome.kind === "conversation") ? "typed" : "otherwise";
  };

  const ownerOf = (
    into: Fold,
    attempts: readonly HandledIdentity[]
  ): HandledIdentity | undefined => {
    const known =
      attempts.findLast(isTaken) ??
      attempts.findLast((attempt) => endOf(into, attempt) === "typed");
    if (known !== undefined) return known;
    const open = attempts.filter((attempt) => endOf(into, attempt) === undefined);
    return open.length > 1 ? undefined : (open[0] ?? attempts.at(-1));
  };

  const typedLines = (into: Fold, identity: HandledIdentity): readonly TypedLine[] => {
    const posts = new Set(
      namesOf(identity).flatMap(({ text }) => into.acceptedNames.get(text) ?? [])
    );
    return [...posts].flatMap((id) => {
      const owners = new Set<HandledIdentity>();
      const accepted = into.accepted.get(id) ?? [];
      const from = accepted[0]?.ordinal ?? Infinity;
      const lines = into.tagged.filter(
        (stored) => entryLocation(stored.row).ordinal > from && tagOf(stored) === id
      );
      return lines.map((stored): TypedLine => {
        const { ordinal } = entryLocation(stored.row);
        const attempts = accepted
          .filter((saved) => saved.ordinal < ordinal && !owners.has(saved.identity))
          .map((saved) => saved.identity);
        const owner = ownerOf(into, attempts);
        if (owner !== undefined) owners.add(owner);
        return { stored, attempts, owner };
      });
    });
  };

  const typedRows = (into: Fold, identity: HandledIdentity): readonly ShownRow[] =>
    typedLines(into, identity).flatMap(({ owner, stored }) =>
      owner !== undefined && isTargetedPost(owner.person) ? [{ shown: owner, stored }] : []
    );

  const cardRows = (into: Fold, identity: HandledIdentity): readonly ShownRow[] => {
    const keys = keysOf({
      event: identity.eventId,
      dedupe: identity.dedupeKey,
      publication: identity.publicationDigest,
      person: identity.person?.id,
    });
    const cards = new Set(keys.flatMap((key) => into.cardsByKey.get(key) ?? []));
    return [...cards].flatMap((stored): ShownRow[] => {
      const shown = cardIdentity(binding.sessionId, stored.entry);
      return shown === undefined ? [] : [{ shown, stored }];
    });
  };

  const search = async (
    address: Binding,
    identity: HandledIdentity,
    now: number
  ): Promise<FoundRow> => {
    const walked = await walk(address);
    if (walked.kind !== "found") return walked;
    const found = findRepeat(
      [...typedRows(walked.value, identity), ...cardRows(walked.value, identity)],
      ({ shown, stored }) => heldAs(shown, entryTime(stored.entry) ?? Date.now()),
      identity,
      now
    );
    if (found === undefined) return { kind: "absent" };
    const { entry, row } = found.stored;
    return { kind: "found", value: row, seenAt: entryTime(entry) };
  };

  const reader = {
    async read(address: Binding): Promise<HostRead<RecordView>> {
      const walked = await walk(address);
      return walked.kind === "found" ? walked.value.projection.read() : walked;
    },
    findRow: (address: Binding, identity: HandledIdentity) => search(address, identity, Infinity),
    findRepeat: search,
  };

  const prepare = async (
    address: Binding,
    records: readonly HostRecord[]
  ): Promise<Exclude<HostRead<readonly HostRecord[]>, { kind: "absent" }>> => {
    const walked = await walk(address);
    if (walked.kind !== "found") return unavailable(reasonOf(walked));
    const view = walked.value.projection.read();
    if (view.kind !== "found") return unavailable(reasonOf(view));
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
  const inTurn = <Answer>(append: () => Promise<Answer>): Promise<Answer> => {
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
          seenAt: entryTime(entries[ordinal]),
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
      const listed = walked.value.unconfirmed.get(first.id);
      if (listed !== undefined) {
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
      const row = seen.value.unconfirmed.get(first.id);
      if (row === undefined) return unavailable("the journal does not list an entry it saved");
      batches.delete(key);
      for (const { id } of batch) {
        saving.delete(id);
        seen.value.unconfirmed.delete(id);
      }
      apply(seen.value, batch, entryLocation(row).ordinal);
      return { kind: "committed" as const, receipt: entryReceipt(row) };
    };
    return {
      ...reader,
      capability: "confirmed",
      confirm,
      async confirmRow(address, row) {
        const walked = await walk(address);
        return walked.kind === "found" ? confirm(row) : walked;
      },
      append: (address, records) => inTurn(() => append(address, records)),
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
    took({ person }) {
      if (person !== undefined) taken.add(handledAttemptKey(person.id, person.attempt));
    },
    async mayOwnLine(identity) {
      const walked = await walk(binding);
      if (walked.kind !== "found") return walked;
      const key = attemptKey(identity);
      return {
        kind: "found",
        value: typedLines(walked.value, identity).some(({ owner, attempts }) =>
          owner === undefined
            ? attempts.some((attempt) => attemptKey(attempt) === key)
            : attemptKey(owner) === key && repeats(heldAs(owner, STILL_HELD), identity, 0)
        ),
      };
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

export function recordedCardTimes(entry: unknown): readonly (readonly [string, number])[] {
  const times: (readonly [string, number])[] = [];
  for (const record of hostRecordsFromEntry(entry) ?? []) {
    if (stringField(record, "kind") !== "completion") continue;
    const payload = field(record, "payload");
    const event = stringField(field(payload, "identity"), "eventId");
    const outcome = field(payload, "outcome");
    const effect = field(outcome, "effect") ?? field(field(outcome, "evidence"), "effect");
    const at =
      field(effect, "seenAt") ?? field(effect, "confirmedAt") ?? field(outcome, "writtenAt");
    if (event !== undefined && typeof at === "number") times.push([event, at]);
  }
  return times;
}
