import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { createEncoder, toUint8Array, writeUint8Array, writeVarUint8Array } from "lib0/encoding";
import { ySyncPluginKey } from "y-prosemirror";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import { keptEntries } from "./kept-text";
import { addsParking, documentClients, ofAnotherHistory, scratchOf } from "./parking";
import {
  keepInMemory,
  keepRecoveryInMemory,
  memoryPendingEdits,
  parkedInMemory,
  setAsideInMemory,
  takeRecoveriesInMemory,
} from "./pending-memory";
import {
  type KeptRow,
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RestoredEdit,
  type RowWriter,
  sameBytes,
} from "./pending-rows";
import { FRAGMENT_NAME } from "./roots";
import { changesOnlyDerived, readField } from "./sync-wire";

declare global {
  interface Window {
    __dispatchReplayPause?: (rowsApplied: number) => Promise<void>;
  }
}

export interface PendingState {
  count: number;
  kept: number;
  readOnly: boolean;
  stored: boolean;
  oldestAt?: number;
}

export interface UnsavedEntry {
  from: number;
  to: number;
  text: string | undefined;
}

export interface SaveOutcome {
  unsaved: UnsavedEntry[];
}

export interface RefusalOutcome {
  changed: boolean;
  dropped: number;
  kept: number;
  keptInTab: number;
  reason?: string;
}

export const NOTHING_DROPPED: Readonly<RefusalOutcome> = Object.freeze({
  changed: false,
  dropped: 0,
  kept: 0,
  keptInTab: 0,
});

export interface PendingSync {
  socketOpened(): void;
  frameWritten(frame: Uint8Array): void;
  filterOutgoing<Frame extends Uint8Array>(
    frame: Frame
  ): Frame | Uint8Array<ArrayBuffer> | undefined;
  frameReceived(frame: Uint8Array): Promise<void>;
  authenticated(readOnly: boolean): void;
  synced(): Promise<void>;
  saved(): Promise<SaveOutcome>;
  unconfirmed(): { at: number; update: Uint8Array }[];
  awaitsAnswer(): boolean;
  mayCollect(): boolean;
  refusalSeen(seed: ReadonlyMap<number, number> | undefined): void;
  refused(): Promise<RefusalOutcome>;
  rebuilt(): Promise<void>;
  destroy(): void;
}

interface RecordedUpdate {
  ordinal: number;
  seq: number | undefined;
  update: Uint8Array;
  userEdit: boolean;
  at: number;
  stored: boolean | undefined;
  durable: boolean | undefined;
  written: Promise<void>;
}

interface RestoredRow {
  key: PendingKey;
  ordinal: number;
  recovery: boolean;
  stored: Uint8Array;
  sent: Uint8Array;
}

interface KeptRepair {
  through: number;
  update: Uint8Array;
}

type SentFrame = { kind: "update"; update: Uint8Array } | { kind: "step2"; through: number };

export interface PendingSyncOptions {
  artifactId: string;
  doc: Y.Doc;
  onChange(state: PendingState): void;
  onUserEditSaved?(): void;
  remoteOrigin: unknown;
  send(update: Uint8Array): void;
  store: Promise<PendingEdits | undefined>;
  deleteCount?: number;
  writer?: RowWriter;
}

const RECOVERY = Symbol("recovery row");

const CARRIED = Symbol("recovery kept in memory");

function keyText(key: PendingKey): string {
  return `${key[1]}:${key[2]}`;
}

interface PictureCount {
  linked: number;
  unlinked: number;
}

function countPictures(scratch: Y.Doc): Map<string, PictureCount> {
  const pictures = new Map<string, PictureCount>();
  const walk = (parent: Y.XmlFragment | Y.XmlElement) => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) {
        continue;
      }
      if (child.nodeName === "image") {
        const picture = JSON.stringify(
          ["src", "alt", "title"].map((name) => child.getAttribute(name) ?? "")
        );
        const count = pictures.get(picture) ?? { linked: 0, unlinked: 0 };
        count[child.getAttribute("link") ? "linked" : "unlinked"] += 1;
        pictures.set(picture, count);
      }
      walk(child);
    }
  };
  walk(scratch.getXmlFragment(FRAGMENT_NAME));
  return pictures;
}

// An editor built before linked images writes a picture again without its link, in place or in a
// new element, and changes nothing else of it.
function tookALink(before: Map<string, PictureCount>, after: Map<string, PictureCount>): boolean {
  for (const [picture, was] of before) {
    const is = after.get(picture);
    if (is !== undefined && is.linked < was.linked && is.unlinked > was.unlinked) {
      return true;
    }
  }
  return false;
}

function isEditorRepair(origin: unknown, transaction: Y.Transaction): boolean {
  return origin === ySyncPluginKey && !transaction.meta.has("addToHistory");
}

function unsavedEntries(
  clientId: number,
  edits: readonly { at: number; ordinal: number; update: Uint8Array }[]
): UnsavedEntry[] {
  const rows = edits.map(
    (edit): KeptRow => ({
      at: edit.at,
      clientId,
      deletes: undefined,
      document: undefined,
      key: ["", clientId, edit.ordinal],
      kind: undefined,
      login: undefined,
      parked: false,
      seq: edit.ordinal,
      tabOnly: false,
      update: edit.update,
    })
  );
  return keptEntries(rows).map((entry) => ({
    from: entry.from,
    text: entry.summary.insertsText ? entry.summary.insertedText : undefined,
    to: entry.to,
  }));
}

export function unsavedEntriesOfRows(
  rows: readonly { at: number; clientId: number; update: Uint8Array }[]
): UnsavedEntry[] {
  const byClient = new Map<number, { at: number; ordinal: number; update: Uint8Array }[]>();
  for (const { at, clientId, update } of rows) {
    const edits = byClient.get(clientId) ?? [];
    edits.push({ at, ordinal: edits.length + 1, update });
    byClient.set(clientId, edits);
  }
  return [...byClient].flatMap(([clientId, edits]) => unsavedEntries(clientId, edits));
}

