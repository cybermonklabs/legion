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
import { identityFromCard, legacyCardIdentity } from "@legion/envoy-client/host/legacy-takeover";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  createRecordProjection,
  type DurableEffect,
  type DurableReceipt,
  decodeHostRecord,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostWrite,
  hostRecord,
  projectRecords,
  type RecordProjection,
  type RecordView,
  type RowReference,
  sameBinding,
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
import { LoopSlice } from "@legion/pi-shared/loop-slice";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { STORED_SOURCE, storedFacts, storedTag, stringField } from "@legion/pi-shared/read-once";
import { confirmSessionSave } from "@legion/pi-shared/subagent-session";
import { COMMAND_RECEIPT_ENTRY } from "./dispatch-command-receipts";
import {
  CONSUMER_STATE_ENTRY,
  ENVOY_MESSAGE,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_STATE_ENTRY,
} from "./missed-messages";
import { STOP_WITHDRAWN_ENTRY } from "./stop-withdrawn";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

export type HandledOutcome = ConfirmedOutcome;

export type RecordHost = Pick<PiApi, "appendEntry">;

export type CardIdentity = HandledIdentity & {
  readonly endedSubagentMessages?: readonly HandledIdentity[];
};

export type JournalManager = Pick<
  SessionContext["sessionManager"],
  | "ensureOnDisk"
  | "flushSyncThenConfirm"
  | "getEntries"
  | "getEntriesView"
  | "getHeader"
  | "getLeafId"
  | "getSessionId"
>;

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

const START_OF_PROGRAM_ENTRY = "session_activation";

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

const entryId = (entry: unknown, ordinal: number): string =>
  stringField(entry, "id") ?? `entry-${ordinal}`;

/** @internal Whether the model has put out nothing since this row, and no `/clear` has hidden it. */
export function isUnreadRow(branch: readonly unknown[], row: RowReference): boolean {
  const { entryId: id } = entryLocation(row);
  const last = branch.findLast((entry) => {
    if (stringField(entry, "id") === id || stringField(entry, "type") === "reset_boundary")
      return true;
    return stringField(field(entry, "message"), "role") === "assistant";
  });
  return stringField(last, "id") === id;
}

function entryRow(binding: Binding, entry: object, ordinal: number): RowReference {
  return {
    binding,
    journal: { journalId: binding.journalId, incarnation: binding.journalId },
    location: { kind: "entry", entryId: entryId(entry, ordinal), ordinal },
  };
}

function entryTime(entry: unknown): number | undefined {
  const at = Date.parse(stringField(entry, "timestamp") ?? "");
  return Number.isNaN(at) ? undefined : at;
}

export function storedCardIdentity(
  sessionId: string,
  details: unknown,
  content: () => unknown
): HandledIdentity | undefined {
  const kept = HandledIdentitySchema.safeParse(field(details, "envoyIdentity"));
  if (kept.success) return { ...kept.data, sessionId };
  if (field(details, "localNotice") !== undefined) return undefined;
  const printed = identityFromCard({ sessionId, journalId: sessionId }, cardText(content()));
  if (printed === undefined) return undefined;
  return legacyCardIdentity(printed, stringField(details, "dedupe_key"));
}

const knownCardIdentities = new WeakMap<object, HandledIdentity | null>();

export function cardIdentity(sessionId: string, card: object): HandledIdentity | undefined {
  const source: unknown = Reflect.get(card, STORED_SOURCE);
  const stored = typeof source === "object" && source !== null ? source : card;
  let identity = knownCardIdentities.get(stored);
  if (identity === undefined) {
    identity =
      (stringField(stored, "customType") === ENVOY_MESSAGE
        ? storedCardIdentity(sessionId, storedFacts(stored).details, () =>
            Reflect.get(stored, "content")
          )
        : undefined) ?? null;
    knownCardIdentities.set(stored, identity);
  }
  return identity === null ? undefined : { ...identity, sessionId };
}

function endedSubagentMessages(identity: unknown): readonly HandledIdentity[] {
  const parsed = HandledIdentitySchema.array().safeParse(field(identity, "endedSubagentMessages"));
  return parsed.success ? parsed.data : [];
}

