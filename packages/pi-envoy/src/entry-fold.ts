import {
  attemptKey,
  findRepeat,
  type HandledIdentity,
  HandledIdentitySchema,
  heldAs,
  namesOf,
} from "@legion/envoy-client/host/identity";
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover";
import {
  type Binding,
  createRecordProjection,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type RecordProjection,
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

export function entryRow(binding: Binding, entry: object, ordinal: number): RowReference {
  return {
    binding,
    journal: { journalId: binding.journalId, incarnation: binding.journalId },
    location: { kind: "entry", entryId: stringField(entry, "id") ?? `entry-${ordinal}`, ordinal },
  };
}

/** When the entry was written, which is when the agent saw it, or nothing where it names no time. */
export function entryTime(entry: unknown): number | undefined {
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

export const field = (holder: unknown, key: string): unknown =>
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

const identityKeys = (identity: unknown): CardKeys => ({
  event: stringField(identity, "eventId"),
  dedupe: stringField(identity, "dedupeKey"),
  publication: stringField(identity, "publicationDigest"),
  person: stringField(field(identity, "person"), "id"),
});

/** Every name by which a later copy of the message can be found: two identities that repeat each other share one. */
export const recalledBy = (identity: unknown): readonly string[] => keysOf(identityKeys(identity));

export const gapName = (gapId: string): string => `gap:${gapId}`;

export function storedCardKeys(card: object): readonly string[] {
  const { details, cardEvent } = storedFacts(card);
  const kept = identityKeys(details?.envoyIdentity);
  return keysOf({
    ...kept,
    event: kept.event ?? stringField(details, "event_id") ?? cardEvent,
    dedupe: kept.dedupe ?? stringField(details, "dedupe_key"),
  });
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

function rebound(binding: Binding, record: unknown): unknown {
  const { sessionId, journalId } = binding;
  if (typeof record !== "object" || record === null) return record;
  if (stringField(record, "sessionId") !== sessionId) return record;
  if (stringField(record, "journalId") !== sessionId) return record;
  const payload = field(record, "payload");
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

/** What a compaction stored of the entries before its cut. */
export interface StoredRecords {
  readonly entries: number;
  readonly olderEntries: number;
  readonly used: boolean;
  /** The journals of the one session whose records are kept, and those records. */
  readonly bindings: readonly Binding[];
  readonly records: readonly unknown[];
  /** A filter of every name in those entries (`recalledBy`), and of the sessions whose records are not kept. */
  readonly names: string;
  /** Whether each reader needs the entries themselves. */
  readonly unread: boolean;
}

export interface Fold {
  readonly base: StoredRecords | undefined;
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
  readonly acceptedAt: Map<string, number>;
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

export const unavailable = (reason: string) => ({ kind: "unavailable" as const, reason });

/** What only the running process knows of its records. */
export interface LiveRecords {
  /** A record whose save is under way counts once its entry is confirmed. */
  readonly isSaving: (id: string) => boolean;
  /** Dispatch gave this session that attempt of its message, and it gives a session one. */
  readonly isTaken: (identity: HandledIdentity) => boolean;
}

const NOTHING_LIVE: LiveRecords = { isSaving: () => false, isTaken: () => false };

export function entryFolds(binding: Binding, live: LiveRecords = NOTHING_LIVE) {
  const ownOf = (records: readonly unknown[]): readonly unknown[] =>
    records
      .map((record) => rebound(binding, record))
      .filter((record) => !isForeign(binding, record));

  const apply = (into: Fold, records: readonly unknown[], ordinal: number): void => {
    for (const record of records) {
      const id = stringField(record, "id");
      if (id !== undefined) into.applied.add(id);
      if (stringField(record, "kind") !== "acceptance-attempt") continue;
      const identity = HandledIdentitySchema.safeParse(field(field(record, "payload"), "identity"));
      if (!identity.success || identity.data.person === undefined) continue;
      const { id: post, attempt } = identity.data.person;
      push(into.accepted, post, { identity: identity.data, ordinal });
      const at = field(field(record, "payload"), "acceptedAt");
      const key = handledAttemptKey(post, attempt);
      if (typeof at === "number" && !into.acceptedAt.has(key)) into.acceptedAt.set(key, at);
      for (const { text } of namesOf(identity.data)) push(into.acceptedNames, text, post);
    }
    const applied = into.projection.append(records as readonly (string | HostRecord)[]);
    if (applied.kind === "unavailable") into.failure = applied;
  };

  const start = (base?: StoredRecords): Fold => {
    const into: Fold = {
      base,
      length: base?.entries ?? 0,
      tip: undefined,
      leaf: undefined,
      projection: createRecordProjection(binding),
      applied: new Set(),
      cards: [],
      cardsByKey: new Map(),
      tagged: [],
      accepted: new Map(),
      acceptedNames: new Map(),
      acceptedAt: new Map(),
      unconfirmed: new Map(),
      lastRecord: undefined,
      olderEntries: base?.olderEntries ?? 0,
      used: base?.used ?? false,
      failure: undefined,
    };
    if (base !== undefined) apply(into, ownOf(base.records), base.entries - 1);
    return into;
  };

  const stepRecords = (into: Fold, entry: object, ordinal: number): void => {
    const records = hostRecordsFromEntry(entry);
    if (records === undefined) {
      into.failure = unavailable("an entry of host records holds no list of records");
      return;
    }
    const own = ownOf(records);
    if (own.length === 0) return;
    const row = entryRow(binding, entry, ordinal);
    into.lastRecord = row;
    const settled = own.filter((record) => {
      const id = stringField(record, "id");
      if (id === undefined) return true;
      if (!live.isSaving(id)) return !into.applied.has(id);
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
      attempts.findLast(live.isTaken) ??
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
    const cards = new Set(recalledBy(identity).flatMap((key) => into.cardsByKey.get(key) ?? []));
    return [...cards].flatMap((stored): ShownRow[] => {
      const shown = cardIdentity(binding.sessionId, stored.entry);
      return shown === undefined ? [] : [{ shown, stored }];
    });
  };

  const search = (into: Fold, identity: HandledIdentity, now: number): FoundRow => {
    const found = findRepeat(
      [...typedRows(into, identity), ...cardRows(into, identity)],
      ({ shown, stored }) => heldAs(shown, entryTime(stored.entry) ?? Date.now()),
      identity,
      now
    );
    if (found === undefined) return { kind: "absent" };
    const { entry, row } = found.stored;
    return { kind: "found", value: row, seenAt: entryTime(entry) };
  };

  return { start, apply, step, endOf, typedLines, search };
}
