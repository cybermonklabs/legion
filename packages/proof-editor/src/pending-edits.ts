import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import { announce, type Follower, listen } from "./pending-notices";

/** This release's database, where it writes every row. */
const DATABASE = "dispatch-pending-edits";
/** The previous release's database, which this release reads and changes as that release does. */
const PREVIOUS_DATABASE = "dispatch-pending-edits";
const STORE = "edits";

const NEW_FORM = "\u0002";

export type PendingKey = [storedId: string, clientId: number, seq: number];

export function newFormKey(artifactId: string, clientId: number, seq: number): PendingKey {
  return [NEW_FORM + artifactId, clientId, seq];
}

export interface RowDocument {
  issue: string | null;
  slug: string;
  name: string;
}

export interface RowWriter {
  login: string | undefined;
  document: RowDocument | undefined;
}

export type PendingRowKind = "recovery";

interface PendingRow {
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  at: number;
  kind?: PendingRowKind;
  deletes?: number;
  login?: string;
  document?: RowDocument;
  parked?: true;
}

export interface RestoredEdit {
  key: PendingKey;
  update: Uint8Array;
  at: number;
  kind?: PendingRowKind;
}

interface NewPendingRow {
  update: Uint8Array;
  kind?: PendingRowKind;
}

export interface KeptRow {
  key: PendingKey;
  clientId: number;
  seq: number;
  update: Uint8Array;
  at: number;
  deletes: number | undefined;
  login: string | undefined;
  document: RowDocument | undefined;
  parked: boolean;
}

export interface PendingTally {
  count: number;
  kept: number;
  oldestAt: number | undefined;
}

export interface PendingEdits {
  record(update: Uint8Array): { seq: number; written: Promise<void> };
  clear(seq: number): Promise<void>;
  clearThrough(seq: number): Promise<void>;
  restoreRows(): Promise<readonly RestoredEdit[]>;
  drop(keys: readonly PendingKey[]): Promise<void>;
  replace(change: { park: readonly PendingKey[]; add: readonly NewPendingRow[] }): Promise<void>;
  park(keys: readonly PendingKey[]): Promise<void>;
  adopt(keys: readonly PendingKey[]): Promise<(PendingKey | undefined)[]>;
  tally(): Promise<PendingTally>;
  refresh(): void;
  onChangedElsewhere(listener: () => void): () => void;
  close(): void;
}

function documentRanges(artifactId: string): IDBKeyRange[] {
  return [NEW_FORM + artifactId, artifactId].map((storedId) =>
    IDBKeyRange.bound([storedId], [storedId, []])
  );
}

function visibleTo(row: PendingRow, login: string | undefined): boolean {
  return row.login === undefined || row.login === login;
}

export function rowParks(row: { parked?: boolean }): boolean {
  return row.parked === true;
}

