/**
 * The edits a browser made to a live document that the server has not yet said it applied, kept
 * in IndexedDB so a reload does not lose them. One database for every document, one object store
 * of rows keyed `[artifactId, clientId, seq]` (version 1, the shape it was created with): each tab
 * writes under its own document's client id, so no tab overwrites another's rows, and `seq` counts
 * that client's edits in the order it made them. `pending-sync.ts` decides what is recorded and
 * when a row is cleared.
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
 * stores the recovery row (`pending-sync.ts`, `refused`). A browser that cannot open IndexedDB
 * keeps the same rows in memory instead, per document, for as long as the tab lives
 * (`memoryPendingEdits`), and holds there too each edit a going page kept in `localStorage`,
 * whose key goes as its row does (`keepInMemory`).
 */

import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import { announce, type Follower, listen } from "./pending-notices";
import type { UnloadRow } from "./unload-fallback";

const DATABASE = "dispatch-pending-edits";
const STORE = "edits";

/** What a row of this build's form holds before the document's id in its key's first member. */
const NEW_FORM = "\u0001";

/** A row's exact key as stored: the document's id, behind `NEW_FORM` in this build's form. */
export type PendingKey = [storedId: string, clientId: number, seq: number];

/** The key of the row of this build's form that client `clientId` wrote at `seq` in a document. */
export function newFormKey(artifactId: string, clientId: number, seq: number): PendingKey {
  return [NEW_FORM + artifactId, clientId, seq];
}

/** The document a page named on a row it wrote: its issue (none for a project's document), its
 *  slug and its name, so a row whose document is gone can still be named. */
export interface RowDocument {
  issue: string | null;
  slug: string;
  name: string;
}

/** What a page records on each row it writes: the signed-in login, and the document. */
export interface RowWriter {
  login: string | undefined;
  document: RowDocument | undefined;
}

/** What a row that is not ordinary holds. A row stored without `kind` is ordinary. */
type PendingRowKind = "recovery";

interface PendingRow {
  /** The document's id, behind `NEW_FORM` in this build's form. */
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
  /** Absent for an ordinary row. */
  kind?: PendingRowKind;
  /** The count of the document's deletes (`artifact_deletions.delete_count`) the writing connection carried;
   * absent for a row of the old form, or under a server that answered no count. */
  deletes?: number;
  /** The login that typed the row; absent on a row of the old form. */
  login?: string;
  /** The document as the writing page named it; absent on a row of the old form. */
  document?: RowDocument;
  /** The row parked when a writable page restored it: it is kept and never sent again. */
  parked?: true;
}

export interface RestoredEdit {
  /** The exact persisted row key to delete only after this update is handled. */
  key: PendingKey;
  /** The Yjs update this one row holds. */
  update: Uint8Array;
  /** When this row was recorded, in milliseconds since the epoch. */
  at: number;
  /** Absent for an ordinary row. */
  kind?: PendingRowKind;
}

/** A row `replace` appends under the store's client. */
interface NewPendingRow {
  update: Uint8Array;
  /** Absent for an ordinary row. */
  kind?: PendingRowKind;
}

/** One row as the view of kept rows reads it. */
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

/** What a store says of the rows it holds for the reader: `count` the rows it can send and
 *  `oldestAt` the oldest of them, and `kept` the rows it keeps but cannot send, those that park
 *  and those stamped below its count of the document's deletes. */
export interface PendingTally {
  count: number;
  kept: number;
  oldestAt: number | undefined;
}

