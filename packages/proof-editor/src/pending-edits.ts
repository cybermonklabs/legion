/**
 * The edits a browser made to a live document that the server has not yet said it applied, kept
 * in IndexedDB so a reload does not lose them. One database for every document, one object store
 * of rows keyed `[artifactId, clientId, seq]` (version 1, the shape it was created with): each tab
 * writes under its own document's client id, so no tab overwrites another's rows, and `seq` counts
 * that client's edits in the order it made them. A store writes its rows one after another, each
 * under a number above the last it wrote (`inOrder`), so a write that goes above a key another
 * tab took moves every row after it up rather than standing above one of them. `pending-sync.ts`
 * decides what is recorded and when a row is cleared.
 *
 * Two forms of row share the store. legion-envoy-v36.7.0's pages key a row by the document's id
 * and reach the store only through that id (their `documentRange`), and they delete every row of
 * a document when its by-id text read answers 404 `ARTIFACT_NOT_FOUND`. This build keys its own
 * rows by the id behind `NEW_FORM` (`newFormKey`), which no key of that build's ranges holds, so
 * no path of that build prunes, drops or deletes a row this build wrote or moved. It reads both
 * forms. A row of the old form moves to the new form as it is marked as one that parks (`park`)
 * and before a restore applies it (`adopt`).
 *
 * A row names the count of the document's deletes its tab's connection carried when it wrote the
 * row (`deletes`), absent on a row of the old form, which reads as count 0. A row stamped below the
 * document's count was written before its last delete; it is kept, never sent. A row of this
 * build also names the login that typed it and the document it was typed in, as the page named
 * them. A row with a login is restored, counted and shown for that login alone; a row with none,
 * as v36.7.0's tabs write, for whoever is signed in. No path of this module deletes a row it
 * cannot send: the person's Discard (`discardPendingEdits`), the person's Apply
 * (`applyKeptRows`), which deletes a row in the transaction that stores its new copy, and a row
 * the server acknowledged (`clear` and `clearThrough` for the tab's own rows, `drop` for a row a
 * restore sent) are the only deletes.
 *
 * A row is ordinary, one edit as the browser made it, unless its `kind` names it a recovery row:
 * the document a page held when the server refused one of its updates, without the refused
 * content and what depends on it. The rows that hold that content park in the transaction that
 * stores the recovery row (`pending-sync.ts`, `refused`). The rows' shape and the rules both
 * stores read them by are `./pending-rows.ts`'s; the rows this tab keeps in memory are
 * `./pending-memory.ts`'s, which this store reads beside its own, and which the person's Discard
 * and Apply change with IndexedDB's.
 */

