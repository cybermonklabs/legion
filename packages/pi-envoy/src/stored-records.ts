import {
  type Binding,
  type HostRecord,
  type HostRecordPayloads,
  sameBinding,
} from "@legion/envoy-client/host/records";
import { relayPosition, savedFollows } from "@legion/envoy-client/host/saved-follows";
import {
  HOST_RECORD_ENTRY,
  handledMessages,
  hostRecordsFromEntry,
} from "@legion/pi-shared/dispatch-user-turn";
import {
  droppedKeysFormat,
  isDroppedKeys,
  mayHaveDropped,
  withDropped,
} from "@legion/pi-shared/dropped-keys";
import type { HostEntry, SessionContext, SessionReducer } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { readReducer } from "@legion/pi-shared/session-reducers";
import { untoldIn } from "@legion/pi-shared/stop-told";
import {
  entryFolds,
  type Fold,
  field,
  gapName,
  recalledBy,
  type StoredRecords,
  storedCardKeys,
} from "./entry-fold";
import { ENVOY_MESSAGE } from "./missed-messages";

/** What a session's records are read from: every entry, or what a compaction stored and the entries since. */
export interface RecordEntries {
  readonly base?: StoredRecords | undefined;
  readonly entries: readonly unknown[];
}

interface RecordsState {
  base: StoredRecords | null;
  since: HostEntry[];
}

/** With the records beside it, a half-full filter of this size takes at most 20 KB of a compaction's record. */
const NAMES_FILTER_BITS = 86_016;

const NO_JOURNAL: Binding = { sessionId: "", journalId: "" };

const sessionName = (sessionId: string): string => `session:${sessionId}`;

/** Whether the stored records are those of `binding`: a record from before a journal had an id belongs to each of its session. */
function keeps({ bindings }: StoredRecords, binding: Binding): boolean {
  return bindings.some(
    (kept) =>
      sameBinding(kept, binding) ||
      (kept.sessionId === binding.sessionId && kept.journalId === kept.sessionId)
  );
}

function lostSession(base: StoredRecords, binding: Binding): boolean {
  if (base.unread) return true;
  if (keeps(base, binding)) return false;
  return (
    base.bindings.some(({ sessionId }) => sessionId === binding.sessionId) ||
    mayHaveDropped(base.names, sessionName(binding.sessionId))
  );
}

/** Whether only the entries before the cut can tell what the journal says of a message with these names. */
export function mayHoldNames(
  base: StoredRecords,
  binding: Binding,
  names: readonly string[]
): boolean {
  return lostSession(base, binding) || names.some((name) => mayHaveDropped(base.names, name));
}

function bindingOf(record: unknown): readonly Binding[] {
  const sessionId = stringField(record, "sessionId");
  const journalId = stringField(record, "journalId");
  return sessionId === undefined || journalId === undefined ? [] : [{ sessionId, journalId }];
}

function namesIn(entry: HostEntry): readonly string[] {
  const records = hostRecordsFromEntry(entry);
  if (records !== undefined) {
    return records.flatMap((record) => {
      const payload = field(record, "payload");
      const gapId = stringField(payload, "gapId");
      return [
        ...recalledBy(field(payload, "identity")),
        ...(gapId === undefined ? [] : [gapName(gapId)]),
      ];
    });
  }
  return entry.type === "custom_message" && entry.customType === ENVOY_MESSAGE
    ? storedCardKeys(entry)
    : [];
}

function storedRecord<Kind extends "follow-change" | "relay-position">(
  binding: Binding,
  kind: Kind,
  payload: HostRecordPayloads[Kind]
): unknown {
  const id = `stored:${kind}`;
  return { format: 1, required: true, ...binding, id, recordedAt: 0, kind, payload };
}

/** The records that a start reads by itself, or whose line may still come; undefined where the records cannot be read. */
function keptOf(
  { endOf, search }: ReturnType<typeof entryFolds>,
  into: Fold,
  builtAt: number
): readonly unknown[] | undefined {
  const read = into.projection.read();
  if (into.failure !== undefined || read.kind !== "found") return undefined;
  const view = read.value;
  const unfinished = new Set(untoldIn(view, builtAt).map(({ id }) => id));
  const posts = new Set<string>();
  for (const { id, identity, outcome, displayEffect } of view.completions) {
    if (outcome.kind !== "stop-not-known" || displayEffect !== undefined) continue;
    if (search(into, identity, Infinity).kind !== "absent") continue;
    unfinished.add(id);
    if (identity.person !== undefined) posts.add(identity.person.id);
  }
  for (const [post, attempts] of into.accepted) {
    if (attempts.some(({ identity }) => endOf(into, identity) === undefined)) posts.add(post);
  }
  const isKept = (record: HostRecord): boolean => {
    switch (record.kind) {
      case "initialization":
        return record.payload === view.initialization;
      case "completion":
        return unfinished.has(record.id);
      case "acceptance-attempt":
        return posts.has(record.payload.identity.person?.id ?? "");
      default:
        return false;
    }
  };
  const { state, position } = savedFollows(view);
  return [
    ...view.records.flatMap(({ record }) =>
      record !== undefined && isKept(record) ? [record] : []
    ),
    ...(state === undefined
      ? []
      : [
          storedRecord(view.binding, "follow-change", {
            operation: "replace",
            ...state,
            since: position?.follows,
            ended: position?.ended,
          }),
        ]),
    ...(position === undefined
      ? []
      : [storedRecord(view.binding, "relay-position", relayPosition(position))]),
  ];
}