export interface PendingEdits {
  /** Appends `update` as this client's next row, recorded at `at` (now where it is not given: a
   * row the page kept elsewhere as it went keeps the time it was typed). The sequence number is
   * assigned at once; `written` settles when the row is stored, and the tally counts the row from
   * then on. */
  record(update: Uint8Array, at?: number): { seq: number; written: Promise<void> };
  /** Deletes this client's row at exactly `seq`. */
  clear(seq: number): Promise<void>;
  /** Deletes this client's rows at `seq` and below. */
  clearThrough(seq: number): Promise<void>;
  /** The rows this document holds that this store can send, from any client and in either form,
   * in IndexedDB key order: rows of this store's login or of none, that do not park, written at
   * this store's own count of the document's deletes. A row written at a lower count is kept and
   * not returned, and one written at a higher one is left to the tab that wrote it. */
  restoreRows(): Promise<readonly RestoredEdit[]>;
  /** Deletes exactly the rows `keys` names. */
  drop(keys: readonly PendingKey[]): Promise<void>;
  /** In one transaction, created at the call: marks each row `park` names that is still stored as
   * one that parks (as `park` does), and appends each of `add` as this client's next row. The
   * store holds every change or, should the transaction fail, none. */
  replace(change: { park: readonly PendingKey[]; add: readonly NewPendingRow[] }): Promise<void>;
  /** Marks each row `keys` names that is still stored as one that parks, in one transaction, and
   * moves each such row of the old form to the new form in it. */
  park(keys: readonly PendingKey[]): Promise<void>;
  /** Moves each row `keys` names that is still stored in the old form to the new form, in one
   * transaction, so no path of v36.7.0 reaches it any longer, and answers the key each row is
   * stored under after it, in the order of `keys`: undefined for a row no longer stored, or one
   * that parks by then, which no page sends and which is not moved. */
  adopt(keys: readonly PendingKey[]): Promise<(PendingKey | undefined)[]>;
  /** The rows this document holds for this store's reader, from every client (`PendingTally`).
   * The first tally reads them; the store then keeps the count, changed by each of its records as
   * its write commits and by its clears, until something it does not follow changes the rows -
   * its drop or park, a clear it refused, a write of another store of this tab or of another tab,
   * or `refresh`. A record whose write is still out, or was refused, is not counted. */
  tally(): Promise<PendingTally>;
  /** Reads the document's rows again at the next tally: an admission's, where another tab, or a
   * build that announces nothing, may have changed them. */
  refresh(): void;
  /** Calls `listener` when another store of this tab, or another tab, changed the document's
   * rows, whose count the next tally reads again; answers the call that stops it. */
  onChangedElsewhere(listener: () => void): () => void;
  close(): void;
}

/** The ranges of one document's rows, this build's form first, then v36.7.0's. An array key sorts
 * before any longer array that extends it, and an array sorts after every number, so
 * `[storedId, []]` follows every `[storedId, n, m]`. */
function documentRanges(artifactId: string): IDBKeyRange[] {
  return [NEW_FORM + artifactId, artifactId].map((storedId) =>
    IDBKeyRange.bound([storedId], [storedId, []])
  );
}

/** Whether a row shows to, and is sent for, `login`: its own, or a row with no login. */
function visibleTo(row: PendingRow, login: string | undefined): boolean {
  return row.login === undefined || row.login === login;
}

/** Whether a row parks: a writable restore met it and could not apply it, so no page sends it. */
export function rowParks(row: { parked?: boolean }): boolean {
  return row.parked === true;
}

/** Whether `row` was written before the document's last delete the reader knows of, `deleteCount`.
 *  A row that names no count reads as one written before the document's first delete. */
