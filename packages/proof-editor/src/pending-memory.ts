/**
 * The rows of unsent document edits this tab keeps in memory, per document, for as long as it
 * lives (`./pending-rows.ts` holds their shape): every row of a browser that cannot open IndexedDB
 * (`memoryPendingEdits`), each edit a going page kept in `localStorage` that the next load holds
 * here for such a browser, whose key goes as its row does (`keepUnloadRowInMemory`), and each row
 * of refused content that a refusal could not park in IndexedDB, which parks here
 * (`keepInMemory`). It keeps apart, too, a recovery update that no store took, for the document's
 * next writable admission in this tab (`keepRecoveryInMemory`). IndexedDB's store
 * (`./pending-edits.ts`) reads these rows beside its own (`withMemoryRows`), and the person's
 * Discard and Apply change them through `discardInMemory`, `applyInMemory` and
 * `dropAppliedCopies`.
 */

import { announce, type Follower, listen } from "./pending-notices";
import {
  documentOf,
  editText,
  keptUnsent,
  NEW_FORM,
  newFormKey,
  newRow,
  type PendingEdits,
  type PendingKey,
  type PendingRow,
  type PendingRowKind,
  type RowWriter,
  restorable,
  restored,
  rowParks,
  sameKey,
  visibleTo,
} from "./pending-rows";
import type { UnloadRow } from "./unload-fallback";

/** Where a going page kept a row this tab holds in memory (`./unload-fallback.ts`): its key in
 *  `storage`, which goes as the row does. */
export interface KeptCopy {
  storage: Storage;
  key: string;
}

/** A row this tab keeps in memory, with the copy a going page kept of it where it has one. */
interface MemoryRow extends PendingRow {
  copy?: KeptCopy;
}

/** The rows this tab keeps in memory, by artifact, for as long as it lives: what a page with no
 * IndexedDB keeps through a teardown and the admission after it, and the rows of refused content a
 * refusal could not park in IndexedDB (`keepInMemory`). A reload loses them, as it loses every
 * unsent edit of a page with no IndexedDB; what a going page kept of them in `localStorage` the
 * next load holds here again (`keepUnloadRowInMemory`). */
const memoryRows = new Map<string, MemoryRow[]>();

/** The edits (`editText`) of the rows a refusal kept in memory that IndexedDB may hold too
 *  (`keepInMemory`): such a copy is what keeps the next admission of this tab from sending the
 *  stored row, so the person's Discard and Apply remove it only once IndexedDB has. */
const copiesOfStored = new Set<string>();

/** Removes from this tab's memory each row of document `artifactId` that `goes` names - the
 *  server answered 1 to a frame that carried it, or the person discarded it - and the copy a
 *  going page kept of each in `localStorage`, which goes with it. */
function forgetMemoryRows(artifactId: string, goes: (row: MemoryRow) => boolean): void {
  const rows = memoryRows.get(artifactId);
  if (rows === undefined) return;
  const left: MemoryRow[] = [];
  for (const row of rows) {
    if (!goes(row)) {
      left.push(row);
      continue;
    }
    try {
      row.copy?.storage.removeItem(row.copy.key);
    } catch (error) {
      // The key stays, and the next load holds the row again: a send of it changes nothing.
      console.error("Could not remove a kept document edit from localStorage", error);
    }
  }
  memoryRows.set(artifactId, left);
}

/**
 * Holds `row`, an edit a going page kept under `copy`'s key, as a row of its document in this
 * tab's memory, for a browser with no IndexedDB, after the rows of its client this tab holds: a
 * writable admission of the document at the row's count restores and sends it as it does every
 * row kept in memory, and a row it cannot apply parks and is kept. The key goes only as the row
 * does, at the server's answer 1 to a frame that carried it or at the person's Discard. A key
 * this tab holds already is passed over.
 */
export function keepUnloadRowInMemory(row: UnloadRow, copy: KeptCopy): void {
  const rows = memoryRows.get(row.artifactId) ?? [];
  if (rows.some((held) => held.copy?.storage === copy.storage && held.copy.key === copy.key)) {
    return;
  }
  let seq = 0;
  for (const held of rows) {
    if (held.clientId === row.clientId) seq = Math.max(seq, held.seq);
  }
  const writer = { document: row.document, login: row.login };
  rows.push({
    ...newRow(
      newFormKey(row.artifactId, row.clientId, seq + 1),
      row.update,
      undefined,
      row.deletes,
      writer,
      row.at
    ),
    copy,
  });
  memoryRows.set(row.artifactId, rows);
  announce(row.artifactId, undefined, Promise.resolve());
}