function foldOf(binding: Binding, { base, since }: RecordsState) {
  const folds = entryFolds(binding);
  const into = folds.start(base ?? undefined);
  for (const entry of since) {
    folds.step(into, entry, into.length);
    into.length += 1;
  }
  return { folds, into };
}

/** The journals of the session that wrote last: a session copied from another one keeps that one's records and reads none of them. */
function journalsOf(owners: readonly Binding[]): readonly Binding[] {
  const sessionId = owners.at(-1)?.sessionId;
  if (sessionId === undefined) return [];
  const ids = new Set(
    owners.filter((owner) => owner.sessionId === sessionId).map(({ journalId }) => journalId)
  );
  if (ids.size > 1) ids.delete(sessionId);
  return [...ids].map((journalId) => ({ sessionId, journalId }));
}

function reduced(state: RecordsState, builtAt: number): StoredRecords {
  const { base, since } = state;
  const owners = [
    ...(base?.bindings ?? []),
    ...since.flatMap((entry) => (hostRecordsFromEntry(entry) ?? []).flatMap(bindingOf)),
  ];
  const bindings = journalsOf(owners);
  const [own = NO_JOURNAL, ...others] = bindings;
  const first = foldOf(own, state);
  const kept = [first, ...others.map((binding) => foldOf(binding, state))].map(({ folds, into }) =>
    keptOf(folds, into, builtAt)
  );
  const { length: count, olderEntries, used } = first.into;
  const unread =
    kept.includes(undefined) ||
    (base !== null && bindings.some((binding) => lostSession(base, binding)));
  return {
    entries: count,
    olderEntries,
    used,
    bindings,
    records: unread ? [] : kept.flatMap((records) => records ?? []),
    names: withDropped(
      base?.names ?? "",
      new Set([
        ...since.flatMap(namesIn),
        ...owners.flatMap(({ sessionId }) =>
          sessionId === own.sessionId ? [] : [sessionName(sessionId)]
        ),
      ]),
      NAMES_FILTER_BITS
    ),
    unread,
  };
}

const isCount = (value: unknown): boolean => Number.isSafeInteger(value) && Number(value) >= 0;

function isStoredRecords(value: unknown): value is StoredRecords {
  const bindings = field(value, "bindings");
  return (
    isCount(field(value, "entries")) &&
    isCount(field(value, "olderEntries")) &&
    typeof field(value, "used") === "boolean" &&
    typeof field(value, "unread") === "boolean" &&
    Array.isArray(bindings) &&
    bindings.every((binding) => bindingOf(binding).length === 1) &&
    Array.isArray(field(value, "records")) &&
    isDroppedKeys(field(value, "names"), NAMES_FILTER_BITS)
  );
}

export const recordsReducer: SessionReducer<RecordsState, RecordEntries> = {
  id: "pi-envoy.host-records",
  version: 1,
  scope: "file",
  retains: `the host records that a start reads by itself, and ${droppedKeysFormat(NAMES_FILTER_BITS)} of every name by which a message, a card or a told loss can come again`,
  init: () => ({ base: null, since: [] }),
  step(state, entry) {
    state.since.push(entry);
  },
  bound: (state, builtAt) =>
    state.since.length === 0 ? state : { base: reduced(state, builtAt), since: [] },
  read: ({ base, since }) => ({ base: base ?? undefined, entries: since }),
  validate: (state): state is RecordsState =>
    (field(state, "base") === null || isStoredRecords(field(state, "base"))) &&
    Array.isArray(field(state, "since")),
};

/** What the session's records are read from now. Only a session whose older entries are not loaded reads the reducer. */
export function recordEntries(manager: SessionContext["sessionManager"]): RecordEntries {
  return manager.isHistoryLoaded?.() === false
    ? readReducer(manager, recordsReducer, undefined)
    : { entries: manager.getEntries() };
}

const storedEntries = new WeakMap<StoredRecords, HostEntry>();

/**
 * The Dispatch messages whose line the conversation holds, for the lines since the last compaction: a line comes after
 * its attempt is accepted and before its end is saved, so the stored records name each one whose line can still come.
 */
export function shownMessages(manager: SessionContext["sessionManager"]): ReadonlySet<string> {
  const { base, entries } = recordEntries(manager);
  if (base === undefined) return handledMessages(entries);
  const stored = storedEntries.get(base) ?? {
    type: "custom",
    customType: HOST_RECORD_ENTRY,
    data: { records: base.records },
  };
  storedEntries.set(base, stored);
  return handledMessages([stored, ...entries]);
}