export function rowBelowDeleteCount(
  row: { deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return deleteCount !== undefined && (row.deletes ?? 0) < deleteCount;
}

function keptUnsent(
  row: { parked?: boolean; deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return rowParks(row) || rowBelowDeleteCount(row, deleteCount);
}

function keptRow(row: PendingRow): KeptRow {
  return {
    at: row.at,
    clientId: row.clientId,
    deletes: row.deletes,
    document: row.document,
    key: [row.artifactId, row.clientId, row.seq],
    login: row.login,
    parked: row.parked === true,
    seq: row.seq,
    update: row.update,
  };
}

function restored(row: PendingRow): RestoredEdit {
  const edit: RestoredEdit = {
    at: row.at,
    key: [row.artifactId, row.clientId, row.seq],
    update: row.update,
  };
  if (row.kind !== undefined) {
    edit.kind = row.kind;
  }
  return edit;
}

function newRow(
  [artifactId, clientId, seq]: PendingKey,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deleteCount: number | undefined,
  writer: RowWriter
): PendingRow {
  return {
    artifactId,
    at: Date.now(),
    clientId,
    seq,
    update,
    ...(kind === undefined ? {} : { kind }),
    ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
    ...(writer.login === undefined ? {} : { login: writer.login }),
    ...(writer.document === undefined ? {} : { document: writer.document }),
  };
}

function eachStoredRow(
  store: IDBObjectStore,
  keys: readonly PendingKey[],
  each: (row: PendingRow, key: PendingKey, index: number) => void
): void {
  keys.forEach((key, index) => {
    const found = store.get(key);
    found.onsuccess = () => {
      const row = found.result as PendingRow | undefined;
      if (row !== undefined) {
        each(row, key, index);
      }
    };
  });
}

function moveToNewForm(store: IDBObjectStore, key: PendingKey, row: PendingRow): PendingKey {
  store.delete(key);
  store.add({ ...row, artifactId: NEW_FORM + row.artifactId });
  return newFormKey(row.artifactId, row.clientId, row.seq);
}

function parkRows(store: IDBObjectStore, keys: readonly PendingKey[]): void {
  eachStoredRow(store, keys, (row, key) => {
    if (row.artifactId.startsWith(NEW_FORM)) {
      store.put({ ...row, parked: true });
      return;
    }
    moveToNewForm(store, key, { ...row, parked: true });
  });
}

/** Asks `store` to delete the row of each edit `keys` names, in either form. In the previous
 *  release's database (`followsMoves`) a park moves a row of the old form to the new form, maybe
 *  after the key was read, so there an old-form key that holds no row deletes the new-form row of
 *  its edit; this release's database holds no row of the old form, and a key deletes its own row
 *  alone. */
function deleteEdits(
  store: IDBObjectStore,
  keys: readonly PendingKey[],
  followsMoves: boolean
): void {
  for (const key of keys) {
    const [storedId, clientId, seq] = key;
    if (followsMoves && !storedId.startsWith(NEW_FORM)) {
      const held = store.getKey(key);
      held.onsuccess = () => {
        if (held.result === undefined) {
          store.delete(newFormKey(storedId, clientId, seq));
        }
      };
    }
    store.delete(key);
  }
}

/** IndexedDB's order of two rows by their keys, `[storedId, clientId, seq]`: rows of one database
 *  and of the other read in one order, this build's form first, as `documentRanges` reads them. */
function inKeyOrder(left: PendingRow, right: PendingRow): number {
  if (left.artifactId !== right.artifactId) return left.artifactId < right.artifactId ? -1 : 1;
  return left.clientId - right.clientId || left.seq - right.seq;
}

async function readDocumentRows(database: IDBDatabase, artifactId: string): Promise<PendingRow[]> {
  const store = database.transaction(STORE, "readonly").objectStore(STORE);
  const forms = await Promise.all(
    documentRanges(artifactId).map((range) => settled(store.getAll(range)))
  );
  return forms.flat() as PendingRow[];
}

const REFUSED = "Edits typed in a document will not survive a reload: IndexedDB refused";

function openDatabase(name: string): Promise<IDBDatabase | undefined> {
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) {
    return Promise.resolve(undefined);
  }
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(name, 1);
  } catch (error) {
    console.error(REFUSED, error);
    return Promise.resolve(undefined);
  }
  const { promise, resolve } = Promise.withResolvers<IDBDatabase | undefined>();
  request.onupgradeneeded = () => {
    request.result.createObjectStore(STORE, { keyPath: ["artifactId", "clientId", "seq"] });
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => {
    console.error(REFUSED, request.error);
    resolve(undefined);
  };
  return promise;
}

async function withDatabases<T>(
  none: T,
  use: (databases: readonly IDBDatabase[], both: boolean) => Promise<T>
): Promise<T> {
  const opened = (
    await Promise.all([openDatabase(PREVIOUS_DATABASE), openDatabase(DATABASE)])
  ).filter((database) => database !== undefined);
  if (opened.length === 0) {
    return none;
  }
  try {
    return await use(opened, opened.length === 2);
  } finally {
    for (const database of opened) database.close();
  }
}

function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
}

