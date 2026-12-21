/**
 * The edits a browser made to a live document that the server has not yet said it applied, kept
 * in IndexedDB so a reload does not lose them. Each database holds every document's rows in one
 * object store keyed `[artifactId, clientId, seq]` (version 1, the shape it was created with):
 * each tab writes under its own document's client id, so no tab overwrites another's rows, and
 * `seq` counts that client's edits in the order it made them. `pending-sync.ts` decides what is
 * recorded and when a row is cleared.
 *
 * This release writes its rows to a database of its own (`DATABASE`), which no build before it
 * opens, so a reload onto the previous release's page during a rollback never restores an edit it
 * cannot read. It still reads the database of the previous release's page (`PREVIOUS_DATABASE`)
 * at the same version, and restores and sends that page's rows as it does its own; there it adds
 * no row and raises no version, since that page's Inbox lists every row of it with a Discard and a
 * raised version would lock that page out of it, and it changes a row only as that page does: it
 * deletes a row the server acknowledged or the person discarded, and marks a refused row as one
 * that parks, in that page's row form.
 *
 * Two forms of row share a store. legion-envoy-v36.7.0's pages key a row by the document's id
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
 * cannot send: the person's Discard (`discardPendingEdits`) and a row the server acknowledged
 * (`clear` and `clearThrough` for the tab's own rows, `drop` for a row a restore sent) are the
 * only deletes.
 *
 * A row is ordinary, one edit as the browser made it, unless its `kind` names it a recovery row:
 * the document a page held when the server refused one of its updates, without the refused
 * content and what depends on it. The rows that hold that content park in the transaction that
 * stores the recovery row (`pending-sync.ts`, `refused`), each in this release's database naming
 * what held creation where the refusal was the creation hold's (`held`). This tab keeps rows in
 * memory, per document, for as long as it lives: every row of a browser that cannot open
 * IndexedDB (`memoryPendingEdits`), which the first store of this tab that opens IndexedDB takes
 * in where its login may see the row and the row does not park (`openPendingEdits`), and each row
 * of refused content that a refusal could not park in IndexedDB, which parks there
 * (`keepInMemory`). It keeps apart, too, a recovery update that no store took, for the document's
 * next writable admission in this tab (`keepRecoveryInMemory`).
 */

import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";
import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import { announce, type Follower, listen } from "./pending-notices";

/** This release's database, where it writes every row. */
const DATABASE = "dispatch-pending-rows";
/** The previous release's database, which this release reads and changes as that release does. */
const PREVIOUS_DATABASE = "dispatch-pending-edits";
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
  /** What held creation, where the row parked at a refusal because creation of the document's
   *  first widened content was held. Only this release's database holds it: a row of the
   *  previous release's keeps that release's form. */
  held?: CreationHoldShown;
}