/**
 * Keeps each of `rows`, under its key, in this tab's memory as a row of document `artifactId`
 * that parks: no page sends it, the person can read and discard it, and a reload loses it. An
 * edit this tab already keeps is left as it is. Each row names `deleteCount` and what `writer`
 * names, as `openPendingEdits` writes them, and each store of the document reads its rows again.
 * IndexedDB may hold the same edit, unparked: the writable admission of a page of this tab parks
 * that row and does not send it (`parkedInMemory`).
 */
export function keepInMemory(
  artifactId: string,
  rows: readonly { key: PendingKey; update: Uint8Array; kind?: PendingRowKind }[],
  deleteCount: number | undefined,
  writer: RowWriter
): Promise<void> {
  const kept = memoryRows.get(artifactId) ?? [];
  const held = new Set(kept.map((row) => editText([row.artifactId, row.clientId, row.seq])));
  for (const { key, update, kind } of rows) {
    if (held.has(editText(key))) {
      continue;
    }
    held.add(editText(key));
    copiesOfStored.add(editText(key));
    kept.push({ ...newRow(key, update, kind, deleteCount, writer), parked: true });
  }
  memoryRows.set(artifactId, kept);
  const done = Promise.resolve();
  announce(artifactId, undefined, done);
  return done;
}

/** The keys of document `artifactId`'s rows this tab keeps in memory as rows that park. */
export function parkedInMemory(artifactId: string): PendingKey[] {
  return (memoryRows.get(artifactId) ?? [])
    .filter(rowParks)
    .map((row) => [row.artifactId, row.clientId, row.seq]);
}

/** A recovery update no store took, kept until the document's next writable admission. */
interface RecoveryInMemory {
  update: Uint8Array;
  deletes: number | undefined;
  login: string | undefined;
}

/** The recovery updates this tab keeps in memory, by artifact (`keepRecoveryInMemory`). */
const recoveriesInMemory = new Map<string, RecoveryInMemory[]>();

/**
 * Keeps `update`, the document `artifactId` held when the server refused one of its updates, with
 * the refused content and what depends on it taken out, in this tab's memory: a refusal keeps it
 * where it holds an edit no store may hold, one whose write failed or one whose stored row the
 * store could not read. It is no row: no store restores it, no kept row lists it, and the next
 * writable admission of the document in this tab at `deleteCount` for `writer`'s login takes it
 * (`takeRecoveriesInMemory`). A reload loses it.
 */
export function keepRecoveryInMemory(
  artifactId: string,
  update: Uint8Array,
  deleteCount: number | undefined,
  writer: RowWriter
): void {
  const kept = recoveriesInMemory.get(artifactId) ?? [];
  kept.push({ deletes: deleteCount, login: writer.login, update });
  recoveriesInMemory.set(artifactId, kept);
}

/** Takes out of this tab's memory, and answers, the recovery updates of document `artifactId`
 *  kept at `deleteCount` that show to `login`, in the order they were kept. */
export function takeRecoveriesInMemory(
  artifactId: string,
  deleteCount: number | undefined,
  login: string | undefined
): Uint8Array[] {
  const kept = recoveriesInMemory.get(artifactId) ?? [];
  const taken = kept.filter(
    (recovery) =>
      recovery.deletes === deleteCount && (recovery.login === undefined || recovery.login === login)
  );
  recoveriesInMemory.set(
    artifactId,
    kept.filter((recovery) => !taken.includes(recovery))
  );
  return taken.map((recovery) => recovery.update);
}

/**
 * A store of the same rows in memory, for a browser that cannot open IndexedDB. It keeps the
 * order and the answers of an IndexedDB store, reads and writes its rows as `openPendingEdits`
 * does for `deleteCount` and `writer`, and each of its writes is done when it returns. Its rows
 * change elsewhere only by another store of this tab, an edit a going page kept that the next load
 * holds in memory (`keepUnloadRowInMemory`), a row a refusal keeps in memory (`keepInMemory`) or
 * the person's Discard or Apply, and it hears of those changes as an IndexedDB store does
 * (`announce`).
 */
