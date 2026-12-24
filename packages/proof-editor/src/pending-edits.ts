/**
 *
 *
 *
 */

import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import {
  applyInMemory,
  discardInMemory,
  dropAppliedCopies,
  everyMemoryRow,
  memoryDocumentRows,
  storeMemoryRows,
  withMemoryRows,
} from "./pending-memory";
import { announce, type Follower, listen } from "./pending-notices";
import {
  documentOf,
  editText,
  type KeptRow,
  keptRow,
  keptUnsent,
  keyTaken,
  keyText,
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
  sameBytes,
  visibleTo,
} from "./pending-rows";

/** This release's database, where it writes every row. */
const DATABASE = "dispatch-pending-rows";
/** The previous release's database, which this release reads and changes as that release does. */
const PREVIOUS_DATABASE = "dispatch-pending-edits";
const STORE = "edits";

function documentRanges(artifactId: string): IDBKeyRange[] {
  return [NEW_FORM + artifactId, artifactId].map((storedId) =>
    IDBKeyRange.bound([storedId], [storedId, []])
  );
}

declare global {
  interface Window {
    __dispatchAbortPagehideWrite?: boolean;
  }
}

let pageHiding = false;

export function setPageHiding(hiding: boolean): void {
  pageHiding = hiding;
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
      if (
        target === database &&
        pageHiding &&
        typeof window !== "undefined" &&
        window.__dispatchAbortPagehideWrite
      ) {
        transaction.abort();
      }
      return done;
    };
  const write = writeTo(database);
  const writePrevious = writeTo(previous);
  const writeBoth = (change: (store: IDBObjectStore) => void): Promise<void> =>
    Promise.all([write(change), writePrevious(change)]).then(() => {});
  await storeMemoryRows(artifactId, writer.login, write);
  const ownRows = IDBKeyRange.bound(
    [storedId, clientId, 0],
    [storedId, clientId, Number.MAX_VALUE]
  );
  const lastSeq = async (): Promise<number> => {
    const last = await settled(
      database.transaction(STORE, "readonly").objectStore(STORE).openKeyCursor(ownRows, "prev")
    );
    return last === null ? 0 : (last.primaryKey as PendingKey)[2];
  };
  let seq = await lastSeq();
  let lastWritten = seq;
  let queuedWrite: Promise<void> = Promise.resolve();
  let writesOut = 0;
  const heldSeq = async (update: Uint8Array): Promise<number | undefined> => {
    const rows = (await settled(
      database.transaction(STORE, "readonly").objectStore(STORE).getAll(ownRows)
    )) as PendingRow[];
    return rows.find((row) => sameBytes(row.update, update))?.seq;
  };

  const inOrder = <T>(run: () => Promise<T>): Promise<T> => {
    const started = writesOut === 0 || pageHiding ? run() : queuedWrite.then(run, run);
    writesOut += 1;
    const done = started.finally(() => {
      writesOut -= 1;
    });
    queuedWrite = done.then(
      () => {},
      () => {}
    );
    return done;
  };
  const nextRow = (update: Uint8Array, kind?: PendingRowKind, at?: number): PendingRow => {
    seq += 1;
    return newRow([storedId, clientId, seq], update, kind, deleteCount, writer, at);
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
  const written = <T>(done: Promise<T>, { forgetsOnRefusal = true } = {}): Promise<T> => {
    announce(
      artifactId,
      follower,
      done.then(() => {})
    );
    return done.catch((error: unknown) => {
      if (forgetsOnRefusal) forget();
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
    record(update, at = Date.now()) {
      const row = nextRow(update, undefined, at);
      const stored = inOrder(async (): Promise<number> => {
        let writing = row.seq > lastWritten ? row : nextRow(update, undefined, at);
        for (let tries = 0; ; tries += 1) {
          try {
            await write((store) => store.add(writing));
            break;
          } catch (error) {
            if (tries >= 5 || !keyTaken(error)) {
              throw error;
            }
            const held = await heldSeq(update);
            if (held !== undefined) return held;
            seq = Math.max(seq, await lastSeq());
            writing = nextRow(update, undefined, at);
          }
        }
        lastWritten = Math.max(lastWritten, writing.seq);
        change((counted) =>
          counted.add(keyText([storedId, clientId, writing.seq]), {
            at: writing.at,
            kept: keptUnsent(writing, deleteCount),
          })
        );
        return writing.seq;
      });
      return {
        seq: row.seq,
        written: written(stored, { forgetsOnRefusal: false }),
      };
    },
    clear(at) {
      change((counted) => counted.remove(keyText([storedId, clientId, at])));
      return written(inOrder(() => write((store) => store.delete([storedId, clientId, at]))));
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
        inOrder(() =>
          write((store) =>
            store.delete(IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, through]))
          )
        )
      );
    },
    async restoreRows() {
      return (await readable()).filter((row) => restorable(row, deleteCount)).map(restored);
    },
    drop(keys) {
      forget();
      return written(
        inOrder(() =>
          Promise.all([
            write((store) => deleteEdits(store, keys, false)),
            writePrevious((store) => deleteEdits(store, keys, true)),
          ]).then(() => {})
        )
      );
    },
    replace({ add, park }) {
      forget();
      // The previous release's database parks its rows only once this release's has taken the
      // whole change, so a failed change leaves both as they were.
      return written(
        inOrder(() =>
          write((store) => {
            parkRows(store, park);
            for (const { kind, update } of add) {
              const row = nextRow(update, kind);
              lastWritten = Math.max(lastWritten, row.seq);
              store.add(row);
            }
          }).then(() => writePrevious((store) => parkRows(store, park)))
        )
      );
    },
    park(keys) {
      forget();
      return written(inOrder(() => writeBoth((store) => parkRows(store, keys))));
    },
    async adopt(keys) {
      forget();
      const held: (PendingKey | undefined)[] = keys.map(() => undefined);
      await written(
        inOrder(() =>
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
      void queuedWrite.then(() => {
        database.close();
        previous?.close();
      });
    },
  };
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
  const inMemory = everyMemoryRow();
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

/**
 *  browser refuses removes nothing and rejects. */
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
  }).then((deleted) => discardInMemory(documents, named, deleted));
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}

