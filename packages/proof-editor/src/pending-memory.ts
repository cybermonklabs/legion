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
  type PendingMove,
  type PendingRow,
  type PendingRowKind,
  PROTECTED_FORM,
  type RecordOptions,
  type RowWriter,
  restorable,
  restored,
  rowParks,
  sameKey,
  visibleTo,
} from "./pending-rows";
import type { UnloadRow } from "./unload-fallback";

export interface KeptCopy {
  storage: Storage;
  key: string;
}

interface MemoryRow extends PendingRow {
  copy?: KeptCopy;
  unwritten?: true;
}

const memoryRows = new Map<string, MemoryRow[]>();

const copiesOfStored = new Set<string>();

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
      console.error("Could not remove a kept document edit from localStorage", error);
    }
  }
  memoryRows.set(artifactId, left);
}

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
  const form = row.protected === true ? PROTECTED_FORM : NEW_FORM;
  rows.push({
    ...newRow(
      [form + row.artifactId, row.clientId, seq + 1],
      row.update,
      undefined,
      row.deletes,
      writer,
      row.at,
      {
        move: row.move,
        undo:
          row.undo === undefined
            ? undefined
            : { revision: row.undo.revision, scope: row.undo.scope },
      }
    ),
    copy,
  });
  memoryRows.set(row.artifactId, rows);
  announce(row.artifactId, undefined, Promise.resolve());
}

export function keepInMemory(
  artifactId: string,
  rows: readonly {
    key: PendingKey;
    update: Uint8Array;
    kind?: PendingRowKind;
    unwritten?: boolean;
    move?: PendingMove | undefined;
  }[],
  deleteCount: number | undefined,
  writer: RowWriter
): Promise<void> {
  const kept = memoryRows.get(artifactId) ?? [];
  const held = new Set(kept.map((row) => editText([row.artifactId, row.clientId, row.seq])));
  for (const { key, update, kind, unwritten, move } of rows) {
    if (held.has(editText(key))) {
      continue;
    }
    held.add(editText(key));
    copiesOfStored.add(editText(key));
    kept.push({
      ...newRow(key, update, kind, deleteCount, writer, undefined, { move }),
      parked: true,
      ...(unwritten === true ? { unwritten } : {}),
    });
  }
  memoryRows.set(artifactId, kept);
  const done = Promise.resolve();
  announce(artifactId, undefined, done);
  return done;
}

export function setAsideInMemory(
  artifactId: string,
  update: Uint8Array,
  deleteCount: number | undefined,
  writer: RowWriter
): void {
  const [clientId = 0] = crypto.getRandomValues(new Uint32Array(1));
  const rows = memoryRows.get(artifactId) ?? [];
  rows.push({
    ...newRow(newFormKey(artifactId, clientId, 1), update, "recovery", deleteCount, writer),
    parked: true,
  });
  memoryRows.set(artifactId, rows);
  announce(artifactId, undefined, Promise.resolve());
}

export function parkedInMemory(artifactId: string): PendingKey[] {
  return (memoryRows.get(artifactId) ?? [])
    .filter(rowParks)
    .map((row) => [row.artifactId, row.clientId, row.seq]);
}

interface RecoveryInMemory {
  update: Uint8Array;
  deletes: number | undefined;
  login: string | undefined;
}

const recoveriesInMemory = new Map<string, RecoveryInMemory[]>();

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
  const append = (
    update: Uint8Array,
    kind?: PendingRowKind,
    at?: number,
    options: RecordOptions = {}
  ): { seq: number; storedId: string } => {
    seq += 1;
    const { move, undo } = options;
    const storedId =
      (options.protect === true || move !== undefined || undo !== undefined
        ? PROTECTED_FORM
        : NEW_FORM) + artifactId;
    rowsOf().push(
      newRow([storedId, clientId, seq], update, kind, deleteCount, writer, at, {
        move,
        undo:
          undo === undefined ? undefined : { revision: undo.frozen.revision, scope: undo.scope },
      })
    );
    return { seq, storedId };
  };
  const own = (row: PendingRow): boolean =>
    documentOf(row.artifactId) === artifactId &&
    row.artifactId !== artifactId &&
    row.clientId === clientId;
  const changedElsewhere = new Set<() => void>();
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
    record(update, at, options) {
      const recorded = append(update, undefined, at, options);
      return {
        seq: recorded.seq,
        storedId: recorded.storedId,
        written: changed().then(() => recorded.seq),
      };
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
      for (const { kind, update, protect } of add) {
        append(update, kind, undefined, { protect });
      }
      return changed();
    },
    park(keys) {
      parkIn(keys);
      return changed();
    },
    async adopt(keys) {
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

export function memoryDocumentRows(artifactId: string): PendingRow[] {
  return [...(memoryRows.get(artifactId) ?? [])].sort(
    (left, right) => left.clientId - right.clientId || left.seq - right.seq
  );
}

export function everyMemoryRow(): PendingRow[] {
  return [...memoryRows.keys()].flatMap(memoryDocumentRows);
}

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

export function onlyInTab(edit: string): boolean {
  const [artifactId = "", client, at] = edit.split("\u0000");
  const clientId = Number(client);
  const seq = Number(at);
  const row = memoryRows
    .get(artifactId)
    ?.find((held) => held.clientId === clientId && held.seq === seq);
  return (
    row !== undefined &&
    row.copy === undefined &&
    (row.unwritten === true || !copiesOfStored.has(edit))
  );
}

export function discardInMemory(
  documents: ReadonlySet<string>,
  named: ReadonlySet<string>,
  deleted: boolean
): void {
  if (!deleted && [...named].some((edit) => copiesOfStored.has(edit) && !onlyInTab(edit))) {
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
      announce(artifactId, undefined, Promise.resolve());
    }
  }
}

export function applyInMemory(
  keys: readonly PendingKey[],
  documents: ReadonlySet<string>,
  copyOf: (row: PendingRow, index: number) => PendingRow
): Map<string, PendingRow> {
  const editOf = (row: PendingRow): string => editText([row.artifactId, row.clientId, row.seq]);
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
    announce(artifactId, undefined, Promise.resolve());
  }
}