export function memoryPendingEdits(
  artifactId: string,
  clientId: number,
  deleteCount?: number,
  writer: RowWriter = { document: undefined, login: undefined }
): PendingEdits {
  const rowsOf = (): MemoryRow[] => {
    let rows = memoryRows.get(artifactId);
    if (rows === undefined) {
      rows = [];
      memoryRows.set(artifactId, rows);
    }
    return rows;
  };
  const parkIn = (keys: readonly PendingKey[]): void => {
    memoryRows.set(
      artifactId,
      rowsOf().map((row) =>
        keys.some((key) => sameKey(row, key)) ? { ...row, parked: true } : row
      )
    );
  };
  const readable = (): PendingRow[] =>
    memoryDocumentRows(artifactId).filter((row) => visibleTo(row, writer.login));
  let seq = 0;
  for (const row of rowsOf()) {
    if (row.clientId === clientId) {
      seq = Math.max(seq, row.seq);
    }
  }
  const append = (update: Uint8Array, kind?: PendingRowKind, at?: number): number => {
    seq += 1;
    rowsOf().push(
      newRow(newFormKey(artifactId, clientId, seq), update, kind, deleteCount, writer, at)
    );
    return seq;
  };
  const own = (row: PendingRow): boolean =>
    row.artifactId === NEW_FORM + artifactId && row.clientId === clientId;
  const changedElsewhere = new Set<() => void>();
  // Its tally reads the rows each time, so it has no count to forget.
  const follower: Follower = {
    forget: () => {},
    notify: () => {
      for (const listener of changedElsewhere) listener();
    },
  };
  const stopListening = listen(artifactId, follower);
  const changed = (): Promise<void> => {
    const done = Promise.resolve();
    announce(artifactId, follower, done);
    return done;
  };
  return {
    record(update, at) {
      const recorded = append(update, undefined, at);
      // No key of a store in memory is another tab's to take, so the row holds the number it took.
      return { seq: recorded, written: changed().then(() => recorded) };
    },
    clear(at) {
      forgetMemoryRows(artifactId, (row) => own(row) && row.seq === at);
      return changed();
    },
    clearThrough(through) {
      forgetMemoryRows(artifactId, (row) => own(row) && row.seq <= through);
      return changed();
    },
    async restoreRows() {
      return readable()
        .filter((row) => restorable(row, deleteCount))
        .map(restored);
    },
    drop(keys) {
      forgetMemoryRows(artifactId, (row) => keys.some((key) => sameKey(row, key)));
      return changed();
    },
    replace({ add, park }) {
      parkIn(park);
      for (const { kind, update } of add) {
        append(update, kind);
      }
      return changed();
    },
    park(keys) {
      parkIn(keys);
      return changed();
    },
    async adopt(keys) {
      // Every row in memory that does not park is of the new form: the rows of the old form here
      // are rows a refusal keeps, which park.
      return keys.map((key) =>
        rowsOf().some((row) => sameKey(row, key) && !rowParks(row)) ? key : undefined
      );
    },
    async tally() {
      let count = 0;
      let kept = 0;
      let oldestAt: number | undefined;
      for (const row of readable()) {
        if (keptUnsent(row, deleteCount)) {
          kept += 1;
        } else {
          count += 1;
          oldestAt = Math.min(oldestAt ?? row.at, row.at);
        }
      }
      return { count, kept, oldestAt };
    },
    refresh() {},
    onChangedElsewhere(listener) {
      changedElsewhere.add(listener);
      return () => {
        changedElsewhere.delete(listener);
      };
    },
    close() {
      stopListening();
    },
  };
}

/** The rows this tab keeps in memory of document `artifactId`, in key order. */
export function memoryDocumentRows(artifactId: string): PendingRow[] {
  return [...(memoryRows.get(artifactId) ?? [])].sort(
    (left, right) => left.clientId - right.clientId || left.seq - right.seq
  );
}

/** Every row this tab keeps in memory, of every document, each document's in key order. */
export function everyMemoryRow(): PendingRow[] {
  return [...memoryRows.keys()].flatMap(memoryDocumentRows);
}

/** `stored`, the rows IndexedDB holds, each marked parked where this tab keeps its edit in memory
 *  as a row that parks, since no admission of this tab sends it, then each of `inMemory` whose
 *  edit no stored row holds, of those the rows that show to `login`: the person sees each edit
 *  once, as the stored row. A copy marks its stored row parked whatever login the copy names,
 *  since the admission of this tab sets that row aside for any login (`parkedInMemory`). */
export function withMemoryRows(
  stored: readonly PendingRow[],
  inMemory: readonly PendingRow[],
  login: string | undefined
): PendingRow[] {
  const editOf = (row: PendingRow): string => editText([row.artifactId, row.clientId, row.seq]);
  const unmatched = new Map(inMemory.map((row) => [editOf(row), row]));
  const merged = stored.map((row) => {
    const edit = editOf(row);
    const copy = unmatched.get(edit);
    if (copy === undefined) {
      return row;
    }
    unmatched.delete(edit);
    return rowParks(copy) && !rowParks(row) ? { ...row, parked: true as const } : row;
  });
  return [...merged, ...unmatched.values()].filter((row) => visibleTo(row, login));
}