/**
 */
export function applyKeptRows(
  keys: readonly PendingKey[],
  { deleteCount, login }: { deleteCount: number | undefined; login: string | undefined }
): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  const [clientId = 0] = crypto.getRandomValues(new Uint32Array(1));
  const copyOf = (row: PendingRow, index: number): PendingRow => ({
    artifactId: NEW_FORM + documentOf(row.artifactId),
    at: row.at,
    clientId,
    seq: index + 1,
    update: row.update,
    ...(row.kind === undefined ? {} : { kind: row.kind }),
    ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
    ...(login === undefined ? {} : { login }),
    ...(row.document === undefined ? {} : { document: row.document }),
  });
  const refusalCopies = applyInMemory(keys, documents, copyOf);
  const done = withDatabases(false, async (databases, both) => {
    if (!both) return false;
    const [previous, database] = databases;
    if (previous === undefined || database === undefined) return false;
    const previousStore = previous.transaction(STORE, "readonly").objectStore(STORE);
    const earlier = await Promise.all(
      keys.map(async (key) => {
        const [storedId, keyClient, keySeq] = key;
        const found = settled(previousStore.get(key));
        const moved = storedId.startsWith(NEW_FORM)
          ? undefined
          : settled(previousStore.get(newFormKey(storedId, keyClient, keySeq)));
        const [row, parked] = await Promise.all([found, moved]);
        return (row ?? parked) as PendingRow | undefined;
      })
    );
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const [index, key] of keys.entries()) {
      const found = store.get(key);
      found.onsuccess = () => {
        const own = found.result as PendingRow | undefined;
        const source = own ?? earlier[index] ?? refusalCopies.get(editText(key));
        if (source === undefined) return;
        store.add(copyOf(source, index));
        if (own !== undefined) store.delete(key);
      };
    }
    await committed(transaction);
    const cleanup = previous.transaction(STORE, "readwrite");
    deleteEdits(cleanup.objectStore(STORE), keys, true);
    await committed(cleanup);
    return true;
  }).then((stored) => dropAppliedCopies(refusalCopies, documents, stored));
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