export async function openPendingEdits(
  artifactId: string,
  clientId: number,
  deleteCount?: number,
  writer: RowWriter = { document: undefined, login: undefined }
): Promise<PendingEdits | undefined> {
  const database = await openDatabase(DATABASE);
  if (database === undefined) {
    return undefined;
  }
  const previous = await openDatabase(PREVIOUS_DATABASE);
  const storedId = NEW_FORM + artifactId;
  // A request that throws as it is made (a value IndexedDB cannot clone, say) aborts the whole
  // transaction, so the requests made before it are not committed without it. The transaction is
  // still created at the call, and a database that refuses it there (a connection the browser
  // closed) answers a rejected write, so `record` still answers the seq it took.
  const writeTo =
    (target: IDBDatabase | undefined) =>
    async (change: (store: IDBObjectStore) => void): Promise<void> => {
      if (target === undefined) {
        return;
      }
      const transaction = target.transaction(STORE, "readwrite");
      const done = committed(transaction);
      try {
        change(transaction.objectStore(STORE));
      } catch (error) {
        done.catch(() => {});
        transaction.abort();
        throw error;
      }
      return done;
    };
  const write = writeTo(database);
  const writePrevious = writeTo(previous);
  // A change of both databases, a transaction of each created at the call.
  const writeBoth = (change: (store: IDBObjectStore) => void): Promise<void> =>
    Promise.all([write(change), writePrevious(change)]).then(() => {});
  // Before this client's last seq is read, so it counts any row of this client the move stores.
  await storeMemoryRows(artifactId, writer.login, write);
  const last = await settled(
    database
      .transaction(STORE, "readonly")
      .objectStore(STORE)
      .openKeyCursor(
        IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, Number.MAX_VALUE]),
        "prev"
      )
  );
  let seq = last === null ? 0 : (last.primaryKey as PendingKey)[2];

  const nextRow = (update: Uint8Array, kind?: PendingRowKind): PendingRow => {
    seq += 1;
    return newRow([storedId, clientId, seq], update, kind, deleteCount, writer);
  };
  // Every row of the document in both databases, in key order, each database read in a
  // transaction created at the call.
  const documentRows = async (): Promise<PendingRow[]> => {
    const [earlier, own] = await Promise.all([
      previous === undefined ? [] : readDocumentRows(previous, artifactId),
      readDocumentRows(database, artifactId),
    ]);
    return [...earlier, ...own].sort(inKeyOrder);
  };
  const readable = async (): Promise<PendingRow[]> =>
    (await documentRows()).filter((row) => visibleTo(row, writer.login));

  let count: PendingCount | undefined;
  let reading: Promise<PendingCount> | undefined;
  let readStale = false;
  let sinceRead: ((counted: PendingCount) => void)[] | undefined;
  let lowestOwn = 1;
  const changedElsewhere = new Set<() => void>();
  const forget = (): void => {
    count = undefined;
    lowestOwn = 1;
    if (reading !== undefined) readStale = true;
  };
  const change = (apply: (counted: PendingCount) => void): void => {
    if (count !== undefined) apply(count);
    else sinceRead?.push(apply);
  };
  const follower: Follower = {
    forget,
    notify: () => {
      for (const listener of changedElsewhere) listener();
    },
  };
  const stopListening = listen(artifactId, follower);
  const written = (done: Promise<void>): Promise<void> => {
    announce(artifactId, follower, done);
    return done.catch((error: unknown) => {
      forget();
      throw error;
    });
  };
  const read = (): Promise<PendingCount> => {
    reading ??= (async () => {
      for (;;) {
        readStale = false;
        sinceRead = [];
        const rows = documentRows();
        const keptInMemory = memoryDocumentRows(artifactId).filter((row) =>
          keptUnsent(row, deleteCount)
        );
        const stored = await rows;
        const fresh = new PendingCount();
        for (const row of withMemoryRows(stored, keptInMemory, writer.login)) {
          fresh.add(keyText([row.artifactId, row.clientId, row.seq]), {
            at: row.at,
            kept: keptUnsent(row, deleteCount),
          });
        }
        const heldOldForm = stored.some((row) => !row.artifactId.startsWith(NEW_FORM));
        for (const apply of sinceRead) apply(fresh);
        sinceRead = undefined;
        if (!readStale) {
          if (!heldOldForm) count = fresh;
          return fresh;
        }
      }
    })().finally(() => {
      reading = undefined;
    });
    return reading;
  };

  return {
    record(update) {
      const row = nextRow(update);
      const key = keyText([storedId, clientId, row.seq]);
      change((counted) => counted.add(key, { at: row.at, kept: keptUnsent(row, deleteCount) }));
      return { seq: row.seq, written: written(write((store) => store.add(row))) };
    },
    clear(at) {
      change((counted) => counted.remove(keyText([storedId, clientId, at])));
      return written(write((store) => store.delete([storedId, clientId, at])));
    },
    clearThrough(through) {
      const from = lowestOwn;
      lowestOwn = Math.max(lowestOwn, through + 1);
      change((counted) => {
        for (let at = from; at <= through; at += 1) {
          counted.remove(keyText([storedId, clientId, at]));
        }
      });
      return written(
        write((store) =>
          store.delete(IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, through]))
        )
      );
    },
    async restoreRows() {
      return (await readable())
        .filter(
          (row) =>
            !keptUnsent(row, deleteCount) &&
            (deleteCount === undefined || (row.deletes ?? 0) === deleteCount)
        )
        .map(restored);
    },
    drop(keys) {
      forget();
      return written(
        writeBoth((store) => {
          for (const key of keys) {
            store.delete(key);
          }
        })
      );
    },
    replace({ add, park }) {
      forget();
      // The previous release's database parks its rows only once this release's has taken the
      // whole change, so a failed change leaves both as they were.
      return written(
        write((store) => {
          parkRows(store, park);
          for (const { kind, update } of add) {
            store.add(nextRow(update, kind));
          }
        }).then(() => writePrevious((store) => parkRows(store, park)))
      );
    },
    park(keys) {
      forget();
      return written(writeBoth((store) => parkRows(store, keys)));
    },
    async adopt(keys) {
      forget();
      const held: (PendingKey | undefined)[] = keys.map(() => undefined);
      await written(
        writeBoth((store) =>
          eachStoredRow(store, keys, (row, key, index) => {
            if (rowParks(row)) {
              return;
            }
            held[index] = row.artifactId.startsWith(NEW_FORM)
              ? key
              : moveToNewForm(store, key, row);
          })
        )
      );
      return held;
    },
    async tally() {
      const counted = count ?? (await read());
      return { count: counted.count, kept: counted.kept, oldestAt: counted.oldestAt() };
    },
    refresh: forget,
    onChangedElsewhere(listener) {
      changedElsewhere.add(listener);
      return () => {
        changedElsewhere.delete(listener);
      };
    },
    close() {
      stopListening();
      database.close();
      previous?.close();
    },
  };
}

