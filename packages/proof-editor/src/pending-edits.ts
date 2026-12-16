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
 * forms. A row of the old form that parks moves to the new form as it is marked (`park`).
 *
 * A row names the count of the document's deletes its tab's connection carried when it wrote the
 * row (`deletes`), absent on a row of the old form, which reads as count 0. A row stamped below the
 * document's count was written before its last delete; it is kept, never sent. A row of this
 * build also names the login that typed it and the document it was typed in, as the page named
 * them. A row with a login is restored, counted and shown for that login alone; a row with none,
 * as v36.7.0's tabs write, for whoever is signed in. No path of this module deletes a row it
 * cannot send: the person's Discard (`discardPendingEdits`), a row the server acknowledged
 * (`clear`, `clearThrough`) and a row a writable restore applied (`drop`) are the only deletes.
 */

import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";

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

interface PendingRow {
  /** The document's id, behind `NEW_FORM` in this build's form. */
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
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
  /** Appends `update` as this client's next row. The sequence number is assigned at once;
   * `written` settles when the row is stored. */
  record(update: Uint8Array): { seq: number; written: Promise<void> };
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
  /** Marks each row `keys` names that is still stored as one that parks, in one transaction, and
   * moves each such row of the old form to the new form in it. */
  park(keys: readonly PendingKey[]): Promise<void>;
  /** The rows this document holds for this store's reader, from every client (`PendingTally`).
   * The first tally reads them; the store then keeps the count, changed by its own records and
   * clears, until something it does not follow changes the rows - its drop or park, a write it
   * refused, a write of another store of this tab or of another tab, or `refresh`. */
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

/** Whether a reader at `deleteCount` keeps a row it can see but never sends it. The view of kept
 *  rows groups them by which of the two it is (`features/kept-edits/kept-rows.ts`). */
export function keptUnsent(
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

/** The channel a tab's stores tell every other tab's on that a document's rows changed. */
const CHANNEL = "dispatch-pending-edits";

/** What a store of this tab does when another writer changes its document's rows: it forgets its
 *  count at once, and hears of the change once the writes in flight have settled. */
interface Follower {
  /** Lets go of the count, so the next tally reads the rows. Called as the change is asked for. */
  forget: () => void;
  /** Tells the store's page to report again. Called once for a burst of writes. */
  notify: () => void;
}

/** This tab's stores of each document. */
const listening = new Map<string, Set<Follower>>();

/** The writes of each document this tab has announced and not yet seen settle, and the followers
 *  owed a notice for them: a person typing offline writes a row for each keystroke, and a
 *  follower told of each would read every row of the document that many times. */
const bursts = new Map<string, { writes: number; owed: Set<Follower> }>();

/** This tab's end of `CHANNEL`, open while a store listens. A channel delivers nothing it posts
 *  to itself, so this tab hears each change of another tab once. */
let channel: BroadcastChannel | undefined;

/** Calls `follower.forget` as another writer changes `artifactId`'s rows and `follower.notify`
 *  once that writer's burst has settled; answers the call that stops it. */
function listen(artifactId: string, follower: Follower): () => void {
  let stores = listening.get(artifactId);
  if (stores === undefined) {
    stores = new Set();
    listening.set(artifactId, stores);
  }
  stores.add(follower);
  if (channel === undefined && typeof BroadcastChannel === "function") {
    channel = new BroadcastChannel(CHANNEL);
    channel.onmessage = (event: MessageEvent) => {
      const told = (event.data as { artifactId?: unknown } | null)?.artifactId;
      if (typeof told !== "string") return;
      // The tab that posts it does so once its burst has settled, so this is one notice a burst.
      for (const other of listening.get(told) ?? []) {
        other.forget();
        other.notify();
      }
    };
    // A test process, or a page, ends whether or not this channel is open.
    (channel as { unref?: () => void }).unref?.();
  }
  const held = stores;
  return () => {
    held.delete(follower);
    bursts.get(artifactId)?.owed.delete(follower);
    if (held.size === 0) listening.delete(artifactId);
    if (listening.size === 0 && channel !== undefined) {
      channel.close();
      channel = undefined;
    }
  };
}

/**
 * Tells this tab's other stores of `artifactId` that its rows change: each forgets its count at
 * once, so a tally after this change reads the rows again, and hears of the change once every
 * write this tab has in flight for the document has settled, whether or not each was made. Every
 * other tab hears then too, in one message. `except` is the writing store itself.
 */
function announce(artifactId: string, except: Follower | undefined, done: Promise<void>): void {
  const burst = bursts.get(artifactId) ?? { owed: new Set<Follower>(), writes: 0 };
  bursts.set(artifactId, burst);
  burst.writes += 1;
  for (const follower of listening.get(artifactId) ?? []) {
    if (follower === except) continue;
    follower.forget();
    burst.owed.add(follower);
  }
  const settled = (): void => {
    burst.writes -= 1;
    if (burst.writes > 0) return;
    bursts.delete(artifactId);
    for (const follower of burst.owed) follower.notify();
    burst.owed.clear();
    if (typeof BroadcastChannel !== "function") return;
    if (channel !== undefined) {
      channel.postMessage({ artifactId });
      return;
    }
    const once = new BroadcastChannel(CHANNEL);
    once.postMessage({ artifactId });
    once.close();
  };
  done.then(settled, settled);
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

  const write = (change: (store: IDBObjectStore) => void): Promise<void> => {
    const transaction = database.transaction(STORE, "readwrite");
    change(transaction.objectStore(STORE));
    return committed(transaction);
  };
  const readable = async (): Promise<PendingRow[]> =>
    (await readDocumentRows(database, artifactId)).filter((row) => visibleTo(row, writer.login));

  // The tally's count, kept in memory from one read of the document's rows (`PendingCount`) and
  // changed by this store's own records and clears as each is asked for, the order IndexedDB runs
  // their transactions in. Undefined where the next tally reads the document again: before the
  // first, and once something this store does not follow changed the rows - a drop or a park, a
  // write the store refused, another store's write (`announce`), or an admission (`refresh`) -
  // and for as long as the last read held a row of v36.7.0's form, whose tabs announce nothing.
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
    record(update) {
      seq += 1;
      const row: PendingRow = {
        artifactId: storedId,
        at: Date.now(),
        clientId,
        seq,
        update,
        ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
        ...(writer.login === undefined ? {} : { login: writer.login }),
        ...(writer.document === undefined ? {} : { document: writer.document }),
      };
      const key = keyText([storedId, clientId, seq]);
      change((counted) => counted.add(key, { at: row.at, kept: keptUnsent(row, deleteCount) }));
      return { seq, written: written(write((store) => store.add(row))) };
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
        .map(
          (row): RestoredEdit => ({
            at: row.at,
            key: [row.artifactId, row.clientId, row.seq],
            update: row.update,
          })
        );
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
    park(keys) {
      forget();
      return written(
        write((store) => {
          for (const key of keys) {
            const found = store.get(key);
            found.onsuccess = () => {
              const row = found.result as PendingRow | undefined;
              if (row === undefined) {
                return;
              }
              if (row.artifactId.startsWith(NEW_FORM)) {
                store.put({ ...row, parked: true });
                return;
              }
              store.delete(key);
              // `add`, never `put`: a key of the new form already taken aborts the move and leaves
              // the row where it was, rather than overwrite another row.
              store.add({ ...row, artifactId: NEW_FORM + row.artifactId, parked: true });
            };
          }
        })
      );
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

/** Every document whose rows show to `login`, each once with those rows, in either form. */
export function listKeptDocuments(
  login: string | undefined
): Promise<{ artifactId: string; rows: KeptRow[] }[]> {
  return withDatabase([], async (database) => {
    const rows = (await settled(
      database.transaction(STORE, "readonly").objectStore(STORE).getAll()
    )) as PendingRow[];
    const byDocument = new Map<string, KeptRow[]>();
    for (const row of rows) {
      if (!visibleTo(row, login)) {
        continue;
      }
      const artifactId = row.artifactId.startsWith(NEW_FORM)
        ? row.artifactId.slice(NEW_FORM.length)
        : row.artifactId;
      const listed = byDocument.get(artifactId);
      if (listed === undefined) {
        byDocument.set(artifactId, [keptRow(row)]);
      } else {
        listed.push(keptRow(row));
      }
    }
    return [...byDocument].map(([artifactId, kept]) => ({ artifactId, rows: kept }));
  });
}

/** The rows of document `artifactId` that show to `login`, in either form and whatever their
 *  state, in key order. */
export function readKeptRows(artifactId: string, login: string | undefined): Promise<KeptRow[]> {
  return withDatabase([], async (database) =>
    (await readDocumentRows(database, artifactId))
      .filter((row) => visibleTo(row, login))
      .map(keptRow)
  );
}

/** Deletes exactly the rows `keys` names: the person's Discard, the only removal of a kept row. */
export function discardPendingEdits(keys: readonly PendingKey[]): Promise<void> {
  return withDatabase(undefined, async (database) => {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    for (const key of keys) {
      store.delete(key);
    }
    const done = committed(transaction);
    const documents = new Set(
      keys.map(([storedId]) =>
        storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId
      )
    );
    for (const artifactId of documents) {
      announce(artifactId, undefined, done);
    }
    await done;
  });
}