/** A row a refusal parks, and what held creation where the refusal was the creation hold's. */
export interface ParkedRow {
  key: PendingKey;
  held?: CreationHoldShown | undefined;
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
  /** What held creation where the row parked at a hold refusal; absent for any other row. */
  held?: CreationHoldShown | undefined;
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
  /** Appends `update` as this client's next row. The sequence number is assigned at once;
   * `written` settles when the row is stored. */
  record(update: Uint8Array): { seq: number; written: Promise<void> };
  /** Deletes this client's row at exactly `seq`. */
  clear(seq: number): Promise<void>;
  /** Deletes this client's rows at `seq` and below. */
  clearThrough(seq: number): Promise<void>;
  /** The rows this document holds that this store can send, from any client, in either form and
   * in either database, in IndexedDB key order in each: rows of this store's login or of none,
   * that do not park, written at this store's own count of the document's deletes. A row written
   * at a lower count is kept and not returned, and one written at a higher one is left to the tab
   * that wrote it. */
  restoreRows(): Promise<readonly RestoredEdit[]>;
  /** Deletes exactly the rows `keys` names, in either database. */
  drop(keys: readonly PendingKey[]): Promise<void>;
  /** In one transaction of this release's database, created at the call: marks each row `park`
   * names that is still stored as one that parks (as `park` does), naming what held creation where
   * `park` names it, and appends each of `add` as this client's next row; once that transaction
   * commits, marks the rows `park` names in the previous release's database in one transaction of
   * its own, in that release's form. Each database holds every change asked of it or, should its
   * transaction fail, none, and the answer rejects where either failed. */
  replace(change: { park: readonly ParkedRow[]; add: readonly NewPendingRow[] }): Promise<void>;
  /** Marks each row `keys` names that is still stored as one that parks, in one transaction of
   * each database, and moves each such row of the old form to the new form in it. */
  park(keys: readonly PendingKey[]): Promise<void>;
  /** Moves each row `keys` names that is still stored in the old form to the new form, in one
   * transaction of each database, so no path of v36.7.0 reaches it any longer, and answers the key
   * each row is stored under after it, in the order of `keys`: undefined for a row no longer
   * stored, or one that parks by then, which no page sends and which is not moved. */
  adopt(keys: readonly PendingKey[]): Promise<(PendingKey | undefined)[]>;
  /** The rows this document holds for this store's reader, from every client, those this tab keeps
   * in memory that the reader keeps and cannot send among them (`PendingTally`). The first tally
   * reads them; the store then keeps the count, changed by its own records and clears, until
   * something it does not follow changes the rows - its drop or park, a write it refused, a write
   * of another store of this tab or of another tab, a row this tab keeps in memory, or `refresh`. */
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

function keptRow(row: PendingRow): KeptRow {
  return {
    at: row.at,
    clientId: row.clientId,
    deletes: row.deletes,
    document: row.document,
    key: [row.artifactId, row.clientId, row.seq],
    login: row.login,
    parked: row.parked === true,
    held: row.held,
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

/** The row under `key` holding `update`, recorded now: it names `deleteCount` and what `writer`
 *  names, each only where it is defined. */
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

/** Asks `store` to mark each row `rows` names that is still stored as one that parks, moving each
 *  such row of the old form to the new form, and, where `writesHold`, naming what held creation
 *  where `rows` names it. */
function parkRows(store: IDBObjectStore, rows: readonly ParkedRow[], writesHold: boolean): void {
  eachStoredRow(
    store,
    rows.map((row) => row.key),
    (row, key, index) => {
      const held = writesHold ? rows[index]?.held : undefined;
      const parked: PendingRow = { ...row, parked: true, ...(held === undefined ? {} : { held }) };
      if (row.artifactId.startsWith(NEW_FORM)) {
        store.put(parked);
        return;
      }
      moveToNewForm(store, key, parked);
    }
  );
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

/** Every row of one document, both forms, in one read-only transaction, in key order. */
async function readDocumentRows(database: IDBDatabase, artifactId: string): Promise<PendingRow[]> {
  const store = database.transaction(STORE, "readonly").objectStore(STORE);
  const forms = await Promise.all(
    documentRanges(artifactId).map((range) => settled(store.getAll(range)))
  );
  return forms.flat() as PendingRow[];
}

const REFUSED = "Edits typed in a document will not survive a reload: IndexedDB refused";

/** The database `name`, or `undefined` when this browser has no IndexedDB or refuses to open it (a
 * private window, a storage policy, a quota error). */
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

/** Runs `use` over the databases the browser opens, the previous release's first, closing them
 *  after, with whether both opened; answers `none` where neither does. */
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

/** A row's key as one string, for the count's map. */
function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
}

/**
 * Opens the store of one document's rows for the tab whose Yjs client is `clientId`, over this
 * release's database and, where the browser opens it, the previous release's. Each row it records
 * goes to this release's database and names `deleteCount`, the count of the document's deletes
 * the tab's connection carries (`ConnectionCallbacks.deleteCount`), and names none when that is
 * undefined, and what `writer` names: the signed-in login and the document. It reads the rows of
 * that login and of none in both databases, and holds every row it restores to that count
 * (`restoreRows`). As it opens, it takes into IndexedDB the rows a store in memory of this tab
 * left of the document that its login may see and that do not park (`storeMemoryRows`), so its
 * writable admission restores and sends them as stored rows.
 */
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

  // The tally's count, kept in memory from one read of the document's rows, this tab's kept rows
  // in memory among them (`PendingCount`), and changed by this store's own records and clears as
  // each is asked for, the order IndexedDB runs their transactions in. Undefined where the next
  // tally reads the document again: before the first, and once something this store does not
  // follow changed the rows - a drop or a park, a write the store refused, another writer's change
  // (`announce`), or an admission (`refresh`) - and for as long as the last read held a row of
  // v36.7.0's form, whose tabs announce nothing.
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
  // write fails, since the count may hold a change the store never made.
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
        // Its transaction is created here, before the first await: every change asked for after
        // this line is one the read does not see, and goes to `sinceRead`. It reads the rows of
        // every login, as the lists do: the login filter runs once this tab's copies are matched
        // to them (`withMemoryRows`).
        const rows = documentRows();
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
          parkRows(store, park, true);
          for (const { kind, update } of add) {
            store.add(nextRow(update, kind));
          }
        }).then(() => writePrevious((store) => parkRows(store, park, false)))
      );
    },
    park(keys) {
      forget();
      return written(
        writeBoth((store) =>
          parkRows(
            store,
            keys.map((key) => ({ key })),
            false
          )
        )
      );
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

/** The rows this tab keeps in memory, by artifact, for as long as it lives: what a page with no
 * IndexedDB keeps through a teardown and the admission after it, until a store of this tab opens
 * IndexedDB and takes them in (`storeMemoryRows`), and the rows of refused content a refusal could
 * not park in IndexedDB (`keepInMemory`). A reload loses them, as it loses every unsent edit of a
 * page with no IndexedDB. */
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

/** The edit `key` names as one string, in either form: a park moves a row of the old form to the
 *  new form under the same client and seq, so a copy this tab keeps in memory and the row
 *  IndexedDB holds can name one edit under keys of two forms. */
function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
}