function releaseDeleted(doc: Y.Doc, update: Uint8Array): void {
  if (!doc.gc) {
    return;
  }
  const { ds } = Y.decodeUpdate(update);
  for (const [client, ranges] of ds.clients) {
    const state = Y.getState(doc.store, client);
    const held = ranges
      .filter((range) => range.clock < state)
      .map((range) => ({ clock: range.clock, len: Math.min(range.len, state - range.clock) }));
    if (held.length === 0) {
      ds.clients.delete(client);
    } else {
      ds.clients.set(client, held);
    }
  }
  Y.tryGc(ds, doc.store, () => true);
}

type ClockRange = { clock: number; len: number };

type DecodedUpdate = {
  structs: readonly (Y.Item | Y.GC | Y.Skip)[];
  ds: { clients: ReadonlyMap<number, readonly ClockRange[]> };
};

function rangesLeft(
  ranges: readonly ClockRange[],
  removed: readonly ClockRange[],
  end: number
): ClockRange[] {
  const cuts = [...removed].sort((left, right) => left.clock - right.clock);
  const left: ClockRange[] = [];
  for (const range of ranges) {
    let start = range.clock;
    const stop = Math.min(range.clock + range.len, end);
    for (const cut of cuts) {
      if (start >= stop) {
        break;
      }
      const cutEnd = cut.clock + cut.len;
      if (cutEnd <= start || cut.clock >= stop) {
        continue;
      }
      if (cut.clock > start) {
        left.push({ clock: start, len: cut.clock - start });
      }
      start = cutEnd;
    }
    if (start < stop) {
      left.push({ clock: start, len: stop - start });
    }
  }
  return left;
}

function structRanges(updates: readonly DecodedUpdate[]): Map<number, ClockRange[]> {
  const clients = new Map<number, ClockRange[]>();
  for (const { structs } of updates) {
    for (const struct of structs) {
      if (struct instanceof Y.Skip) {
        continue;
      }
      const { client, clock } = struct.id;
      const ranges = clients.get(client) ?? [];
      clients.set(client, ranges);
      const last = ranges.at(-1);
      if (last !== undefined && last.clock + last.len === clock) {
        last.len += struct.length;
      } else {
        ranges.push({ clock, len: struct.length });
      }
    }
  }
  return clients;
}

function addDeletions(
  removed: Map<number, ClockRange[]>,
  clients: ReadonlyMap<number, readonly ClockRange[]>
): void {
  for (const [client, ranges] of clients) {
    removed.set(client, [...(removed.get(client) ?? []), ...ranges]);
  }
}

function repairDeletions(repairs: readonly KeptRepair[]): Map<number, ClockRange[]> {
  const removed = new Map<number, ClockRange[]>();
  for (const repair of repairs) {
    addDeletions(removed, Y.decodeUpdate(repair.update).ds.clients);
  }
  return removed;
}

function cutBack(
  doc: Y.Doc,
  state: Uint8Array,
  cut: Map<number, number>,
  removed: ReadonlyMap<number, readonly ClockRange[]>
): Y.Doc {
  const copy = new Y.Doc({ gc: false });
  Y.applyUpdate(copy, state);
  for (const [client, cutClock] of cut) {
    if (cutClock === 0) {
      continue;
    }
    const structs = copy.store.clients.get(client);
    if (structs === undefined || structs.length === 0) {
      continue;
    }
    const index = Y.findIndexSS(structs, cutClock - 1);
    const struct = structs[index];
    if (struct instanceof Y.GC && struct.id.clock + struct.length > cutClock) {
      const keep = cutClock - struct.id.clock;
      const tail = new Y.GC(Y.createID(client, cutClock), struct.length - keep);
      struct.length = keep;
      structs.splice(index + 1, 0, tail);
    }
  }
  const recovered = Y.createDocFromSnapshot(
    copy,
    Y.createSnapshot(Y.createDeleteSet(), cut),
    new Y.Doc({ gc: false })
  );
  copy.destroy();
  recovered.transact((transaction) => {
    for (const [client, ranges] of Y.createDeleteSetFromStructStore(doc.store).clients) {
      for (const { clock, len } of rangesLeft(
        ranges,
        removed.get(client) ?? [],
        cut.get(client) ?? 0
      )) {
        const end = clock + len;
        Y.getItemCleanStart(transaction, Y.createID(client, clock));
        if (end < Y.getState(recovered.store, client)) {
          Y.getItemCleanStart(transaction, Y.createID(client, end));
        }
        const structs = recovered.store.clients.get(client);
        if (structs === undefined) {
          continue;
        }
        for (let index = Y.findIndexSS(structs, clock); index < structs.length; index += 1) {
          const item = structs[index];
          if (item.id.clock >= end) {
            break;
          }
          if (item instanceof Y.Item) {
            item.delete(transaction);
          }
        }
      }
    }
  });
  return recovered;
}