function cardIdentities(sessionId: string, card: object): readonly HandledIdentity[] {
  const identity = cardIdentity(sessionId, card);
  if (identity === undefined) return [];
  return [identity, ...endedSubagentMessages(identity).map((member) => ({ ...member, sessionId }))];
}

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

interface CardKeys {
  readonly events: readonly (string | undefined)[];
  readonly dedupe?: string | undefined;
  readonly publication?: string | undefined;
  readonly person?: string | undefined;
}

const keysOf = ({ events, dedupe, publication, person }: CardKeys): readonly string[] => [
  ...events.flatMap((event) => (event === undefined ? [] : [`event:${event}`])),
  ...(dedupe === undefined ? [] : [`dedupe:${dedupe}`]),
  ...(publication === undefined ? [] : [`publication:${publication}`]),
  ...(person === undefined ? [] : [`person:${person}`]),
];

const identityKeys = (identity: HandledIdentity): readonly string[] =>
  keysOf({
    events: [identity.eventId, ...(identity.moreEventIds ?? [])],
    dedupe: identity.dedupeKey,
    publication: identity.publicationDigest,
    person: identity.person?.id,
  });

function moreEventIds(kept: unknown): readonly string[] {
  const ids = field(kept, "moreEventIds");
  return Array.isArray(ids) ? ids.filter((id): id is string => typeof id === "string") : [];
}