export function rowBelowDeleteCount(
  row: { deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return deleteCount !== undefined && (row.deletes ?? 0) < deleteCount;
}

/** Whether a reader at `deleteCount` keeps a row it can see but never sends it: one that parks or
 *  one below the count. The view of kept rows groups them by which of the two it is
 *  (`features/kept-edits/kept-rows.ts`, through `rowParks` and `rowBelowDeleteCount`). */
function keptUnsent(
  row: { parked?: boolean; deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return rowParks(row) || rowBelowDeleteCount(row, deleteCount);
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

/** The row of this build's form that `clientId` writes at `seq` holding `update`, recorded at
 *  `at` (now where it is undefined): it names `deleteCount` and what `writer` names, each only
 *  where it is defined. */
function newRow(
  artifactId: string,
  clientId: number,
  seq: number,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deleteCount: number | undefined,
  writer: RowWriter,
  at = Date.now()
): PendingRow {
  return {
    artifactId: NEW_FORM + artifactId,
    at,
    clientId,
    seq,
    update,
    ...(kind === undefined ? {} : { kind }),
    ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
    ...(writer.login === undefined ? {} : { login: writer.login }),
    ...(writer.document === undefined ? {} : { document: writer.document }),
  };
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

/** A row's key as one string, for the count's map. */
function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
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

  // A request that throws as it is made (a value IndexedDB cannot clone, say) aborts the whole
  // transaction, so the requests made before it are not committed without it.
  const write = (change: (store: IDBObjectStore) => void): Promise<void> => {
    const transaction = database.transaction(STORE, "readwrite");
    const done = committed(transaction);
    try {
      change(transaction.objectStore(STORE));
    } catch (error) {
      done.catch(() => {});
      transaction.abort();
      return Promise.reject(error);
    }
    if (pageHiding && typeof window !== "undefined" && window.__dispatchAbortPagehideWrite) {
      transaction.abort();
    }
    return done;
  };
  const nextRow = (update: Uint8Array, kind?: PendingRowKind, at?: number): PendingRow => {
    seq += 1;
    return newRow(artifactId, clientId, seq, update, kind, deleteCount, writer, at);
  };
  const readable = async (): Promise<PendingRow[]> =>
    (await readDocumentRows(database, artifactId)).filter((row) => visibleTo(row, writer.login));

  // The tally's count, kept in memory from one read of the document's rows (`PendingCount`) and
  // changed by this store's own records as each commits, and by its clears as each is asked for,
  // the order IndexedDB runs their transactions in. A row is counted only once its write commits:
  // until then, and after a refusal, no store holds it, and the count must not say one does.
  // Undefined where the next tally reads the document again: before the first, and once something
  // this store does not follow changed the rows - a drop or a park, a clear the store refused,
  // another store's write (`announce`), or an admission (`refresh`) - and for as long as the last
  // read held a row of v36.7.0's form, whose tabs announce nothing.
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
  const written = (done: Promise<void>, { forgetsOnRefusal = true } = {}): Promise<void> => {
    announce(artifactId, follower, done);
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
        const fresh = new PendingCount();
        // A row of v36.7.0's form, which a tab of that build or of v37.0.0 writes and deletes
        // telling no tab: while the document holds one, no count of it holds for longer than the
        // read it came from.
        let heldOldForm = false;
        for (const row of await rows) {
          fresh.add(keyText([row.artifactId, row.clientId, row.seq]), {
            at: row.at,
            kept: keptUnsent(row, deleteCount),
          });
          if (!row.artifactId.startsWith(NEW_FORM)) heldOldForm = true;
        }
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
      const key = keyText([storedId, clientId, row.seq]);
      const stored = write((store) => store.add(row)).then(() =>
        change((counted) => counted.add(key, { at: row.at, kept: keptUnsent(row, deleteCount) }))
      );
      return { seq: row.seq, written: written(stored, { forgetsOnRefusal: false }) };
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
        write((store) => {
          for (const key of keys) {
            store.delete(key);
          }
        })
      );
    },
    replace({ add, park }) {
      forget();
      return written(
        write((store) => {
          parkRows(store, park);
          for (const { kind, update } of add) {
            store.add(nextRow(update, kind));
          }
        })
      );
    },
    park(keys) {
      forget();
      return written(write((store) => parkRows(store, keys)));
    },
    async adopt(keys) {
      forget();
      const held: (PendingKey | undefined)[] = keys.map(() => undefined);
      await written(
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
    },
  };
}

/** The document a stored key's first member names, in either form. */
function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId;
}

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

/** The rows of each document whose store had to be kept in memory, by artifact, for as long as
 * this tab lives: what a page with no IndexedDB keeps through a teardown and the admission after
 * it. A reload loses them; what a going page kept of them in `localStorage` the next load holds
 * here again (`keepInMemory`). */
const memoryRows = new Map<string, MemoryRow[]>();

function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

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
export function keepInMemory(row: UnloadRow, copy: KeptCopy): void {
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
      row.artifactId,
      row.clientId,
      seq + 1,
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
 * A store of the same rows in memory, for a browser that cannot open IndexedDB. It keeps the
 * order and the answers of an IndexedDB store, reads and writes its rows as `openPendingEdits`
 * does for `deleteCount` and `writer`, and each of its writes is done when it returns. Its rows
 * change elsewhere only by another store of this tab or the person's Discard, and it hears of
 * those changes as an IndexedDB store does (`announce`).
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
    rowsOf().push(newRow(artifactId, clientId, seq, update, kind, deleteCount, writer, at));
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
      return { seq: recorded, written: changed() };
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
        .filter(
          (row) =>
            !keptUnsent(row, deleteCount) &&
            (deleteCount === undefined || (row.deletes ?? 0) === deleteCount)
        )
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
      // Every row in memory is of the new form.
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
function memoryDocumentRows(artifactId: string): PendingRow[] {
  return [...(memoryRows.get(artifactId) ?? [])].sort(
    (left, right) => left.clientId - right.clientId || left.seq - right.seq
  );
}

/** Every document whose rows show to `login`, each once with those rows, in either form, those
 *  this tab keeps in memory among them. */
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
  const inMemory = [...memoryRows.keys()].flatMap(memoryDocumentRows);
  const byDocument = new Map<string, KeptRow[]>();
  for (const row of [...stored, ...inMemory]) {
    if (!visibleTo(row, login)) {
      continue;
    }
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
 *  state, in key order, those this tab keeps in memory among them. */
export async function readKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<KeptRow[]> {
  const stored = await withDatabase<PendingRow[]>([], (database) =>
    readDocumentRows(database, artifactId)
  );
  return [...stored, ...memoryDocumentRows(artifactId)]
    .filter((row) => visibleTo(row, login))
    .map(keptRow);
}

/** Deletes exactly the rows `keys` names, in IndexedDB and in this tab's memory, with the copy a
 *  going page kept of each in `localStorage`: the person's Discard. */
export function discardPendingEdits(keys: readonly PendingKey[]): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  for (const artifactId of documents) {
    forgetMemoryRows(artifactId, (row) => keys.some((key) => sameKey(row, key)));
  }
  const done = withDatabase(undefined, async (database) => {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const key of keys) {
      store.delete(key);
    }
    await committed(transaction);
  });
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
 * `localStorage` stays, now the new row's, until the new row goes (`keepInMemory`).
 */
export function applyKeptRows(
  keys: readonly PendingKey[],
  { deleteCount, login }: { deleteCount: number | undefined; login: string | undefined }
): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  // A client id of no tab's document, drawn as Yjs draws one.
  const [clientId = 0] = crypto.getRandomValues(new Uint32Array(1));
  let seq = 0;
  const copyOf = (row: PendingRow): PendingRow => {
    seq += 1;
    return {
      artifactId: NEW_FORM + documentOf(row.artifactId),
      at: row.at,
      clientId,
      seq,
      update: row.update,
      ...(row.kind === undefined ? {} : { kind: row.kind }),
      ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
      ...(login === undefined ? {} : { login }),
      ...(row.document === undefined ? {} : { document: row.document }),
    };
  };
  for (const artifactId of documents) {
    const rows = memoryRows.get(artifactId);
    if (rows === undefined) {
      continue;
    }
    const copies: MemoryRow[] = [];
    for (const key of keys) {
      const row = rows.find((held) => sameKey(held, key));
      if (row !== undefined) {
        copies.push({ ...copyOf(row), ...(row.copy === undefined ? {} : { copy: row.copy }) });
      }
    }
    memoryRows.set(artifactId, [
      ...rows.filter((row) => !keys.some((key) => sameKey(row, key))),
      ...copies,
    ]);
  }
  const done = withDatabase(undefined, async (database) => {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const key of keys) {
      const found = store.get(key);
      found.onsuccess = () => {
        const row = found.result as PendingRow | undefined;
        if (row === undefined) {
          return;
        }
        // `add`, never `put`: a key already taken aborts the transaction, which keeps the source.
        store.add(copyOf(row));
        store.delete(key);
      };
    }
    await committed(transaction);
  });
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