/** The memory half of the person's Discard (`discardPendingEdits`), once IndexedDB's half has
 *  answered (`deleted`, whether it deleted the rows): removes from this tab's memory the row of
 *  each edit `named` holds (`editText`) in `documents`, with the copy a going page kept of it in
 *  `localStorage`. A copy a refusal kept of an edit IndexedDB may hold (`copiesOfStored`) is what
 *  keeps the next admission of this tab from sending the stored row, so where IndexedDB did not
 *  delete, a Discard that names one removes nothing and throws. */
export function discardInMemory(
  documents: ReadonlySet<string>,
  named: ReadonlySet<string>,
  deleted: boolean
): void {
  if (!deleted && [...named].some((edit) => copiesOfStored.has(edit))) {
    throw new Error("IndexedDB refused to open.");
  }
  for (const edit of named) {
    copiesOfStored.delete(edit);
  }
  for (const artifactId of documents) {
    const before = memoryRows.get(artifactId)?.length ?? 0;
    forgetMemoryRows(artifactId, (row) =>
      named.has(editText([row.artifactId, row.clientId, row.seq]))
    );
    if ((memoryRows.get(artifactId)?.length ?? 0) < before) {
      // A count read since the Discard was asked for holds the copies just dropped.
      announce(artifactId, undefined, Promise.resolve());
    }
  }
}

/**
 * The memory half of the person's Apply (`applyKeptRows`), made before IndexedDB's: each row this
 * tab keeps in memory under a key of `keys` in `documents` is replaced, in memory, by its new copy
 * (`copyOf`, given the key's place in `keys`), which takes the copy a going page kept of it in
 * `localStorage`. A copy a refusal kept of an edit IndexedDB may hold (`copiesOfStored`) is no row
 * of its own: it stays, and is answered by its edit (`editText`), so IndexedDB's half stores the
 * edit's new copy from it where IndexedDB holds no row of the edit, and drops it once that
 * transaction commits (`dropAppliedCopies`).
 */
export function applyInMemory(
  keys: readonly PendingKey[],
  documents: ReadonlySet<string>,
  copyOf: (row: PendingRow, index: number) => PendingRow
): Map<string, PendingRow> {
  const editOf = (row: PendingRow): string => editText([row.artifactId, row.clientId, row.seq]);
  // The copy a refusal kept in this tab's memory of each named edit, in either form.
  const refusalCopies = new Map<string, PendingRow>();
  for (const key of keys) {
    const edit = editText(key);
    const copy = copiesOfStored.has(edit)
      ? memoryRows.get(documentOf(key[0]))?.find((row) => editOf(row) === edit)
      : undefined;
    if (copy !== undefined) refusalCopies.set(edit, copy);
  }
  for (const artifactId of documents) {
    const rows = memoryRows.get(artifactId);
    if (rows === undefined) {
      continue;
    }
    const copies: MemoryRow[] = [];
    const moved = (row: MemoryRow): boolean =>
      !refusalCopies.has(editOf(row)) && keys.some((key) => sameKey(row, key));
    for (const [index, key] of keys.entries()) {
      const row = rows.find((held) => sameKey(held, key));
      if (row !== undefined && moved(row)) {
        copies.push({
          ...copyOf(row, index),
          ...(row.copy === undefined ? {} : { copy: row.copy }),
        });
      }
    }
    memoryRows.set(artifactId, [...rows.filter((row) => !moved(row)), ...copies]);
  }
  return refusalCopies;
}

/** Drops from this tab's memory each of `refusalCopies` (`applyInMemory`) of `documents`, once
 *  IndexedDB's half of the Apply has stored the new copy of its edit (`stored`). Where IndexedDB
 *  did not open, such a copy stays and the Apply rejects. */
export function dropAppliedCopies(
  refusalCopies: ReadonlyMap<string, PendingRow>,
  documents: ReadonlySet<string>,
  stored: boolean
): void {
  if (refusalCopies.size === 0) return;
  if (!stored) throw new Error("IndexedDB refused to open.");
  for (const edit of refusalCopies.keys()) copiesOfStored.delete(edit);
  for (const artifactId of documents) {
    forgetMemoryRows(
      artifactId,
      (row) => refusalCopies.get(editText([row.artifactId, row.clientId, row.seq])) === row
    );
    // A count read since the Apply was asked for holds the copies just dropped.
    announce(artifactId, undefined, Promise.resolve());
  }
}
