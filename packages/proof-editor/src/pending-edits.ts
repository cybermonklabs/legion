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
 * stores the recovery row (`pending-sync.ts`, `refused`). This tab keeps rows in memory, per
 * document, for as long as it lives: every row of a browser that cannot open IndexedDB
 * (`memoryPendingEdits`), each edit a going page kept in `localStorage` that the next load holds
 * there for such a browser, whose key goes as its row does (`keepUnloadRowInMemory`), and each row
 * of refused content that a refusal could not park in IndexedDB, which parks there
 * (`keepInMemory`). It keeps apart, too, a recovery update that no store took, for the document's
 * next writable admission in this tab (`keepRecoveryInMemory`).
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
export type PendingRowKind = "recovery";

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

/** Whether `error` is IndexedDB's refusal of a key a row already holds (`ConstraintError`): the
 *  store took the key between this tab's read of the client's last number and its write. */
export function keyTaken(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    error.name === "ConstraintError"
  );
}

/** Whether `left` and `right` hold the same bytes: how a row is matched to the edit it holds. */
export function sameBytes(left: Uint8Array, right: Uint8Array): boolean {
  return left.length === right.length && left.every((byte, index) => byte === right[index]);
}

export interface PendingEdits {
  /** Appends `update` as this client's next row, recorded at `at` (now where it is not given: a
   * row the page kept elsewhere as it went keeps the time it was typed). The sequence number is
   * assigned at once, and `written` settles with the number the row holds when it is stored,
   * from when the tally counts it. The two differ where another tab took the number first (a tab
   * the back-forward cache brought back meets a move of kept input under its own client): the
   * store reads the client's last number again and writes the row above it, so a caller that
   * clears or parks the row by its number uses the number `written` answers. */
  record(update: Uint8Array, at?: number): { seq: number; written: Promise<number> };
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
  /** The rows this document holds for this store's reader, from every client, those this tab keeps
   * in memory that the reader keeps and cannot send among them (`PendingTally`). The first tally
   * reads them; the store then keeps the count, changed by each of its records as its write
   * commits and by its clears, until something it does not follow changes the rows - its drop or
   * park, a clear it refused, a write of another store of this tab or of another tab, a row this
   * tab keeps in memory, or `refresh`. A record whose write is still out, or was refused, is not
   * counted. */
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

/** The row under `key` holding `update`, recorded at `at` (now where it is undefined): it names
 *  `deleteCount` and what `writer` names, each only where it is defined. */
function newRow(
  [artifactId, clientId, seq]: PendingKey,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deleteCount: number | undefined,
  writer: RowWriter,
  at = Date.now()
): PendingRow {
  return {
    artifactId,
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

const copiesOfStored = new Set<string>();

function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId;
}

/** The edit `key` names as one string, in either form: a park moves a row of the old form to the
 *  new form under the same client and seq, so a copy this tab keeps in memory and the row
 *  IndexedDB holds can name one edit under keys of two forms. */
function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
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
function memoryDocumentRows(artifactId: string): PendingRow[] {
  return [...(memoryRows.get(artifactId) ?? [])].sort(
    (left, right) => left.clientId - right.clientId || left.seq - right.seq
  );
}

/** `stored`, the rows IndexedDB holds, each marked parked where this tab keeps its edit in memory
 *  as a row that parks, since no admission of this tab sends it, then each of `inMemory` whose
 *  edit no stored row holds, of those the rows that show to `login`: the person sees each edit
 *  once, as the stored row. A copy marks its stored row parked whatever login the copy names,
 *  since the admission of this tab sets that row aside for any login (`parkedInMemory`). */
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
 *  of an edit IndexedDB may hold (`copiesOfStored`) goes only once IndexedDB has deleted the rows:
 *  while its stored row may stay, the copy is what keeps the next admission of this tab from
 *  sending it, so a Discard of such an edit whose delete or open the browser refuses removes
 *  nothing and rejects. */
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
  }).then((deleted) => {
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
 * `localStorage` stays, now the new row's, until the new row goes (`keepUnloadRowInMemory`). A
 * copy a refusal kept in memory of an edit IndexedDB may hold (`copiesOfStored`) is no row of
 * its own: the edit's new copy is stored in IndexedDB, from the stored row where IndexedDB holds
 * one and from the memory copy where it does not, and the memory copy goes only once that
 * transaction commits. Where IndexedDB does not open, such a copy stays and the Apply rejects.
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
  const editOf = (row: PendingRow): string => editText([row.artifactId, row.clientId, row.seq]);
  // The copy a refusal kept in this tab's memory of each named edit, in either form.
  const refusalCopies = new Map<string, MemoryRow>();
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
  }).then((stored) => {
    if (refusalCopies.size === 0) return;
    if (!stored) throw new Error("IndexedDB refused to open.");
    for (const edit of refusalCopies.keys()) copiesOfStored.delete(edit);
    for (const artifactId of documents) {
      forgetMemoryRows(artifactId, (row) => refusalCopies.get(editOf(row)) === row);
      // A count read since the Apply was asked for holds the copies just dropped.
      announce(artifactId, undefined, Promise.resolve());
    }
  });
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