/**
 * Keeps each of `rows`, under its key, in this tab's memory as a row of document `artifactId`
 * that parks: no page sends it, the person can read and discard it, and a reload loses it. An
 * edit this tab already keeps is left as it is. Each row names `deleteCount` and what `writer`
 * names, as `openPendingEdits` writes them, and each store of the document reads its rows again.
 * `mayBeStored` says whether IndexedDB may hold the same edit, unparked, as it may unless the
 * edit's write failed: the writable admission of a page of this tab parks that row and does not
 * send it (`parkedInMemory`), and a Discard drops the copy only once IndexedDB has deleted the
 * row (`copiesOfStored`). `held` names what held creation where the refusal was the creation
 * hold's.
 */
export function keepInMemory(
  artifactId: string,
  rows: readonly {
    key: PendingKey;
    update: Uint8Array;
    kind?: PendingRowKind;
    mayBeStored: boolean;
    held?: CreationHoldShown | undefined;
  }[],
  deleteCount: number | undefined,
  writer: RowWriter
): Promise<void> {
  const kept = memoryRows.get(artifactId) ?? [];
  const known = new Set(kept.map((row) => editText([row.artifactId, row.clientId, row.seq])));
  for (const { key, update, kind, mayBeStored, held } of rows) {
    const edit = editText(key);
    if (known.has(edit)) {
      continue;
    }
    known.add(edit);
    if (mayBeStored) {
      copiesOfStored.add(edit);
    }
    kept.push({
      ...newRow(key, update, kind, deleteCount, writer),
      parked: true,
      ...(held === undefined ? {} : { held }),
    });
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
 * change elsewhere only by another store of this tab, a row a refusal keeps in memory
 * (`keepInMemory`), a store of IndexedDB of this tab that takes them in as it opens
 * (`openPendingEdits`) or the person's Discard, and it hears of those changes as an IndexedDB store
 * does (`announce`).
 */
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
  const parkIn = (parked: readonly ParkedRow[]): void => {
    memoryRows.set(
      artifactId,
      rowsOf().map((row) => {
        const named = parked.find((each) => sameKey(row, each.key));
        if (named === undefined) return row;
        return { ...row, parked: true, ...(named.held === undefined ? {} : { held: named.held }) };
      })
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
      parkIn(keys.map((key) => ({ key })));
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

/** The rows of `stored`, the rows IndexedDB holds of every login, and of `inMemory`, the rows this
 *  tab keeps in memory, merged, each edit once, and then of those merged rows the ones that show
 *  to `login`. A stored row whose edit this tab keeps in memory as a row that parks is marked
 *  parked, since no admission of this tab sends it, and stands for that edit: the person sees each
 *  edit once, as the stored row, and a row of memory stands for an edit no stored row holds. A copy
 *  marks its stored row parked whatever login the copy names, since the admission of this tab sets
 *  that row aside for any login (`parkedInMemory`), and the merged row then shows to the login the
 *  stored row names. */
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

/** The rows `read` reads from each database IndexedDB opens, in key order across both, and
 *  whether a read failed once IndexedDB opened, as it does on a backing store that fails: then it
 *  answers no stored row, so the lists show this tab's rows in memory alone and say the stored
 *  rows could not be read. */
function readStored(
  read: (database: IDBDatabase) => Promise<PendingRow[]>
): Promise<{ stored: PendingRow[]; unread: boolean }> {
  return withDatabases({ stored: [], unread: false }, async (databases) => {
    try {
      const stored = (await Promise.all(databases.map(read))).flat().sort(inKeyOrder);
      return { stored, unread: false };
    } catch (error) {
      console.error("Could not read the browser's stored document edits", error);
      return { stored: [], unread: true };
    }
  });
}

/** Every document whose rows show to `login`, each once with those rows, in either form and
 *  either database, those this tab keeps in memory among them, each edit once; and `unread`,
 *  whether IndexedDB refused the read, in which case the documents are those of this tab's rows in
 *  memory alone. */
export async function listKeptDocuments(
  login: string | undefined
): Promise<{ documents: { artifactId: string; rows: KeptRow[] }[]; unread: boolean }> {
  const { stored, unread } = await readStored(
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
  return {
    documents: [...byDocument].map(([artifactId, kept]) => ({ artifactId, rows: kept })),
    unread,
  };
}

/** The rows of document `artifactId` that show to `login`, in either form and either database and
 *  whatever their state, in key order in each, those this tab keeps in memory among them, each
 *  edit once; and `unread`, whether IndexedDB refused the read, in which case the rows are this
 *  tab's rows in memory alone. */
export async function readKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<{ rows: KeptRow[]; unread: boolean }> {
  const { stored, unread } = await readStored((database) => readDocumentRows(database, artifactId));
  return {
    rows: withMemoryRows(stored, memoryDocumentRows(artifactId), login).map(keptRow),
    unread,
  };
}

/** Deletes the row of each edit `keys` names in IndexedDB, in one transaction of each database
 *  (`deleteEdits`), and the row this tab keeps in memory of it, in either form: the person's
 *  Discard, the only removal of a kept row. A copy a refusal kept of an edit IndexedDB may hold
 *  (`copiesOfStored`) goes only once IndexedDB has deleted the rows: while its stored row may
 *  stay, the copy is what keeps the next admission of this tab from sending it, so a Discard of
 *  such an edit whose delete or open the browser refuses removes nothing and rejects. A Discard
 *  where the browser refuses to open either database deletes nothing in IndexedDB, so it removes
 *  the rows of this tab's memory and resolves only where this tab's memory holds every edit it
 *  names in a row IndexedDB cannot hold; otherwise it removes nothing and rejects. */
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