import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import {
  applyInMemory,
  discardInMemory,
  dropAppliedCopies,
  everyMemoryRow,
  memoryDocumentRows,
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

const DATABASE = "dispatch-pending-edits";
const STORE = "edits";

/** The ranges of one document's rows, this build's form first, then v36.7.0's. An array key sorts
 * before any longer array that extends it, and an array sorts after every number, so
 * `[storedId, []]` follows every `[storedId, n, m]`. */
function documentRanges(artifactId: string): IDBKeyRange[] {
  return [NEW_FORM + artifactId, artifactId].map((storedId) =>
    IDBKeyRange.bound([storedId], [storedId, []])
  );
}

declare global {
  interface Window {
    /** A browser check sets this to learn whether the browser commits an IndexedDB write started
     *  in `pagehide` (`./unload-fallback.ts`): each write a store starts while the page is being
     *  left aborts. The page never sets it. */
    __dispatchAbortPagehideWrite?: boolean;
  }
}

/** Whether the page is being left: from its `pagehide` until a `pageshow` shows it again. */
let pageHiding = false;

/** Marks the page as being left (`pagehide`), or shown again (`pageshow`). */
export function setPageHiding(hiding: boolean): void {
  pageHiding = hiding;
}

/** Reads each row `keys` names in `store`'s transaction, and hands each one still stored, with its
 *  key and its place in `keys`, to `each`. */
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

/** Moves `row`, stored under `key` in the old form, to the new form, and answers its new key. */
function moveToNewForm(store: IDBObjectStore, key: PendingKey, row: PendingRow): PendingKey {
  store.delete(key);
  // `add`, never `put`: a key of the new form already taken aborts the move and leaves the row
  // where it was, rather than overwrite another row.
  store.add({ ...row, artifactId: NEW_FORM + row.artifactId });
  return newFormKey(row.artifactId, row.clientId, row.seq);
}

/** Asks `store` to mark each row `keys` names that is still stored as one that parks, moving each
 *  such row of the old form to the new form. */
function parkRows(store: IDBObjectStore, keys: readonly PendingKey[]): void {
  eachStoredRow(store, keys, (row, key) => {
    if (row.artifactId.startsWith(NEW_FORM)) {
      store.put({ ...row, parked: true });
      return;
    }
    moveToNewForm(store, key, { ...row, parked: true });
  });
}

/** Every row of one document, both forms, in one read-only transaction, in key order. */
async function readDocumentRows(database: IDBDatabase, artifactId: string): Promise<PendingRow[]> {
  const store = database.transaction(STORE, "readonly").objectStore(STORE);
  const forms = await Promise.all(
    documentRanges(artifactId).map((range) => settled(store.getAll(range)))
  );
  return forms.flat() as PendingRow[];
}

const REFUSED = "Edits typed in a document will not survive a reload: IndexedDB refused";

/** The database, or `undefined` when this browser has no IndexedDB or refuses to open it (a
 * private window, a storage policy, a quota error). */
function openDatabase(): Promise<IDBDatabase | undefined> {
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) {
    return Promise.resolve(undefined);
  }
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(DATABASE, 1);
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

/** Runs `use` over the database, closing it after, or answers `none` where there is none. */
async function withDatabase<T>(none: T, use: (database: IDBDatabase) => Promise<T>): Promise<T> {
  const database = await openDatabase();
  if (database === undefined) {
    return none;
  }
  try {
    return await use(database);
  } finally {
    database.close();
  }
}

/**
 * Opens the store of one document's rows for the tab whose Yjs client is `clientId`. Each row it
 * records names `deleteCount`, the count of the document's deletes the tab's connection carries
 * (`ConnectionCallbacks.deleteCount`), and names none when that is undefined, and what `writer`
 * names: the signed-in login and the document. It reads the rows of that login and of none, and
 * holds every row it restores to that count (`restoreRows`).
 */
export async function openPendingEdits(
  artifactId: string,
  clientId: number,
  deleteCount?: number,
  writer: RowWriter = { document: undefined, login: undefined }
): Promise<PendingEdits | undefined> {
  const database = await openDatabase();
  if (database === undefined) {
    return undefined;
  }
  const storedId = NEW_FORM + artifactId;
  /** The range of this client's rows of the document, in this build's form. */
  const ownRows = IDBKeyRange.bound(
    [storedId, clientId, 0],
    [storedId, clientId, Number.MAX_VALUE]
  );
  /** The highest number this client's rows of the document hold now, or 0 where it holds none. */
  const lastSeq = async (): Promise<number> => {
    const last = await settled(
      database.transaction(STORE, "readonly").objectStore(STORE).openKeyCursor(ownRows, "prev")
    );
    return last === null ? 0 : (last.primaryKey as PendingKey)[2];
  };
  let seq = await lastSeq();
  /** The highest number this store has written a row under. A record takes a number above it, so
   *  the rows this store writes are numbered in the order it wrote them. */
  let lastWritten = seq;
  /** The write asked for before this one, and how many are out: this store's writes go in one
   *  after another, in the order they were asked for (`inOrder`). */
  let queuedWrite: Promise<void> = Promise.resolve();
  let writesOut = 0;
  /** The number of a row of this client that holds `update` byte for byte, if one does. */
  const heldSeq = async (update: Uint8Array): Promise<number | undefined> => {
    const rows = (await settled(
      database.transaction(STORE, "readonly").objectStore(STORE).getAll(ownRows)
    )) as PendingRow[];
    return rows.find((row) => sameBytes(row.update, update))?.seq;
  };

  // A request that throws as it is made (a value IndexedDB cannot clone, say) aborts the whole
  // transaction, so the requests made before it are not committed without it. The transaction is
  // still created at the call, and a database that refuses it there (a connection the browser
  // closed) answers a rejected write, so `record` still answers the seq it took.
  const write = async (change: (store: IDBObjectStore) => void): Promise<void> => {
    const transaction = database.transaction(STORE, "readwrite");
    const done = committed(transaction);
    try {
      change(transaction.objectStore(STORE));
    } catch (error) {
      done.catch(() => {});
      transaction.abort();
      throw error;
    }
    if (pageHiding && typeof window !== "undefined" && window.__dispatchAbortPagehideWrite) {
      transaction.abort();
    }
    return done;
  };
  /**
   * Runs `run` after every write this store was asked for before it, and before every one asked
   * for after it. IndexedDB runs the transactions of one database in the order they were created,
   * which held while every write was created in its own call; a record's write is created again
   * where another tab took its key, which would put that row after one asked for later
   * (`record`). With no write out, `run` is made here and now, in the caller's own task: a page
   * that is going, and a host that tears its editor down in the task it records in, give the
   * store no later task to write in.
   */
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
  const readable = async (): Promise<PendingRow[]> =>
    (await readDocumentRows(database, artifactId)).filter((row) => visibleTo(row, writer.login));

  // The tally's count, kept in memory from one read of the document's rows, this tab's kept rows
  // in memory among them (`PendingCount`), and changed by this store's own records as each
  // commits, and by its clears as each is asked for, the order IndexedDB runs their transactions
  // in. A row is counted only once its write commits: until then, and after a refusal, no store
  // holds it, and the count must not say one does. Undefined where the next tally reads the
  // document again: before the first, and once something this store does not follow changed the
  // rows - a drop or a park, a clear the store refused, another writer's change (`announce`), or an
  // admission (`refresh`) - and for as long as the last read held a row of v36.7.0's form, whose
  // tabs announce nothing.
  let count: PendingCount | undefined;
  let reading: Promise<PendingCount> | undefined;
  // A change met while a read is in flight: the read's answer is stale, and it reads again.
  let readStale = false;
  // This store's own changes asked for after an in-flight read's transaction was created, which
  // that read does not see: each is made on the read's answer.
  let sinceRead: ((counted: PendingCount) => void)[] | undefined;
  // The lowest sequence number of this client a row of the count may still hold. A read can bring
  // back rows below it - those of a clearThrough whose delete failed - so forgetting the count
  // starts it again from this client's first row.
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
  // This store as another writer's follower: it forgets the count as the change is asked for,
  // and tells its page once that writer's burst has settled (`announce`).
  const follower: Follower = {
    forget,
    notify: () => {
      for (const listener of changedElsewhere) listener();
    },
  };
  const stopListening = listen(artifactId, follower);
  // Tells the document's other stores of this write, and reads the document again where the
  // write fails, since the count may hold a change the store never made. A record's write changes
  // the count only once it commits, so its refusal leaves the count as it was (`record`).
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
        // Its transaction is created here, before the first await: every change asked for after
        // this line is one the read does not see, and goes to `sinceRead`.
        const rows = readable();
        // This tab's rows in memory that the reader keeps and cannot send: a store of IndexedDB
        // restores no row from memory, so it counts none there as one to send.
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
        // A row of v36.7.0's form, which a tab of that build or of v37.0.0 writes and deletes
        // telling no tab: while the document holds one, no count of it holds for longer than the
        // read it came from.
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
        // One store writes its records one after another, each under the number it takes as its
        // own write begins. A write that retries above a key another tab took holds a number
        // above the one this row asked for, and every record typed after it then takes a number
        // above that: this client's rows keep the order the person typed them in, which is the
        // order a restore replays them in (`./pending-sync.ts`).
        let writing = row.seq > lastWritten ? row : nextRow(update, undefined, at);
        // A number another tab took is no reason to drop the person's typing: the store reads the
        // client's last number again and writes the row above it. A tab the back-forward cache
        // brings back holds its store open with the number it read when it opened, and a move of
        // the input a going page kept writes rows under that client (`./unload-fallback.ts`). The
        // tries are bounded: each reads the store again, so a store whose keys keep being taken
        // answers the refusal rather than writing for ever.
        for (let tries = 0; ; tries += 1) {
          try {
            await write((store) => store.add(writing));
            break;
          } catch (error) {
            if (tries >= 5 || !keyTaken(error)) {
              throw error;
            }
            // The key may hold this very edit: another tab moved the input a going page kept under
            // this client at the same time (`./unload-fallback.ts`). The edit is then stored, once.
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
          write((store) => {
            for (const key of keys) {
              store.delete(key);
            }
          })
        )
      );
    },
    replace({ add, park }) {
      forget();
      return written(
        inOrder(() =>
          write((store) => {
            parkRows(store, park);
            for (const { kind, update } of add) {
              const row = nextRow(update, kind);
              lastWritten = Math.max(lastWritten, row.seq);
              store.add(row);
            }
          })
        )
      );
    },
    park(keys) {
      forget();
      return written(inOrder(() => write((store) => parkRows(store, keys))));
    },
    async adopt(keys) {
      forget();
      const held: (PendingKey | undefined)[] = keys.map(() => undefined);
      await written(
        inOrder(() =>
          write((store) =>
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
      // After every write asked before it (`inOrder`): a write still queued behind one that is
      // out makes its transaction only once that one is done, and a closed connection refuses it.
      // A host that tears its editor down records the editor's last input in the same task.
      void queuedWrite.then(() => database.close());
    },
  };
}

/** Every document whose rows show to `login`, each once with those rows, in either form, those
 *  this tab keeps in memory among them, each edit once. */
export async function listKeptDocuments(
  login: string | undefined
): Promise<{ artifactId: string; rows: KeptRow[] }[]> {
  const stored = await withDatabase<PendingRow[]>(
    [],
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

/** The rows of document `artifactId` that show to `login`, in either form and whatever their
 *  state, in key order, those this tab keeps in memory among them, each edit once. */
export async function readKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<KeptRow[]> {
  const stored = await withDatabase<PendingRow[]>([], (database) =>
    readDocumentRows(database, artifactId)
  );
  return withMemoryRows(stored, memoryDocumentRows(artifactId), login).map(keptRow);
}

/** Deletes the row of each edit `keys` names in IndexedDB, and the row this tab keeps in memory of
 *  it, in either form, with the copy a going page kept of it in `localStorage`: the person's
 *  Discard. A park moves a row of the old form to the new form, maybe after the key was read, so
 *  an old-form key that holds no row deletes the new-form row of its edit. A copy a refusal kept
 *  of an edit IndexedDB may hold (`copiesOfStored`, `./pending-memory.ts`) goes only once
 *  IndexedDB has deleted the rows: while its stored row may stay, the copy is what keeps the next
 *  admission of this tab from sending it, so a Discard of such an edit whose delete or open the
 *  browser refuses removes nothing and rejects. */
export function discardPendingEdits(keys: readonly PendingKey[]): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  const named = new Set(keys.map(editText));
  const done = withDatabase(false, async (database) => {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const key of keys) {
      const [storedId, clientId, seq] = key;
      if (!storedId.startsWith(NEW_FORM)) {
        const held = store.getKey(key);
        held.onsuccess = () => {
          if (held.result === undefined) {
            store.delete(newFormKey(storedId, clientId, seq));
          }
        };
      }
      store.delete(key);
    }
    await committed(transaction);
    return true;
  }).then((deleted) => discardInMemory(documents, named, deleted));
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}

/**
 * The person's Apply to this document: saves the rows `keys` names again, in that order, as the
 * rows of one new client of this build's form, at `deleteCount` of the document's deletes (none
 * where it is undefined) and for `login`, each of its kind, and deletes them in the same
 * transaction. A page of the document at that count restores and sends the new rows
 * (`restoreRows`), a recovery row first, as it does the rows they copy. A row goes only as its
 * new copy is stored: where the store refuses a copy, the transaction aborts and no row changes.
 * A key no row holds is passed over. Rows this tab keeps in memory (`memoryPendingEdits`) are
 * copied and removed the same way, in memory, and a row's copy a going page kept in
 * `localStorage` stays, now the new row's, until the new row goes (`keepUnloadRowInMemory`). A
 * copy a refusal kept in memory of an edit IndexedDB may hold (`copiesOfStored`,
 * `./pending-memory.ts`) is no row of its own: the edit's new copy is stored in IndexedDB, from
 * the stored row where IndexedDB holds one and from the memory copy where it does not, and the
 * memory copy goes only once that transaction commits. Where IndexedDB does not open, such a copy
 * stays and the Apply rejects.
 */
export function applyKeptRows(
  keys: readonly PendingKey[],
  { deleteCount, login }: { deleteCount: number | undefined; login: string | undefined }
): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  // A client id of no tab's document, drawn as Yjs draws one.
  const [clientId = 0] = crypto.getRandomValues(new Uint32Array(1));
  // The new row of the key at `index` of `keys` takes seq `index + 1`, whatever order the reads
  // answer in, so the new rows keep the order `keys` gives.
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
  const done = withDatabase(false, async (database) => {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const [index, key] of keys.entries()) {
      const [storedId, keyClient, keySeq] = key;
      const take = (row: PendingRow | undefined, at: PendingKey): boolean => {
        if (row === undefined) return false;
        // `add`, never `put`: a key already taken aborts the transaction, which keeps the source.
        store.add(copyOf(row, index));
        store.delete(at);
        return true;
      };
      // An edit IndexedDB holds no row of, which a refusal kept in this tab's memory, its write
      // having failed: its new copy is stored here, where a page's restore reads it.
      const fromCopy = (): void => {
        const copy = refusalCopies.get(editText(key));
        if (copy !== undefined) store.add(copyOf(copy, index));
      };
      const found = store.get(key);
      found.onsuccess = () => {
        if (take(found.result as PendingRow | undefined, key)) return;
        if (storedId.startsWith(NEW_FORM)) {
          fromCopy();
          return;
        }
        // A park moves a row of the old form to the new form, maybe after the key was read, as
        // Discard reads it (`discardPendingEdits`).
        const movedKey = newFormKey(storedId, keyClient, keySeq);
        const moved = store.get(movedKey);
        moved.onsuccess = () => {
          if (!take(moved.result as PendingRow | undefined, movedKey)) fromCopy();
        };
      };
    }
    await committed(transaction);
    return true;
  }).then((stored) => dropAppliedCopies(refusalCopies, documents, stored));
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