function planRefusal<Row extends Pick<RestoredRow, "recovery" | "stored" | "sent">>(
  doc: Y.Doc,
  seed: ReadonlyMap<number, number>,
  repairs: readonly KeptRepair[],
  units: readonly Uint8Array[],
  restored: readonly Row[]
): { recovery: Uint8Array; recoveryDrops: Row[]; recoveryParks: Row[]; tainted: boolean[] } {
  const from = new Map(seed);
  const excludes = (client: number, clock: number, length = 1): boolean => {
    const bound = from.get(client);
    return bound !== undefined && clock + length > bound;
  };
  const exclude = (client: number, clock: number): boolean => {
    const bound = from.get(client);
    if (bound !== undefined && bound <= clock) {
      return false;
    }
    from.set(client, clock);
    return true;
  };
  const buildsOnExcluded = (struct: Y.Item | Y.GC | Y.Skip): boolean =>
    struct instanceof Y.Item &&
    [struct.origin, struct.rightOrigin, struct.parent instanceof Y.ID ? struct.parent : null].some(
      (id) => id !== null && excludes(id.client, id.clock)
    );
  const touchesExcluded = ({ structs, ds }: DecodedUpdate): boolean =>
    structs.some(
      (struct) =>
        !(struct instanceof Y.Skip) && excludes(struct.id.client, struct.id.clock, struct.length)
    ) ||
    [...ds.clients].some(([client, ranges]) =>
      ranges.some((range) => excludes(client, range.clock, range.len))
    );
  const state = Y.encodeStateAsUpdate(doc);
  const decoded = units.map((update) => Y.decodeUpdate(update));
  const structLists = [Y.decodeUpdate(state).structs, ...decoded.map((unit) => unit.structs)];
  const tainted = units.map(() => false);
  let changed = true;
  while (changed) {
    changed = false;
    for (const structs of structLists) {
      for (const struct of structs) {
        if (buildsOnExcluded(struct) && exclude(struct.id.client, struct.id.clock)) {
          changed = true;
        }
      }
    }
    decoded.forEach((unit, index) => {
      if (tainted[index] || !touchesExcluded(unit)) {
        return;
      }
      tainted[index] = true;
      changed = true;
      for (const struct of unit.structs) {
        if (!(struct instanceof Y.Skip)) {
          exclude(struct.id.client, struct.id.clock);
        }
      }
    });
  }

  const cut = new Map<number, number>();
  for (const [client, clock] of Y.decodeStateVector(Y.encodeStateVector(doc))) {
    cut.set(client, Math.min(clock, from.get(client) ?? clock));
  }
  const removed = repairDeletions(repairs);
  const carried = new Map<number, ClockRange[]>();
  decoded.forEach((unit, index) => {
    addDeletions(tainted[index] ? removed : carried, unit.ds.clients);
  });
  const inRefusedRows = structRanges(decoded.filter((_, index) => tainted[index]));
  const holdsMoreRefused = (update: DecodedUpdate): boolean =>
    [...structRanges([update])].some(([client, ranges]) => {
      const bound = from.get(client);
      return (
        bound !== undefined &&
        rangesLeft(
          ranges,
          [{ clock: 0, len: bound }, ...(inRefusedRows.get(client) ?? [])],
          Number.POSITIVE_INFINITY
        ).length > 0
      );
    });
  const recoveryParks: Row[] = [];
  const recoveryDrops: Row[] = [];
  for (const row of restored) {
    const held = row.recovery ? Y.decodeUpdate(row.stored) : undefined;
    if (held === undefined || !touchesExcluded(held)) {
      continue;
    }
    if (holdsMoreRefused(held)) {
      recoveryParks.push(row);
      addDeletions(removed, Y.decodeUpdate(row.sent).ds.clients);
    } else {
      recoveryDrops.push(row);
    }
  }
  for (const [client, ranges] of removed) {
    removed.set(client, rangesLeft(ranges, carried.get(client) ?? [], Number.POSITIVE_INFINITY));
  }
  const recovered = cutBack(doc, state, cut, removed);
  const recovery = Y.encodeStateAsUpdate(recovered);
  recovered.destroy();
  return { recovery, recoveryDrops, recoveryParks, tainted };
}

function withoutSetApart(
  doc: Y.Doc,
  row: RestoredEdit,
  setApart: readonly RestoredEdit[],
  sendable: readonly RestoredEdit[]
): Uint8Array | undefined {
  const inRow = structRanges([Y.decodeUpdate(row.update)]);
  const seed = new Map<number, number>();
  const units: Uint8Array[] = [];
  const removed = new Map<number, ClockRange[]>();
  for (const { kind, update } of setApart) {
    const decoded = Y.decodeUpdate(update);
    const unsent = [...structRanges([decoded])].flatMap(([client, ranges]) =>
      ranges
        .filter(
          ({ clock, len }) =>
            clock + len > Y.getState(doc.store, client) &&
            (inRow.get(client) ?? []).some(
              (held) => clock < held.clock + held.len && held.clock < clock + len
            )
        )
        .map(({ clock }) => [client, clock] as const)
    );
    if (kind === "recovery" || unsent.length === 0) {
      continue;
    }
    for (const [client, clock] of unsent) {
      seed.set(client, Math.min(clock, seed.get(client) ?? clock));
    }
    units.push(update);
    addDeletions(removed, decoded.ds.clients);
  }
  if (units.length === 0) {
    return row.update;
  }
  const kept = Y.createDeleteSetFromStructStore(doc.store).clients;
  for (const { kind, update } of sendable) {
    if (kind !== "recovery") {
      units.push(update);
      addDeletions(kept, Y.decodeUpdate(update).ds.clients);
    }
  }
  const whole = new Y.Doc({ gc: false });
  Y.applyUpdate(whole, Y.encodeStateAsUpdate(doc));
  Y.applyUpdate(whole, row.update);
  const { recovery, recoveryParks } = planRefusal(whole, seed, [], units, [
    { recovery: true, sent: row.update, stored: row.update },
  ]);
  whole.destroy();
  const deleted = Y.decodeUpdate(recovery).ds.clients;
  const stillDeletes = [...removed].some(([client, ranges]) => {
    const restoredText = rangesLeft(ranges, kept.get(client) ?? [], Number.POSITIVE_INFINITY);
    return (deleted.get(client) ?? []).some(({ clock, len }) =>
      restoredText.some((range) => clock < range.clock + range.len && range.clock < clock + len)
    );
  });
  return recoveryParks.length > 0 || stillDeletes ? undefined : recovery;
}

