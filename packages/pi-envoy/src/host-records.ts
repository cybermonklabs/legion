import { randomUUID } from "node:crypto";
import { messageFor } from "@legion/envoy-client/errors";
import {
  attemptKey,
  type HandledIdentity,
  heldAs,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DurableEffect,
  type DurableReceipt,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostRecordKind,
  type HostRecordPayloads,
  type HostRecords,
  type RecordView,
  type RowReference,
  sameBinding,
  type UnconfirmedHostRecords,
  type UnconfirmedOutcome,
} from "@legion/envoy-client/host/records";
import {
  HOST_RECORD_ENTRY,
  handledAttemptKey,
  hostRecordsFromEntry,
} from "@legion/pi-shared/dispatch-user-turn";
import type { JournalBinding, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { stringField } from "@legion/pi-shared/read-once";
import { isHistoryNotLoaded } from "@legion/pi-shared/session-history";
import {
  entryFolds,
  entryLocation,
  entryRow,
  entryTime,
  type Fold,
  field,
  gapName,
  recalledBy,
  type StoredRow,
  unavailable,
} from "./entry-fold";
import { mayHoldNames, type RecordEntries, recordEntries } from "./stored-records";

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

export function entryReceipt(row: RowReference): DurableReceipt {
  return {
    binding: row.binding,
    journal: row.journal,
    frontier: entryLocation(row),
    fence: { kind: "local" },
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
  /** The counts alone of a session whose older entries are not loaded; `whole` loads them. */
  survey(whole?: "whole"): Promise<HostRead<JournalSurvey>>;
  gapTold(gapId: string): Promise<HostRead<boolean>>;
  /** The message's line since the last compaction. What came before it was looked through when it was stored. */
  lateRow(identity: HandledIdentity): Promise<FoundRow>;
  rowOf(entryId: string): Promise<HostRead<RowReference>>;
  /** Dispatch gave this session that attempt of its message, and it gives a session one. */
  took(identity: HandledIdentity): void;
  acceptedAt(attempt: string): number | undefined;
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
  const folds = entryFolds(binding, {
    isSaving: (id) => saving.has(id),
    isTaken: ({ person }) =>
      person !== undefined && taken.has(handledAttemptKey(person.id, person.attempt)),
  });
  let listed: RecordEntries = { entries: [] };
  let fold: Fold | undefined;
  let loading: Promise<void> | undefined;

  const entryAt = (ordinal: number): unknown =>
    listed.entries[ordinal - (listed.base?.entries ?? 0)];

  const isOpen = (): boolean => {
    if (manager.getSessionId() !== binding.sessionId) return false;
    if (confirmer !== undefined) return sameBinding(binding, confirmer.getJournalBinding());
    return (manager.getHeader?.()?.journalId ?? binding.journalId) === binding.journalId;
  };

  const loadOlder = (): Promise<void> => {
    loading ??= (async () => {
      await manager.loadHistory?.("a message that this session's records may hold");
    })().finally(() => {
      loading = undefined;
    });
    return loading;
  };

  const foldNow = (): Fold => {
    const leaf = manager.getLeafId?.();
    if (fold !== undefined && typeof leaf === "string" && leaf === fold.leaf) return fold;
    listed = recordEntries(manager);
    const { base } = listed;
    const end = (base?.entries ?? 0) + listed.entries.length;
    const grown =
      fold !== undefined &&
      fold.failure === undefined &&
      fold.length <= end &&
      (fold.length === 0
        ? base === undefined
        : fold.tip !== undefined && entryAt(fold.length - 1) === fold.tip);
    const next = grown && fold !== undefined ? fold : folds.start(base);
    while (next.length < end && next.failure === undefined) {
      folds.step(next, entryAt(next.length), next.length);
      next.length += 1;
    }
    next.tip = entryAt(next.length - 1);
    next.leaf = leaf;
    const unlisted = saved.filter(({ id }) => !next.applied.has(id));
    if (unlisted.length > 0 && next.failure === undefined) {
      folds.apply(next, unlisted, next.length);
    }
    fold = next;
    return next;
  };

  const foldStored = (): Fold | undefined => {
    try {
      return foldNow();
    } catch (error) {
      if (manager.isHistoryLoaded?.() === false && isHistoryNotLoaded(error)) return undefined;
      throw error;
    }
  };

  /** The records as the journal holds them now, with the older entries loaded where `names` may be among them. */
  const walk = async (
    address: Binding,
    names: readonly string[] | "whole" = []
  ): Promise<HostRead<Fold>> => {
    const closed = unavailable("the session no longer writes the journal of these records");
    const answers = ({ base }: Fold): boolean =>
      base === undefined || (names !== "whole" && !mayHoldNames(base, binding, names));
    try {
      if (!sameBinding(address, binding) || !isOpen()) return closed;
      if (manager.isHistoryLoaded?.() === false && manager.readReducer === undefined) {
        await loadOlder();
      }
      let walked = foldStored();
      if (walked === undefined || !answers(walked)) {
        await loadOlder();
        if (!isOpen()) return closed;
        fold = undefined;
        walked = foldNow();
        if (!answers(walked)) return unavailable("Oh My Pi did not load the older entries");
      }
      return walked.failure ?? { kind: "found", value: walked };
    } catch (error) {
      return unavailable(messageFor(error));
    }
  };

  const search = async (
    address: Binding,
    identity: HandledIdentity,
    now: number
  ): Promise<FoundRow> => {
    const walked = await walk(address, recalledBy(identity));
    return walked.kind === "found" ? folds.search(walked.value, identity, now) : walked;
  };

  const reader = {
    async read(address: Binding, about?: HandledIdentity): Promise<HostRead<RecordView>> {
      const walked = await walk(address, about === undefined ? [] : recalledBy(about));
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
        if (fold !== undefined) folds.apply(fold, prepared.value, fold.length);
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
        stringField(entryAt(ordinal), "id") !== entryId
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
          seenAt: entryTime(entryAt(ordinal)),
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
      folds.apply(seen.value, batch, entryLocation(row).ordinal);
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
    async survey(whole) {
      const walked = await walk(binding, whole);
      if (walked.kind !== "found") return walked;
      const { cards, tagged, olderEntries, used } = walked.value;
      const { entries } = listed;
      return { kind: "found", value: { entries, cards, tagged, olderEntries, used } };
    },
    async gapTold(gapId) {
      const walked = await walk(binding, [gapName(gapId)]);
      if (walked.kind !== "found") return walked;
      const view = walked.value.projection.read();
      return view.kind === "found" ? { kind: "found", value: view.value.gaps.has(gapId) } : view;
    },
    async lateRow(identity) {
      const walked = await walk(binding);
      return walked.kind === "found" ? folds.search(walked.value, identity, Infinity) : walked;
    },
    async rowOf(entryId) {
      const walked = await walk(binding);
      if (walked.kind !== "found") return walked;
      const index = listed.entries.findLastIndex((entry) => stringField(entry, "id") === entryId);
      const entry = listed.entries[index];
      return typeof entry === "object" && entry !== null
        ? { kind: "found", value: entryRow(binding, entry, (listed.base?.entries ?? 0) + index) }
        : { kind: "absent" };
    },
    took({ person }) {
      if (person !== undefined) taken.add(handledAttemptKey(person.id, person.attempt));
    },
    acceptedAt: (attempt) => fold?.acceptedAt.get(attempt),
    async mayOwnLine(identity) {
      const walked = await walk(binding, recalledBy(identity));
      if (walked.kind !== "found") return walked;
      const key = attemptKey(identity);
      return {
        kind: "found",
        value: folds
          .typedLines(walked.value, identity)
          .some(({ owner, attempts }) =>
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