const memoryRows = new Map<string, PendingRow[]>();

/**
 * Moves into IndexedDB, through `write`, each row this tab keeps in memory of document
 * `artifactId` that does not park and that shows to `login`, under its own key and in one
 * transaction, and lets go of each in memory once that transaction commits: the rows a store in
 * memory left, as a page whose IndexedDB open was refused leaves them, which the store that opens
 * IndexedDB then restores and sends as it does every stored row. `add`, never `put`: a key
 * IndexedDB already holds aborts the whole move, which leaves every row in memory, rather than
 * overwrite another row. A row that parks stays in memory: no page sends it, and a copy of a
 * refused edit (`keepInMemory`) must stay apart from the row IndexedDB may hold of it.
 */
async function storeMemoryRows(
  artifactId: string,
  login: string | undefined,
  write: (change: (store: IDBObjectStore) => void) => Promise<void>
): Promise<void> {
  const moving = (memoryRows.get(artifactId) ?? []).filter(
    (row) => !rowParks(row) && visibleTo(row, login)
  );
  if (moving.length === 0) {
    return;
  }
  const moved = write((store) => {
    for (const row of moving) {
      store.add(row);
    }
  }).then(() => {
    memoryRows.set(
      artifactId,
      (memoryRows.get(artifactId) ?? []).filter((row) => !moving.includes(row))
    );
  });
  // The rows leave this tab's memory as they enter IndexedDB: each store of the document reads
  // them again.
  announce(artifactId, undefined, moved);
  await moved.catch((error: unknown) => {
    console.error("Could not store the document edits this tab kept in memory", error);
  });
}

/** The edits this tab keeps in memory whose row IndexedDB may hold too, unparked: a refused edit
 *  whose stored row a refusal could not park, or whose store it could not read (`keepInMemory`).
 *  While that row may stay, the copy is what keeps the next admission of this tab from sending it,
 *  so a Discard drops such a copy only once IndexedDB has deleted the row. A page whose store is in
 *  memory adds none: its rows never were in IndexedDB, so they are no copies, and a Discard of them
 *  needs no IndexedDB. Nor does an edit whose write failed, which no row of IndexedDB holds. */
const copiesOfStored = new Set<string>();

function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId;
}

function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
}