function withoutRepairs(
  doc: Y.Doc,
  update: Uint8Array,
  repairs: readonly KeptRepair[]
): Uint8Array {
  const starts = new Map<number, number>();
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Skip)) {
      const { client, clock } = struct.id;
      starts.set(client, Math.min(clock, starts.get(client) ?? clock));
    }
  }
  const whole = Y.decodeStateVector(Y.encodeStateVector(doc));
  const base = new Map<number, number>();
  for (const [client, clock] of whole) {
    base.set(client, starts.get(client) ?? clock);
  }
  const clean = cutBack(doc, Y.encodeStateAsUpdate(doc), whole, repairDeletions(repairs));
  const rewritten = Y.encodeStateAsUpdate(clean, Y.encodeStateVector(base));
  clean.destroy();
  return rewritten;
}

export function startPendingSync({
  artifactId,
  doc,
  onChange,
  onUserEditSaved,
  remoteOrigin,
  send,
  store,
  deleteCount,
  writer = { document: undefined, login: undefined },
}: PendingSyncOptions): PendingSync {
  let destroyed = false;
  let readOnly = false;
  let derived: { ordinal: number; update: Uint8Array }[] = [];
  let syncedReadOnly: boolean | undefined;
  let lastState: PendingState | undefined;
  let lastUnsaved = "";
  let nextOrdinal = 0;
  let reporting: Promise<void> | undefined;
  let reportAgain = false;
  let durable = false;
  const persistedSeqByOrdinal = new Map<number, number>();
  let writesAsked = 0;
  let writesOut = 0;
  let recorded: RecordedUpdate[] = [];
  let restoredRows: RestoredRow[] = [];
  let sent: SentFrame[] = [];
  let seed: ReadonlyMap<number, number> | undefined;
  let lastRefused: RestoredRow | undefined;
  let refusing = false;
  let keeping = false;
  let restoring = false;
  let repairs: KeptRepair[] = [];
  let repairing = false;

  const ready: Promise<PendingEdits> = store
    .catch((error: unknown) => {
      console.error("Could not open the browser's pending document edits", error);
      return undefined;
    })
    .then((edits) => {
      durable = edits !== undefined;
      const kept = edits ?? memoryPendingEdits(artifactId, doc.clientID, deleteCount, writer);
      kept.onChangedElsewhere(() => {
        if (!destroyed) void report();
      });
      return kept;
    });
  const report = (): Promise<void> => {
    if (reporting !== undefined) {
      reportAgain = true;
      return reporting;
    }
    reporting = (async () => {
      do {
        reportAgain = false;
        const edits = await ready;
        if (destroyed) {
          return;
        }
        if (writesOut > 0) continue;
        const askedBefore = writesAsked;
        const tally = await edits.tally();
        if (writesAsked !== askedBefore) continue;
        const state: PendingState = {
          count: tally.count,
          kept: tally.kept,
          readOnly,
          stored: durable,
          ...(!durable || tally.oldestAt === undefined ? {} : { oldestAt: tally.oldestAt }),
        };
        const unsaved = recorded
          .filter((entry) => entry.durable === false)
          .map((entry) => entry.ordinal)
          .join(",");
        if (
          lastState === undefined ||
          lastState.count !== state.count ||
          lastState.kept !== state.kept ||
          lastState.readOnly !== state.readOnly ||
          lastState.stored !== state.stored ||
          lastState.oldestAt !== state.oldestAt ||
          lastUnsaved !== unsaved
        ) {
          lastState = state;
          lastUnsaved = unsaved;
          onChange(state);
        }
      } while (reportAgain);
    })()
      .catch((error: unknown) => {
        console.error("Could not count the browser's pending document edits", error);
      })
      .finally(() => {
        reporting = undefined;
      });
    return reporting;
  };

  const record = (update: Uint8Array, ordinal: number, userEdit: boolean): RecordedUpdate => {
    const entry: RecordedUpdate = {
      at: Date.now(),
      durable: undefined,
      ordinal,
      seq: undefined,
      stored: undefined,
      update,
      userEdit,
      written: Promise.resolve(),
    };
    recorded.push(entry);
    writesAsked += 1;
    writesOut += 1;
    entry.written = ready
      .then((edits) => {
        const row = edits.record(update);
        entry.seq = row.seq;
        persistedSeqByOrdinal.set(entry.ordinal, row.seq);
        return row.written;
      })
      .then(
        async (seq: number) => {
          writesOut -= 1;
          entry.seq = seq;
          persistedSeqByOrdinal.set(entry.ordinal, seq);
          entry.stored = true;
          entry.durable = durable;
          await report();
        },
        async (error: unknown) => {
          writesOut -= 1;
          entry.stored = false;
          entry.durable = false;
          persistedSeqByOrdinal.delete(entry.ordinal);
          console.error("Could not store a pending document edit", error);
          await report();
        }
      );
    return entry;
  };

  const foreignRows = (rows: readonly RestoredEdit[]): RestoredEdit[] => {
    const restoredHere = new Set(restoredRows.map((row) => keyText(row.key)));
    return rows.filter((row) => row.key[1] !== doc.clientID && !restoredHere.has(keyText(row.key)));
  };

  const holdsUnanswered = (): boolean =>
    recorded.length > 0 || restoredRows.length > 0 || derived.length > 0;
  const handlingOf = (
    origin: unknown,
    transaction: Y.Transaction
  ): "ignored" | "held" | "recorded" | "repair" => {
    if (destroyed || origin === remoteOrigin || origin === RECOVERY) {
      return "ignored";
    }
    if (isEditorRepair(origin, transaction)) {
      return refusing || holdsUnanswered() ? "repair" : "ignored";
    }
    if (refusing) {
      return "ignored";
    }
    if (changesOnlyDerived(transaction)) {
      return "held";
    }
    return readOnly ? "ignored" : "recorded";
  };

  const oldestUnanswered = (): number => {
    let oldest = Number.POSITIVE_INFINITY;
    for (const entries of [recorded, restoredRows, derived]) {
      for (const entry of entries) {
        oldest = Math.min(oldest, entry.ordinal);
      }
    }
    return oldest;
  };

  const releaseRepairs = (): void => {
    if (refusing || repairs.length === 0) {
      return;
    }
    const oldest = oldestUnanswered();
    const released = repairs.filter((repair) => repair.through < oldest);
    if (released.length === 0) {
      return;
    }
    repairs = repairs.filter((repair) => repair.through >= oldest);
    for (const repair of released) {
      releaseDeleted(doc, repair.update);
    }
    send(Y.mergeUpdates(released.map((repair) => repair.update)));
  };

  const onUpdate = (
    update: Uint8Array,
    origin: unknown,
    _doc: Y.Doc,
    transaction: Y.Transaction
  ) => {
    switch (handlingOf(origin, transaction)) {
      case "ignored":
        return;
      case "repair":
        repairs.push({ through: nextOrdinal, update });
        return;
      case "held":
        nextOrdinal += 1;
        derived.push({ ordinal: nextOrdinal, update });
        return;
      case "recorded":
        for (const held of derived) {
          record(held.update, held.ordinal, false);
        }
        derived = [];
        nextOrdinal += 1;
        record(update, nextOrdinal, origin !== CARRIED);
    }
  };
  doc.on("update", onUpdate);
  const onAfterTransaction = (transaction: Y.Transaction) => {
    const handling = handlingOf(transaction.origin, transaction);
    keeping = handling === "held" || handling === "recorded" || handling === "repair";
    repairing = handling === "repair";
  };
  const onAfterCleanup = () => {
    keeping = false;
  };
  const onAfterAll = () => {
    repairing = false;
  };
  doc.on("afterTransaction", onAfterTransaction);
  doc.on("afterTransactionCleanup", onAfterCleanup);
  doc.on("afterAllTransactions", onAfterAll);

  const dropRestored = async (edits: PendingEdits, rows: readonly RestoredRow[]): Promise<void> => {
    for (const row of rows) {
      releaseDeleted(doc, row.sent);
    }
    await edits.drop(rows.map((row) => row.key));
    await report();
  };

  const clearUpdate = async (frame: SentFrame & { kind: "update" }): Promise<void> => {
    const edits = await ready;
    const held = derived.findIndex((entry) => sameBytes(entry.update, frame.update));
    if (held !== -1) {
      const [entry] = derived.splice(held, 1);
      if (entry !== undefined) {
        releaseDeleted(doc, entry.update);
      }
      return;
    }
    const restoredIndex = restoredRows.findIndex((row) => sameBytes(row.sent, frame.update));
    if (restoredIndex !== -1) {
      const [row] = restoredRows.splice(restoredIndex, 1);
      if (row !== undefined) {
        await dropRestored(edits, [row]);
      }
      return;
    }
    const index = recorded.findIndex((entry) => sameBytes(entry.update, frame.update));
    if (index === -1) {
      console.error("The document server acknowledged an update this browser did not store.");
      return;
    }
    const [entry] = recorded.splice(index, 1);
    if (entry === undefined) {
      return;
    }
    releaseDeleted(doc, entry.update);
    if (!destroyed && entry.userEdit) onUserEditSaved?.();
    await entry.written;
    if (entry.stored !== true || entry.seq === undefined) {
      await report();
      return;
    }
    await edits.clear(entry.seq);
    persistedSeqByOrdinal.delete(entry.ordinal);
    await report();
  };

  const clearThrough = async (through: number): Promise<void> => {
    const edits = await ready;
    if (through === 0) {
      return;
    }
    for (const entry of derived) {
      if (entry.ordinal <= through) {
        releaseDeleted(doc, entry.update);
      }
    }
    derived = derived.filter((entry) => entry.ordinal > through);
    const coveredRows = restoredRows.filter((row) => row.ordinal <= through);
    restoredRows = restoredRows.filter((row) => row.ordinal > through);
    const covered = recorded.filter((entry) => entry.ordinal <= through);
    recorded = recorded.filter((entry) => entry.ordinal > through);
    for (const entry of covered) {
      releaseDeleted(doc, entry.update);
    }
    if (!destroyed && covered.some((entry) => entry.userEdit)) onUserEditSaved?.();
    if (coveredRows.length > 0) {
      await dropRestored(edits, coveredRows);
    }
    await Promise.all(covered.map((entry) => entry.written));

    let seq = 0;
    let uncovered = Number.POSITIVE_INFINITY;
    const acknowledged: number[] = [];
    for (const [ordinal, persistedSeq] of persistedSeqByOrdinal) {
      if (ordinal <= through) {
        seq = Math.max(seq, persistedSeq);
        acknowledged.push(ordinal);
      } else {
        uncovered = Math.min(uncovered, persistedSeq);
      }
    }
    if (seq > 0) {
      const range = Math.min(seq, uncovered - 1);
      if (range > 0) {
        await edits.clearThrough(range);
      }
      for (const ordinal of acknowledged) {
        const own = persistedSeqByOrdinal.get(ordinal);
        if (own !== undefined && own > range) {
          await edits.clear(own);
        }
      }
      for (const ordinal of acknowledged) {
        persistedSeqByOrdinal.delete(ordinal);
      }
    }
    await report();
  };

  void report();

  const admit = async (): Promise<void> => {
    const admittedReadOnly = readOnly;
    syncedReadOnly = admittedReadOnly;
    const edits = await ready;
    edits.refresh();
    if (destroyed || refusing) {
      return;
    }
    if (admittedReadOnly) {
      await report();
      return;
    }
    try {
      const held = documentClients(doc);
      if (!readOnly) {
        for (const update of takeRecoveriesInMemory(artifactId, deleteCount, writer.login)) {
          if (ofAnotherHistory(held, update)) {
            setAsideInMemory(artifactId, update, deleteCount, writer);
            continue;
          }
          Y.applyUpdate(doc, update, CARRIED);
        }
      }
      const rows = await edits.restoreRows();
      if (readOnly) {
        syncedReadOnly = undefined;
        await report();
        return;
      }
      const inMemory = new Set(parkedInMemory(artifactId).map(keyText));
      const setAside = rows.filter((row) => inMemory.has(keyText(row.key)));
      if (setAside.length > 0) {
        await edits.park(setAside.map((row) => row.key)).catch((error: unknown) => {
          console.error("Could not park a stored copy of a document edit kept in memory", error);
        });
      }
      const candidates = foreignRows(rows.filter((row) => !inMemory.has(keyText(row.key))));
      const adopted =
        candidates.length === 0 ? [] : await edits.adopt(candidates.map((row) => row.key));
      const setApart = candidates.some((row) => row.kind === "recovery")
        ? await edits.setApart()
        : [];
      if (readOnly) {
        syncedReadOnly = undefined;
        await report();
        return;
      }
      const restored = foreignRows(
        candidates.flatMap((row, index) => {
          const key = adopted[index];
          return key === undefined ? [] : [{ ...row, key }];
        })
      );
      if (destroyed || refusing || restored.length === 0) {
        await report();
        return;
      }
      const pause = typeof window === "undefined" ? undefined : window.__dispatchReplayPause;
      const parked: RestoredEdit[] = [];
      restoring = true;
      try {
        for (const row of restored) {
          if (row.kind !== "recovery") {
            continue;
          }
          const update = ofAnotherHistory(held, row.update)
            ? undefined
            : withoutSetApart(doc, row, setApart, restored);
          if (update === undefined) {
            parked.push(row);
            continue;
          }
          nextOrdinal += 1;
          const restoredRow: RestoredRow = {
            key: row.key,
            ordinal: nextOrdinal,
            recovery: true,
            stored: update,
            sent: update,
          };
          restoredRows.push(restoredRow);
          let diff: Uint8Array | undefined;
          const capture = (emitted: Uint8Array, origin: unknown) => {
            if (origin === RECOVERY) {
              diff = emitted;
            }
          };
          doc.on("update", capture);
          try {
            Y.applyUpdate(doc, update, RECOVERY);
          } finally {
            doc.off("update", capture);
          }
          restoredRow.sent = diff ?? update;
          if (diff === undefined) {
            send(update);
          }
        }
        let deletesALink = false;
        const watchedScratch = (): Y.Doc => {
          const copy = scratchOf(doc);
          copy.on("afterTransaction", (transaction: Y.Transaction) => {
            Y.iterateDeletedStructs(transaction, transaction.deleteSet, (item) => {
              deletesALink ||= item instanceof Y.Item && item.parentSub === "link";
            });
          });
          return copy;
        };
        let scratch = watchedScratch();
        let ordinary = 0;
        let applied = 0;
        for (const row of restored) {
          if (row.kind === "recovery") {
            continue;
          }
          if (pause !== undefined && ordinary > 0) {
            await pause(applied);
            if (destroyed || readOnly) break;
            scratch = watchedScratch();
          }
          ordinary += 1;
          deletesALink = false;
          if (
            addsParking(scratch, row.update) ||
            (deletesALink && tookALink(countPictures(doc), countPictures(scratch)))
          ) {
            parked.push(row);
            scratch = watchedScratch();
            continue;
          }
          nextOrdinal += 1;
          restoredRows.push({
            key: row.key,
            ordinal: nextOrdinal,
            recovery: false,
            stored: row.update,
            sent: row.update,
          });
          Y.applyUpdate(doc, row.update, remoteOrigin);
          send(row.update);
          applied += 1;
        }
      } finally {
        restoring = false;
      }
      if (parked.length > 0 && !destroyed) {
        await parkOrKeepInTab(
          edits,
          parked,
          "Could not keep apart document edits that no longer fit"
        );
      }
      await report();
    } catch (error) {
      console.error("Could not restore the browser's pending document edits", error);
      await report();
    }
  };

  const parkOrKeepInTab = async (
    edits: PendingEdits,
    rows: Parameters<typeof keepInMemory>[1],
    message: string
  ): Promise<void> => {
    try {
      await edits.park(rows.map((row) => row.key));
    } catch (error) {
      console.error(message, error);
      await keepInMemory(artifactId, rows, deleteCount, writer);
    }
  };

  const forgetRefused = async (
    dropped: (entry: RecordedUpdate) => boolean,
    droppedHeld: ReadonlySet<(typeof derived)[number]>,
    gone: ReadonlySet<string>
  ): Promise<void> => {
    for (const entry of recorded) {
      if (dropped(entry)) {
        persistedSeqByOrdinal.delete(entry.ordinal);
      }
    }
    recorded = recorded.filter((entry) => !dropped(entry));
    derived = derived.filter((entry) => !droppedHeld.has(entry));
    restoredRows = restoredRows.filter((row) => !gone.has(keyText(row.key)));
    sent = [];
    lastRefused = undefined;
    seed = undefined;
    await report();
  };

  const refusedUnread = async (named: ReadonlyMap<number, number>): Promise<RefusalOutcome> => {
    const restoredOrdinary = restoredRows.filter((row) => !row.recovery);
    const held = derived;
    const { recovery, recoveryDrops, recoveryParks, tainted } = planRefusal(
      doc,
      named,
      repairs,
      [
        ...restoredOrdinary.map((row) => row.sent),
        ...recorded.map((entry) => entry.update),
        ...held.map((entry) => entry.update),
      ],
      restoredRows
    );
    const droppedRestored = restoredOrdinary.filter((_, index) => tainted[index]);
    const droppedRecorded = new Set(
      recorded.filter((_, index) => tainted[restoredOrdinary.length + index])
    );
    const droppedHeld = new Set(
      held.filter((_, index) => tainted[restoredOrdinary.length + recorded.length + index])
    );
    const keptEdits = [
      ...droppedRestored.map((row) => ({ key: row.key, update: row.sent })),
      ...[...droppedRecorded].flatMap((entry) =>
        entry.seq === undefined
          ? []
          : [
              {
                key: newFormKey(artifactId, doc.clientID, entry.seq),
                unwritten: entry.stored === false,
                update: entry.update,
              },
            ]
      ),
    ];
    const kept = [
      ...keptEdits,
      ...recoveryParks.map((row) => ({
        key: row.key,
        kind: "recovery" as const,
        update: row.stored,
      })),
    ];
    if (kept.length > 0) {
      await keepInMemory(artifactId, kept, deleteCount, writer);
    }
    const gone = new Set(
      [...droppedRestored, ...recoveryParks, ...recoveryDrops].map((row) => keyText(row.key))
    );
    if (
      recoveryParks.length > 0 ||
      recoveryDrops.length > 0 ||
      restoredRows.some((row) => !gone.has(keyText(row.key))) ||
      recorded.some((entry) => !droppedRecorded.has(entry))
    ) {
      keepRecoveryInMemory(artifactId, recovery, deleteCount, writer);
    }
    await forgetRefused((entry) => droppedRecorded.has(entry), droppedHeld, gone);
    const dropped = droppedRestored.length + droppedRecorded.size + recoveryParks.length;
    return {
      changed: dropped > 0 || droppedHeld.size > 0 || recoveryDrops.length > 0,
      dropped,
      kept: kept.length,
      keptInTab: kept.length,
    };
  };

  return {
    socketOpened() {
      if (!destroyed) {
        sent = [];
        seed = undefined;
        lastRefused = undefined;
      }
    },
    frameWritten(frame) {
      if (destroyed) {
        return;
      }
      try {
        const decoder = createDecoder(frame);
        readField(decoder);
        if (readVarUint(decoder) !== MessageType.Sync) {
          return;
        }
        switch (readVarUint(decoder)) {
          case messageYjsSyncStep2:
            readField(decoder);
            sent.push({ kind: "step2", through: nextOrdinal });
            break;
          case messageYjsUpdate:
            sent.push({ kind: "update", update: readField(decoder) });
            break;
        }
      } catch (error) {
        console.error("Could not parse an outgoing document sync frame", error);
      }
    },
    filterOutgoing(frame) {
      if (!repairing && repairs.length === 0) {
        return frame;
      }
      try {
        const decoder = createDecoder(frame);
        readField(decoder);
        if (readVarUint(decoder) !== MessageType.Sync) {
          return frame;
        }
        const kind = readVarUint(decoder);
        const payloadAt = decoder.pos;
        const update = readField(decoder);
        if (kind === messageYjsUpdate) {
          return repairing || repairs.some((repair) => sameBytes(repair.update, update))
            ? undefined
            : frame;
        }
        if (kind !== messageYjsSyncStep2 || repairs.length === 0) {
          return frame;
        }
        const encoder = createEncoder();
        writeUint8Array(encoder, frame.subarray(0, payloadAt));
        writeVarUint8Array(encoder, withoutRepairs(doc, update, repairs));
        writeUint8Array(encoder, frame.subarray(decoder.pos));
        return toUint8Array(encoder);
      } catch (error) {
        console.error("Could not parse an outgoing document sync frame", error);
        return frame;
      }
    },
    async frameReceived(frame) {
      if (destroyed) {
        return;
      }
      let applied: boolean;
      try {
        const decoder = createDecoder(frame);
        readField(decoder);
        if (readVarUint(decoder) !== MessageType.SyncStatus) {
          return;
        }
        applied = readVarUint(decoder) === 1;
      } catch (error) {
        console.error("Could not parse a document SyncStatus frame", error);
        return;
      }
      const entry = sent.shift();
      if (entry === undefined) {
        console.error("The document server acknowledged a frame this browser did not send.");
        return;
      }
      if (!applied) {
        lastRefused =
          entry.kind === "update"
            ? restoredRows.find((row) => sameBytes(row.sent, entry.update))
            : undefined;
        await Promise.all(recorded.map((record) => record.written));
        return;
      }
      if (entry.kind === "step2" && readOnly) {
        return;
      }
      try {
        if (entry.kind === "update") {
          await clearUpdate(entry);
        } else {
          await clearThrough(entry.through);
        }
      } catch (error) {
        console.error("Could not clear an acknowledged pending document edit", error);
      }
      releaseRepairs();
    },
    authenticated(nextReadOnly) {
      readOnly = nextReadOnly;
    },
    async synced() {
      if (readOnly !== syncedReadOnly) {
        await admit();
      }
    },
    async saved() {
      let through: number;
      do {
        through = nextOrdinal;
        await Promise.all(recorded.map((entry) => entry.written));
      } while (through !== nextOrdinal);
      return {
        unsaved: unsavedEntries(
          doc.clientID,
          recorded.filter((entry) => entry.durable === false)
        ),
      };
    },
    unconfirmed() {
      const first = recorded.findIndex((entry) => entry.durable !== true);
      return first === -1 ? [] : recorded.slice(first).map(({ at, update }) => ({ at, update }));
    },
    awaitsAnswer() {
      return !readOnly && sent.length > 0 && holdsUnanswered();
    },
    mayCollect() {
      return !keeping && !restoring;
    },
    refusalSeen(next) {
      if (!destroyed) {
        seed = next === undefined ? undefined : new Map(next);
      }
    },
    async refused() {
      refusing = true;
      const named = seed;
      if (destroyed || named === undefined) {
        return NOTHING_DROPPED;
      }
      try {
        const edits = await ready;
        await Promise.all(recorded.map((entry) => entry.written));
        const read = await Promise.all([edits.restoreRows(), edits.setApart()]).catch(
          (error: unknown) => {
            console.error("Could not read the browser's stored document edits", error);
            return undefined;
          }
        );
        if (destroyed) {
          return NOTHING_DROPPED;
        }
        if (read === undefined) {
          return await refusedUnread(named);
        }
        const [rows, setApart] = read;
        const stored = rows.filter((row) => row.kind !== "recovery");
        const storedSeqs = new Set(
          stored.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        const unstored = recorded.filter(
          (entry) => entry.stored !== true || entry.seq === undefined || !storedSeqs.has(entry.seq)
        );
        const held = derived;
        const storedKeys = new Set(stored.map((row) => keyText(row.key)));
        const takenElsewhere = restoredRows.filter(
          (row) => !row.recovery && !storedKeys.has(keyText(row.key))
        );
        const { recovery, recoveryDrops, recoveryParks, tainted } = planRefusal(
          doc,
          named,
          repairs,
          [
            ...stored.map((row) => row.update),
            ...unstored.map((entry) => entry.update),
            ...held.map((entry) => entry.update),
            ...takenElsewhere.map((row) => row.sent),
          ],
          restoredRows
        );
        const droppedUnstored = new Set(
          unstored.filter((_, index) => tainted[stored.length + index])
        );
        const droppedHeld = new Set(
          held.filter((_, index) => tainted[stored.length + unstored.length + index])
        );
        const droppedElsewhere = takenElsewhere
          .filter((_, index) => tainted[stored.length + unstored.length + held.length + index])
          .map((row) => ({ key: row.key, update: row.sent }));
        const elsewhere = [
          ...droppedElsewhere,
          ...[...droppedUnstored].flatMap((entry) =>
            entry.stored === true && entry.seq !== undefined
              ? [{ key: newFormKey(artifactId, doc.clientID, entry.seq), update: entry.update }]
              : []
          ),
        ];
        const setApartKeys = new Set(setApart.map((row) => keyText(row.key)));
        const takenOut = elsewhere.filter((row) => !setApartKeys.has(keyText(row.key)));
        const heldHere = new Set(restoredRows.map((row) => keyText(row.key)));
        const appliedAgain = stored.filter(
          (row, index) =>
            tainted[index] &&
            row.key[1] !== doc.clientID &&
            !heldHere.has(keyText(row.key)) &&
            takenOut.some(({ update }) => sameBytes(update, row.update))
        );
        const parkedRows = stored.filter(
          (row, index) => tainted[index] && !appliedAgain.includes(row)
        );
        const park = [...parkedRows.map((row) => row.key), ...recoveryParks.map((row) => row.key)];
        const unwritten = [...droppedUnstored].flatMap((entry) =>
          entry.stored === false && entry.seq !== undefined
            ? [
                {
                  key: newFormKey(artifactId, doc.clientID, entry.seq),
                  unwritten: true,
                  update: entry.update,
                },
              ]
            : []
        );
        let replaced = true;
        try {
          await edits.replace({
            add: [{ kind: "recovery", update: recovery }],
            drop: recoveryDrops.map((row) => row.key),
            park,
          });
        } catch (error) {
          replaced = false;
          console.error("Could not keep the browser's refused document edits apart", error);
        }
        if (unwritten.length > 0) {
          await keepInMemory(artifactId, unwritten, deleteCount, writer);
        }
        if (!replaced) {
          const keptRows = [
            ...parkedRows.map((row) => ({ key: row.key, update: row.update })),
            ...recoveryParks.map((row) => ({
              key: row.key,
              kind: "recovery" as const,
              update: row.stored,
            })),
          ];
          if (keptRows.length > 0) {
            await keepInMemory(artifactId, keptRows, deleteCount, writer);
          }
          if (
            recoveryParks.length > 0 ||
            recoveryDrops.length > 0 ||
            unstored.some(
              (entry, index) => entry.stored === false && !tainted[stored.length + index]
            )
          ) {
            keepRecoveryInMemory(artifactId, recovery, deleteCount, writer);
          }
        }
        const gone = new Set(
          [...park, ...[...droppedElsewhere, ...recoveryDrops].map((row) => row.key)].map(keyText)
        );
        const parkedSeqs = new Set(
          parkedRows.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        await forgetRefused(
          (entry) =>
            droppedUnstored.has(entry) || (entry.seq !== undefined && parkedSeqs.has(entry.seq)),
          droppedHeld,
          gone
        );
        return {
          changed: gone.size > 0 || droppedUnstored.size > 0 || droppedHeld.size > 0,
          dropped: park.length + droppedUnstored.size + droppedElsewhere.length,
          kept:
            park.length +
            unwritten.length +
            elsewhere.length -
            takenOut.length +
            appliedAgain.length,
          keptInTab: unwritten.length + (durable && replaced ? 0 : park.length),
        };
      } catch (error) {
        console.error("Could not keep the browser's refused document edits apart", error);
        return NOTHING_DROPPED;
      }
    },
    async rebuilt() {
      const row = lastRefused;
      lastRefused = undefined;
      if (row === undefined) {
        return;
      }
      restoredRows = restoredRows.filter((restored) => restored !== row);
      repairs = repairs.filter((repair) => repair.through < row.ordinal);
      await parkOrKeepInTab(
        await ready,
        [
          {
            key: row.key,
            update: row.stored,
            ...(row.recovery ? { kind: "recovery" as const } : {}),
          },
        ],
        "Could not keep apart a document edit saved before a rebuild"
      );
      await report();
    },
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      derived = [];
      repairs = [];
      repairing = false;
      doc.off("update", onUpdate);
      doc.off("afterTransaction", onAfterTransaction);
      doc.off("afterTransactionCleanup", onAfterCleanup);
      doc.off("afterAllTransactions", onAfterAll);
      void ready.then((edits) => edits.close());
    },
  };
}