function storedCardKeys(card: object): readonly string[] {
  const { details, cardEvent } = storedFacts(card);
  const kept: unknown = details?.envoyIdentity;
  return [
    ...keysOf({
      events: [
        stringField(kept, "eventId") ?? stringField(details, "event_id") ?? cardEvent,
        ...moreEventIds(kept),
      ],
      dedupe: stringField(kept, "dedupeKey") ?? stringField(details, "dedupe_key"),
      publication: stringField(kept, "publicationDigest"),
      person: stringField(field(kept, "person"), "id"),
    }),
    ...endedSubagentMessages(kept).flatMap(identityKeys),
  ];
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

interface AcceptedPost {
  readonly identity: HandledIdentity;
  readonly ordinal: number;
}

interface ShownRow {
  readonly shown: HandledIdentity;
  readonly stored: StoredRow;
}

interface TypedLine {
  readonly stored: StoredRow;
  readonly attempts: readonly HandledIdentity[];
  readonly owner: HandledIdentity | undefined;
}

const CARD_TAG_PREFIX = "envoy-card:";

export const newCardTag = (): string => `${CARD_TAG_PREFIX}${crypto.randomUUID()}`;

export const isCardTag = (tag: string | undefined): boolean =>
  tag?.startsWith(CARD_TAG_PREFIX) === true;

const tagHolder = (entry: object): unknown =>
  stringField(entry, "type") === "message" ? field(entry, "message") : entry;

export const tagOf = ({ entry }: StoredRow): string | undefined => storedTag(tagHolder(entry));

interface Fold {
  length: number;
  tip: unknown;
  leaf: string | null | undefined;
  live: readonly unknown[] | undefined;
  readonly entries: unknown[];
  readonly projection: RecordProjection;
  readonly applied: Set<string>;
  readonly cards: StoredRow[];
  readonly cardsByKey: Map<string, StoredRow[]>;
  readonly tagged: StoredRow[];
  readonly accepted: Map<string, AcceptedPost[]>;
  readonly acceptedNames: Map<string, string[]>;
  readonly unsaved: Map<string, RowReference>;
  olderEntries: number;
  used: boolean;
  copiedThrough: number;
  olderCopiedThrough: number;
  failure: Extract<HostRead<never>, { kind: "unavailable" }> | undefined;
}

function push<T>(index: Map<string, T[]>, key: string, value: T): void {
  const found = index.get(key);
  if (found === undefined) index.set(key, [value]);
  else found.push(value);
}

const unavailable = (reason: string) => ({ kind: "unavailable" as const, reason });

const CLOSED = "the session no longer writes the journal of these records";

export interface RecordSlice {
  readonly spent: boolean;
  next(): Promise<void>;
}

export class RecordLoopSlice extends LoopSlice {}

export interface RecordSlicing {
  readonly slice: () => RecordSlice;
  readonly yielded: () => void;
  readonly stopped: () => boolean;
}

const PACED: RecordSlicing = {
  slice: () => new RecordLoopSlice(),
  yielded: () => undefined,
  stopped: () => false,
};

export interface JournalSurvey {
  readonly entries: readonly unknown[];
  readonly cards: readonly StoredRow[];
  readonly tagged: readonly StoredRow[];
  readonly olderEntries: number;
  readonly used: boolean;
  readonly copiedThrough: number;
  readonly olderCopiedThrough: number;
}

export interface EntryRecords {
  readonly binding: Binding;
  readonly store: ConfirmedHostRecords;
  readonly tellsSaves: boolean;
  isOpen(): boolean;
  survey(): Promise<HostRead<JournalSurvey>>;
  effectOf(row: RowReference): Promise<HostRead<DurableEffect>>;
  untilSaved(): Promise<HostRead<undefined>>;
  savedEntry(customType: string, data: object): Promise<HostRead<unknown>>;
  took(identity: HandledIdentity): void;
  mayOwnLine(identity: HandledIdentity): Promise<HostRead<boolean>>;
  branchMoved(): void;
  slice(): RecordSlice;
  appendPart(records: readonly HostRecord[]): Promise<HostWrite>;
}

interface WrittenBatch {
  readonly records: readonly HostRecord[];
  row: RowReference | undefined;
}

export function createEntryRecords(
  host: RecordHost,
  manager: JournalManager,
  slicing: RecordSlicing = PACED
): EntryRecords {
  const sessionId = manager.getSessionId();
  const binding: Binding = { sessionId, journalId: sessionId };
  const header = manager.getHeader?.();
  const forkedAt =
    header?.parentSession === undefined ? Number.NaN : Date.parse(header.timestamp ?? "");
  const saving = new Set<string>();
  const written = new Map<string, WrittenBatch>();
  const taken = new Set<string>();
  let entries: readonly unknown[] = [];
  let fold: Fold | undefined;

  const start = (): Fold => ({
    length: 0,
    tip: undefined,
    leaf: undefined,
    live: undefined,
    entries: [],
    projection: createRecordProjection(binding),
    applied: new Set(),
    cards: [],
    cardsByKey: new Map(),
    tagged: [],
    accepted: new Map(),
    acceptedNames: new Map(),
    unsaved: new Map(),
    olderEntries: 0,
    used: false,
    copiedThrough: -1,
    olderCopiedThrough: -1,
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
    if (applied.kind === "unavailable") into.failure = unavailable(applied.reason);
  };

  const stepRecords = (into: Fold, entry: object, ordinal: number): void => {
    const records = hostRecordsFromEntry(entry);
    if (records === undefined) {
      into.failure = unavailable("an entry of host records holds no list of records");
      return;
    }
    if (records.some((record) => isForeign(binding, record))) {
      into.copiedThrough = ordinal;
      into.tagged.length = 0;
    }
    const own = records.filter((record) => !isForeign(binding, record));
    if (own.length === 0) return;
    const row = entryRow(binding, entry, ordinal);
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
    if (!Object.hasOwn(ENTRIES_BEFORE_FIRST_USE, type) && customType !== START_OF_PROGRAM_ENTRY)
      into.used = true;
    if (type === "custom") {
      const receipt = customData(entry, COMMAND_RECEIPT_ENTRY);
      if (
        Object.hasOwn(OLDER_PLUGIN_ENTRIES, customType) ||
        (receipt !== undefined && field(receipt, "host_records") !== true)
      ) {
        into.olderEntries += 1;
        const writer = stringField(field(entry, "data"), "session_id");
        const isCopied =
          (writer !== undefined && writer !== binding.sessionId) ||
          Date.parse(stringField(entry, "timestamp") ?? "") < forkedAt;
        if (isCopied) into.olderCopiedThrough = ordinal;
      }
      return;
    }
    const holder = tagHolder(entry);
    const isTagged = typeof holder === "object" && holder !== null && "tag" in holder;
    const card = type === "custom_message" && customType === ENVOY_MESSAGE;
    const hasTag = isTagged && !(card && isCardTag(storedTag(entry)));
    if (!hasTag && !card) return;
    const stored = { entry, row: entryRow(binding, entry, ordinal) };
    if (hasTag) into.tagged.push(stored);
    if (!card) return;
    into.cards.push(stored);
    for (const key of storedCardKeys(entry)) push(into.cardsByKey, key, stored);
  };

  const isOpen = (): boolean => manager.getSessionId() === binding.sessionId;

  let moves = 0;
  const listAgain = (): void => {
    moves += 1;
    if (fold !== undefined) fold.leaf = undefined;
  };

  const slice = (): RecordSlice => {
    const loop = slicing.slice();
    return {
      get spent() {
        return loop.spent;
      },
      async next() {
        slicing.yielded();
        await loop.next();
        if (!isOpen() || slicing.stopped()) throw new Error(CLOSED);
      },
    };
  };

  const keeps = (
    into: Fold,
    view: readonly unknown[],
    live: readonly unknown[] | undefined
  ): boolean => {
    if (into.failure !== undefined || into.length > view.length) return false;
    if (live !== undefined && live === into.live) {
      return into.length === 0 || view[into.length - 1] === into.tip;
    }
    for (let at = 0; at < into.length; at += 1) if (view[at] !== into.entries[at]) return false;
    return true;
  };

  const listNow = (): readonly unknown[] => manager.getEntriesView?.() ?? manager.getEntries();

  let walking: Promise<void> | undefined;
  const walkTo = async <Answer>(
    address: Binding,
    answer: (into: Fold, listed: () => readonly unknown[]) => Answer
  ): Promise<HostRead<Answer>> => {
    let held: PromiseWithResolvers<void> | undefined;
    try {
      if (!sameBinding(address, binding) || !isOpen()) return unavailable(CLOSED);
      while (walking !== undefined) {
        await walking;
        if (!isOpen()) return unavailable(CLOSED);
      }
      const movedAt = moves;
      const leaf = manager.getLeafId?.();
      const live = manager.getEntriesView?.();
      if (
        fold !== undefined &&
        typeof leaf === "string" &&
        leaf === fold.leaf &&
        (live === undefined ||
          (live === fold.live &&
            live.length === fold.entries.length &&
            live[fold.length - 1] === fold.tip))
      ) {
        return fold.failure ?? { kind: "found", value: answer(fold, listNow) };
      }
      const view = live ?? manager.getEntries();
      const next = fold !== undefined && keeps(fold, view, live) ? fold : start();
      next.live = live;
      next.entries.length = next.length;
      for (let at = next.length; at < view.length; at += 1) next.entries.push(view[at]);
      entries = next.entries;
      const pace = slice();
      while (next.length < entries.length && next.failure === undefined) {
        if (pace.spent) {
          if (held === undefined) {
            held = Promise.withResolvers<void>();
            walking = held.promise;
          }
          next.tip = entries[next.length - 1];
          next.leaf = undefined;
          await pace.next();
        }
        step(next, entries[next.length], next.length);
        next.length += 1;
      }
      next.tip = entries[next.length - 1];
      next.leaf = moves === movedAt ? leaf : undefined;
      fold = next;
      const listed = held === undefined ? () => view : listNow;
      return next.failure ?? { kind: "found", value: answer(next, listed) };
    } catch (error) {
      return unavailable(messageFor(error));
    } finally {
      if (held !== undefined) {
        walking = undefined;
        held.resolve();
      }
    }
  };
  const walk = (address: Binding): Promise<HostRead<Fold>> => walkTo(address, (into) => into);

  const isTaken = ({ person }: HandledIdentity): boolean =>
    person !== undefined && taken.has(handledAttemptKey(person.id, person.attempt));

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
    const cards = new Set(identityKeys(identity).flatMap((key) => into.cardsByKey.get(key) ?? []));
    return [...cards].flatMap((stored): ShownRow[] =>
      cardIdentities(binding.sessionId, stored.entry).map((shown) => ({ shown, stored }))
    );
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

  let initialized = false;
  const prepare = async (
    address: Binding,
    records: readonly HostRecord[],
    bare: boolean
  ): Promise<Exclude<HostRead<readonly HostRecord[]>, { kind: "absent" }>> => {
    const walked = await walk(address);
    if (walked.kind !== "found") return unavailable(reasonOf(walked));
    const view = walked.value.projection.read();
    if (view.kind !== "found") return unavailable(reasonOf(view));
    initialized ||=
      view.value.initialization !== undefined ||
      records.some(({ kind }) => kind === "initialization");
    const batch =
      initialized || bare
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

  let onDisk: Promise<void> | undefined;
  const save = async (): Promise<void> => {
    onDisk ??= manager.ensureOnDisk().catch((error: unknown) => {
      onDisk = undefined;
      throw error;
    });
    await onDisk;
    await manager.flushSyncThenConfirm?.();
  };
  const untilSaved = async (): Promise<Exclude<HostRead<undefined>, { kind: "absent" }>> => {
    if (manager.flushSyncThenConfirm === undefined) return { kind: "found", value: undefined };
    try {
      await confirmSessionSave(manager, save);
      if (!isOpen()) return unavailable("the session changed while its store saved");
      return { kind: "found", value: undefined };
    } catch (error) {
      return unavailable(messageFor(error));
    }
  };

  const write = async (
    address: Binding,
    key: string,
    records: readonly HostRecord[],
    bare: boolean
  ): Promise<Exclude<HostRead<WrittenBatch>, { kind: "absent" }>> => {
    const earlier = written.get(key);
    if (earlier !== undefined) return { kind: "found", value: earlier };
    const prepared = await prepare(address, records, bare);
    if (prepared.kind !== "found") return prepared;
    if (!isOpen() || slicing.stopped()) return unavailable(CLOSED);
    for (const { id } of prepared.value) saving.add(id);
    try {
      host.appendEntry(HOST_RECORD_ENTRY, { records: prepared.value });
    } catch (error) {
      for (const { id } of prepared.value) saving.delete(id);
      return unavailable(messageFor(error));
    }
    initialized ||= prepared.value.some(({ kind }) => kind === "initialization");
    const batch: WrittenBatch = { records: prepared.value, row: undefined };
    written.set(key, batch);
    return { kind: "found", value: batch };
  };

  const applyThrough = (into: Fold, last: WrittenBatch): void => {
    for (const batch of written.values()) {
      const [first] = batch.records;
      const row = first === undefined ? undefined : into.unsaved.get(first.id);
      if (batch.row === undefined && row !== undefined) {
        batch.row = row;
        for (const { id } of batch.records) {
          saving.delete(id);
          into.unsaved.delete(id);
        }
        apply(into, batch.records, entryLocation(row).ordinal);
      }
      if (batch === last) return;
    }
  };

  const listedEffect = (
    row: RowReference,
    listed: () => readonly unknown[]
  ): DurableEffect | undefined => {
    const isHere =
      sameBinding(row.binding, binding) &&
      row.journal.journalId === binding.journalId &&
      row.journal.incarnation === binding.journalId;
    if (!isHere) return undefined;
    const { entryId: id, ordinal } = entryLocation(row);
    const entry = listed()[ordinal];
    if (typeof entry !== "object" || entry === null || entryId(entry, ordinal) !== id) {
      listAgain();
      return undefined;
    }
    return {
      kind: "conversation",
      row,
      receipt: entryReceipt(row),
      confirmedAt: Date.now(),
      seenAt: entryTime(entry),
    };
  };

  const effectOf = async (
    address: Binding,
    row: RowReference
  ): Promise<HostRead<DurableEffect>> => {
    const walked = await walkTo(address, (_into, listed) => listedEffect(row, listed));
    if (walked.kind !== "found") return walked;
    return walked.value === undefined ? { kind: "absent" } : { kind: "found", value: walked.value };
  };

  const savedAs = async <Found>(
    address: Binding,
    listed: (into: Fold, now: () => readonly unknown[]) => Found | undefined
  ): Promise<Exclude<HostRead<Found>, { kind: "absent" }>> => {
    const saved = await untilSaved();
    if (saved.kind !== "found") return saved;
    listAgain();
    const walked = await walkTo(address, listed);
    if (walked.kind !== "found") return unavailable(reasonOf(walked));
    return walked.value === undefined
      ? unavailable("the journal does not list an entry that it was given")
      : { kind: "found", value: walked.value };
  };

  const batchKey = (records: readonly HostRecord[]): string =>
    JSON.stringify(records.map(({ id }) => id));
  const saveWritten = async (
    address: Binding,
    key: string,
    batch: WrittenBatch
  ): Promise<HostWrite> => {
    const saved = await savedAs(address, (into) => {
      if (batch.row === undefined) applyThrough(into, batch);
      return batch.row;
    });
    if (saved.kind !== "found") return saved;
    written.delete(key);
    return { kind: "committed", receipt: entryReceipt(saved.value) };
  };
  const readWithUnsaved = async (address: Binding): Promise<HostRead<RecordView>> => {
    const view = await reader.read(address);
    const unsaved = [...written.values()].flatMap(({ records, row }) =>
      row === undefined ? records : []
    );
    return view.kind === "found" && unsaved.length > 0
      ? projectRecords(binding, [...view.value.records.map(({ raw }) => raw), ...unsaved])
      : view;
  };
  const append = async (
    address: Binding,
    records: readonly HostRecord[],
    bare: boolean
  ): Promise<HostWrite> => {
    const key = batchKey(records);
    const entered = await inTurn(() => write(address, key, records, bare));
    return entered.kind === "found" ? await saveWritten(address, key, entered.value) : entered;
  };

  const store: ConfirmedHostRecords = {
    ...reader,
    capability: "confirmed",
    async confirmRow(address, row) {
      const walked = await walkTo(address, (into) => listedEffect(row, () => into.entries));
      if (walked.kind !== "found") return walked;
      if (walked.value === undefined) return { kind: "absent" };
      return await savedAs(address, (_into, now) => listedEffect(row, now));
    },
    append: (address, records) => append(address, records, false),
    async appendIf(address, records, may) {
      const key = batchKey(records);
      const entered = await inTurn(async () => {
        const view = await readWithUnsaved(address);
        if (view.kind !== "found") return unavailable(reasonOf(view));
        if (!may(view.value)) return { kind: "refused" } as const;
        return await write(address, key, records, false);
      });
      return entered.kind === "found" ? await saveWritten(address, key, entered.value) : entered;
    },
  };

  return {
    binding,
    store,
    tellsSaves: manager.flushSyncThenConfirm !== undefined,
    isOpen,
    survey: () =>
      walkTo(binding, (into) => ({
        entries: [...into.entries],
        cards: [...into.cards],
        tagged: [...into.tagged],
        olderEntries: into.olderEntries,
        used: into.used,
        copiedThrough: into.copiedThrough,
        olderCopiedThrough: into.olderCopiedThrough,
      })),
    effectOf: (row) => effectOf(binding, row),
    untilSaved,
    savedEntry(customType, data) {
      const words = JSON.stringify(data);
      return savedAs(binding, () =>
        entries.findLast((entry) => JSON.stringify(customData(entry, customType)) === words)
      );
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
    branchMoved: listAgain,
    slice,
    appendPart: (records) => append(binding, records, true),
  };
}

function reasonOf(read: Exclude<HostRead<unknown>, { kind: "found" }>): string {
  return read.kind === "unavailable" ? read.reason : "the journal no longer lists the entry";
}

export interface SavedPosts {
  readonly typed: readonly HandledIdentity[];
  readonly stopped: readonly HandledIdentity[];
}

const STOP_ENDS: readonly unknown[] = ["withdrawn", "stop-not-known"];

export function savedPosts(branch: readonly unknown[], sessionId: string): SavedPosts {
  const typed: HandledIdentity[] = [];
  const stopped: HandledIdentity[] = [];
  for (const stored of branch.flatMap((entry) => hostRecordsFromEntry(entry) ?? [])) {
    const isAttempt = field(stored, "kind") === "acceptance-attempt";
    const outcome = field(field(stored, "payload"), "outcome");
    if (!isAttempt && !STOP_ENDS.includes(field(outcome, "kind"))) continue;
    const decoded = decodeHostRecord(stored);
    const record = decoded.kind === "found" ? decoded.value.record : undefined;
    if (record?.sessionId !== sessionId) continue;
    if (record.kind === "completion") stopped.push(record.payload.identity);
    else if (record.kind === "acceptance-attempt") {
      const { identity, stoppedAt } = record.payload;
      (stoppedAt === undefined ? typed : stopped).push(identity);
    }
  }
  return { typed, stopped };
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