export function keepInMemory(
  artifactId: string,
  rows: readonly {
    key: PendingKey;
    update: Uint8Array;
    kind?: PendingRowKind;
    mayBeStored: boolean;
  }[],
  deleteCount: number | undefined,
  writer: RowWriter
): Promise<void> {
  const kept = memoryRows.get(artifactId) ?? [];
  const known = new Set(kept.map((row) => editText([row.artifactId, row.clientId, row.seq])));
  for (const { key, update, kind, mayBeStored } of rows) {
    const edit = editText(key);
    if (known.has(edit)) {
      continue;
    }
    known.add(edit);
    if (mayBeStored) {
      copiesOfStored.add(edit);
    }
    kept.push({ ...newRow(key, update, kind, deleteCount, writer), parked: true });
  }
  memoryRows.set(artifactId, kept);
  const done = Promise.resolve();
  announce(artifactId, undefined, done);
  return done;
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
  const rowsOf = (): PendingRow[] => {
    let rows = memoryRows.get(artifactId);
    if (rows === undefined) {
      rows = [];
      memoryRows.set(artifactId, rows);
    }
    return rows;
  };
  const keep = (matches: (row: PendingRow) => boolean): void => {
    memoryRows.set(artifactId, rowsOf().filter(matches));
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
  const append = (update: Uint8Array, kind?: PendingRowKind): number => {
    seq += 1;
    rowsOf().push(newRow(newFormKey(artifactId, clientId, seq), update, kind, deleteCount, writer));
    return seq;
  };
  const own = (row: PendingRow): boolean =>
    row.artifactId === NEW_FORM + artifactId && row.clientId === clientId;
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
    record(update) {
      const at = append(update);
      return { seq: at, written: changed() };
    },
    clear(at) {
      keep((row) => !(own(row) && row.seq === at));
      return changed();
    },
    clearThrough(through) {
      keep((row) => !(own(row) && row.seq <= through));
      return changed();
    },
    async restoreRows() {
      return readable()
        .filter(
          (row) =>
            !keptUnsent(row, deleteCount) &&
            (deleteCount === undefined || (row.deletes ?? 0) === deleteCount)
        )
        .map(restored);
    },
    drop(keys) {
      keep((row) => !keys.some((key) => sameKey(row, key)));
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

function memoryDocumentRows(artifactId: string): PendingRow[] {
  return [...(memoryRows.get(artifactId) ?? [])].sort(
    (left, right) => left.clientId - right.clientId || left.seq - right.seq
  );
}

function withMemoryRows(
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

function readStored(read: (database: IDBDatabase) => Promise<PendingRow[]>): Promise<PendingRow[]> {
  return withDatabases([], async (databases) =>
    (await Promise.all(databases.map(read))).flat().sort(inKeyOrder)
  );
}

export async function listKeptDocuments(
  login: string | undefined
): Promise<{ artifactId: string; rows: KeptRow[] }[]> {
  const stored = await readStored(
    async (database) =>
      (await settled(
        database.transaction(STORE, "readonly").objectStore(STORE).getAll()
      )) as PendingRow[]
  );
  const inMemory = [...memoryRows.keys()].flatMap(memoryDocumentRows);
  const byDocument = new Map<string, KeptRow[]>();
  for (const row of withMemoryRows(stored, inMemory, login)) {
    const artifactId = documentOf(row.artifactId);
    const listed = byDocument.get(artifactId);
    if (listed === undefined) {
      byDocument.set(artifactId, [keptRow(row)]);
    } else {
      listed.push(keptRow(row));
    }
  }
  return [...byDocument].map(([artifactId, kept]) => ({ artifactId, rows: kept }));
}

export async function readKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<KeptRow[]> {
  const stored = await readStored((database) => readDocumentRows(database, artifactId));
  return withMemoryRows(stored, memoryDocumentRows(artifactId), login).map(keptRow);
}

export function discardPendingEdits(keys: readonly PendingKey[]): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  const named = new Set(keys.map(editText));
  const done = withDatabases(false, async (databases, both) => {
    if (!both) {
      return false;
    }
    await Promise.all(
      databases.map((database) => {
        const transaction = database.transaction(STORE, "readwrite");
        deleteEdits(transaction.objectStore(STORE), keys, database.name === PREVIOUS_DATABASE);
        return committed(transaction);
      })
    );
    return true;
  }).then((deleted) => {
    const inMemory = new Set(
      [...documents].flatMap((artifactId) =>
        (memoryRows.get(artifactId) ?? []).map((row) =>
          editText([row.artifactId, row.clientId, row.seq])
        )
      )
    );
    if (!deleted && [...named].some((edit) => copiesOfStored.has(edit) || !inMemory.has(edit))) {
      throw new Error("IndexedDB refused to open.");
    }
    for (const edit of named) {
      copiesOfStored.delete(edit);
    }
    for (const artifactId of documents) {
      const rows = memoryRows.get(artifactId) ?? [];
      const left = rows.filter(
        (row) => !named.has(editText([row.artifactId, row.clientId, row.seq]))
      );
      if (left.length < rows.length) {
        memoryRows.set(artifactId, left);
        announce(artifactId, undefined, Promise.resolve());
      }
    }
  });
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
