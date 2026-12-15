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
  /** The rows this document holds for this store's reader, from every client (`PendingTally`). */
  tally(): Promise<PendingTally>;
  close(): void;
}

function settled<T>(request: IDBRequest<T>): Promise<T> {
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

function committed(transaction: IDBTransaction): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  transaction.oncomplete = () => resolve();
  transaction.onerror = () => reject(transaction.error);
  transaction.onabort = () => reject(transaction.error ?? new Error("IndexedDB aborted a write"));
  return promise;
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

/** Whether a reader at `deleteCount` keeps a row it can see but never sends it: a row that parks,
 *  or one written before the document's last delete the reader knows of. */
function keptUnsent(row: PendingRow, deleteCount: number | undefined): boolean {
  return row.parked === true || (deleteCount !== undefined && (row.deletes ?? 0) < deleteCount);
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
      return { seq, written: write((store) => store.add(row)) };
    },
    clear(at) {
      return write((store) => store.delete([storedId, clientId, at]));
    },
    clearThrough(through) {
      return write((store) =>
        store.delete(IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, through]))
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
      return write((store) => {
        for (const key of keys) {
          store.delete(key);
        }
      });
    },
    park(keys) {
      return write((store) => {
        for (const key of keys) {
          const read = store.get(key);
          read.onsuccess = () => {
            const row = read.result as PendingRow | undefined;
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
      });
    },
    async tally() {
      let count = 0;
      let kept = 0;
      let oldestAt: number | undefined;
      for (const row of await readable()) {
        if (keptUnsent(row, deleteCount)) {
          kept += 1;
        } else {
          count += 1;
          oldestAt = oldestAt === undefined ? row.at : Math.min(oldestAt, row.at);
        }
      }
      return { count, kept, oldestAt };
    },
    close() {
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
    await committed(transaction);
  });
}
