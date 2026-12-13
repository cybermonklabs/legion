/**
 * The edits a browser made to a live document that the server has not yet said it applied, kept
 * in IndexedDB so a reload does not lose them. One database for every document, one object store
 * of rows keyed `[artifactId, clientId, seq]`: each tab writes under its own document's client id,
 * so no tab overwrites another's rows, and `seq` counts that client's edits in the order it made
 * them. `pending-sync.ts` decides what is recorded and when a row is cleared. A row also names the
 * count of the document's deletes its tab's connection carried when it wrote the row (`deletes`):
 * the rows of a document that has been deleted since are not the document's to send, and
 * `deleteStalePendingEdits` drops them before any row is restored. No index reads the member, so
 * the store keeps the shape it was created with (version 1), and a row an earlier build wrote,
 * which has none, reads as written at count 0.
 *
 * A row is ordinary, one edit as the browser made it, unless its `kind` names it a recovery row:
 * the document a page held when the server refused one of its updates, without the refused
 * content and what depends on it (`pending-sync.ts`, `refused`). A browser that cannot open
 * IndexedDB keeps the same rows in memory instead, per document, for as long as the tab lives
 * (`memoryPendingEdits`).
 */

const DATABASE = "dispatch-pending-edits";
const STORE = "edits";

export type PendingKey = [artifactId: string, clientId: number, seq: number];

/** What a row that is not ordinary holds. A row stored without `kind` is ordinary. */
type PendingRowKind = "recovery";

interface PendingRow {
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
  /** Absent for an ordinary row. */
  kind?: PendingRowKind;
  /** The count of the document's deletes (`artifact_deletions.delete_count`) the writing connection carried;
   * absent for a row written by an earlier build, or under a server that answered no count. */
  deletes?: number;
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

export interface PendingEdits {
  /** Appends `update` as this client's next row. The sequence number is assigned at once;
   * `written` settles when the row is stored. */
  record(update: Uint8Array): { seq: number; written: Promise<void> };
  /** Deletes this client's row at exactly `seq`. */
  clear(seq: number): Promise<void>;
  /** Deletes this client's rows at `seq` and below. */
  clearThrough(seq: number): Promise<void>;
  /** The rows this document holds, from any client, in IndexedDB key order, that were written at
   * this store's own count of the document's deletes: rows written at a lower count are deleted in
   * the transaction that reads them, and rows written at a higher one are left to the tab that
   * wrote them; neither is returned. */
  restoreRows(): Promise<readonly RestoredEdit[]>;
  /** Deletes exactly the rows `keys` names. */
  drop(keys: readonly PendingKey[]): Promise<void>;
  /** Deletes exactly the rows `drop` names and appends each of `add` as this client's next row,
   * in one transaction: the store holds both changes or, should the transaction fail, neither.
   * The transaction is created at the call. */
  replace(drop: readonly PendingKey[], add: readonly NewPendingRow[]): Promise<void>;
  /** How many rows this document holds, from every client. */
  count(): Promise<number>;
  /** When the oldest row this document holds, from any client, was recorded, in milliseconds
   * since the epoch; `undefined` when it holds none. */
  oldestAt(): Promise<number | undefined>;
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

/** Every key of one document: an array key sorts before any longer array that extends it, and
 * an array sorts after every number, so `[artifactId, []]` follows every `[artifactId, n, m]`. */
function documentRange(artifactId: string): IDBKeyRange {
  return IDBKeyRange.bound([artifactId], [artifactId, []]);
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

/** The row of `clientId` at `seq` that holds `update`, recorded now at the count of the
 * document's deletes `deletes`, which a row names only where it is defined. */
function newRow(
  artifactId: string,
  clientId: number,
  seq: number,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deletes: number | undefined
): PendingRow {
  const row: PendingRow = { artifactId, at: Date.now(), clientId, seq, update };
  if (kind !== undefined) {
    row.kind = kind;
  }
  if (deletes !== undefined) {
    row.deletes = deletes;
  }
  return row;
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

/**
 * Opens the store of one document's rows for the tab whose Yjs client is `clientId`. Each row it
 * records names `deleteCount`, the count of the document's deletes the tab's connection carries
 * (`ConnectionCallbacks.deleteCount`), and names none when that is undefined. It holds every row
 * it restores to that count too (`restoreRows`).
 */
export async function openPendingEdits(
  artifactId: string,
  clientId: number,
  deleteCount?: number
): Promise<PendingEdits | undefined> {
  const database = await openDatabase();
  if (database === undefined) {
    return undefined;
  }
  const last = await settled(
    database
      .transaction(STORE, "readonly")
      .objectStore(STORE)
      .openKeyCursor(
        IDBKeyRange.bound([artifactId, clientId, 0], [artifactId, clientId, Number.MAX_VALUE]),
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
    return done;
  };
  const row = (update: Uint8Array, kind?: PendingRowKind): PendingRow => {
    seq += 1;
    return newRow(artifactId, clientId, seq, update, kind, deleteCount);
  };

  return {
    record(update) {
      const added = row(update);
      return { seq: added.seq, written: write((store) => store.add(added)) };
    },
    clear(at) {
      return write((store) => store.delete([artifactId, clientId, at]));
    },
    clearThrough(through) {
      return write((store) =>
        store.delete(IDBKeyRange.bound([artifactId, clientId, 0], [artifactId, clientId, through]))
      );
    },
    async restoreRows() {
      return (await readCurrentRows(database, artifactId, deleteCount)).map(restored);
    },
    drop(keys) {
      return write((store) => {
        for (const key of keys) {
          store.delete(key);
        }
      });
    },
    replace(drop, add) {
      return write((store) => {
        for (const key of drop) {
          store.delete(key);
        }
        for (const { kind, update } of add) {
          store.add(row(update, kind));
        }
      });
    },
    count() {
      return settled(
        database.transaction(STORE, "readonly").objectStore(STORE).count(documentRange(artifactId))
      );
    },
    oldestAt() {
      // A client's rows are recorded in the order of their sequence numbers, so its first row in
      // key order is its oldest: the cursor reads that one row of each client and skips the rest,
      // `[artifactId, clientId, []]` following every `[artifactId, clientId, seq]`.
      const { promise, resolve, reject } = Promise.withResolvers<number | undefined>();
      const request = database
        .transaction(STORE, "readonly")
        .objectStore(STORE)
        .openCursor(documentRange(artifactId));
      let oldest: number | undefined;
      request.onsuccess = () => {
        const cursor = request.result;
        if (cursor === null) {
          resolve(oldest);
          return;
        }
        const row = cursor.value as PendingRow;
        oldest = oldest === undefined ? row.at : Math.min(oldest, row.at);
        cursor.continue([artifactId, row.clientId, []]);
      };
      request.onerror = () => reject(request.error);
      return promise;
    },
    close() {
      database.close();
    },
  };
}

/** The rows of each document whose store had to be kept in memory, by artifact, for as long as
 * this tab lives: what a page with no IndexedDB keeps through a teardown and the admission after
 * it. A reload loses them, as it loses every unsent edit of such a page. */
const memoryRows = new Map<string, PendingRow[]>();

/** Deletes the rows of `artifactId` that `matches` names from the rows kept in memory. */
function dropMemoryRows(artifactId: string, matches: (row: PendingRow) => boolean): void {
  const rows = memoryRows.get(artifactId);
  if (rows !== undefined) {
    memoryRows.set(
      artifactId,
      rows.filter((row) => !matches(row))
    );
  }
}

function sameKey(row: PendingRow, key: PendingKey): boolean {
  return row.clientId === key[1] && row.seq === key[2];
}

/**
 * A store of the same rows in memory, for a browser that cannot open IndexedDB. It keeps the
 * order and the answers of an IndexedDB store, holds its rows to `deleteCount` as
 * `openPendingEdits` does, and each of its writes is done when it returns.
 */
export function memoryPendingEdits(
  artifactId: string,
  clientId: number,
  deleteCount?: number
): PendingEdits {
  const rowsOf = (): PendingRow[] => {
    let rows = memoryRows.get(artifactId);
    if (rows === undefined) {
      rows = [];
      memoryRows.set(artifactId, rows);
    }
    return rows;
  };
  const removeWhere = (matches: (row: PendingRow) => boolean): void => {
    memoryRows.set(
      artifactId,
      rowsOf().filter((row) => !matches(row))
    );
  };
  let seq = 0;
  for (const row of rowsOf()) {
    if (row.clientId === clientId) {
      seq = Math.max(seq, row.seq);
    }
  }
  const append = (update: Uint8Array, kind?: PendingRowKind): number => {
    seq += 1;
    const added = newRow(artifactId, clientId, seq, update, kind, deleteCount);
    rowsOf().push(added);
    return seq;
  };
  return {
    record(update) {
      return { seq: append(update), written: Promise.resolve() };
    },
    async clear(at) {
      removeWhere((row) => row.clientId === clientId && row.seq === at);
    },
    async clearThrough(through) {
      removeWhere((row) => row.clientId === clientId && row.seq <= through);
    },
    async restoreRows() {
      if (deleteCount === undefined) {
        return [...rowsOf()]
          .sort((left, right) => left.clientId - right.clientId || left.seq - right.seq)
          .map(restored);
      }
      // As readCurrentRows: a row of a lower count goes, and one of a higher count stays unread.
      removeWhere((row) => (row.deletes ?? 0) < deleteCount);
      return rowsOf()
        .filter((row) => (row.deletes ?? 0) === deleteCount)
        .sort((left, right) => left.clientId - right.clientId || left.seq - right.seq)
        .map(restored);
    },
    async drop(keys) {
      removeWhere((row) => keys.some((key) => sameKey(row, key)));
    },
    async replace(drop, add) {
      removeWhere((row) => drop.some((key) => sameKey(row, key)));
      for (const { kind, update } of add) {
        append(update, kind);
      }
    },
    async count() {
      return rowsOf().length;
    },
    async oldestAt() {
      const rows = rowsOf();
      return rows.length === 0 ? undefined : Math.min(...rows.map((row) => row.at));
    },
    close() {},
  };
}

/**
 * Deletes the rows a document holds, from every client: every row where `through` is undefined,
 * the server having said the document is gone or deleted and this page having read no count of
 * its deletes (`dropPendingEdits` in `connection.ts`), and otherwise the rows written at a count
 * of the document's deletes that is `through` or lower, the count this page last read. A row
 * written at a higher count was written by a tab that read the document after a restore this
 * page has not heard of, and is that tab's to send or to drop. A row that names no count, written
 * by an earlier build, reads as count 0.
 */
export async function deletePendingEdits(artifactId: string, through?: number): Promise<void> {
  if (through === undefined) {
    memoryRows.delete(artifactId);
  } else {
    dropMemoryRows(artifactId, (row) => (row.deletes ?? 0) <= through);
  }
  const database = await openDatabase();
  if (database === undefined) {
    return;
  }
  try {
    const transaction = database.transaction(STORE, "readwrite");
    const store = transaction.objectStore(STORE);
    if (through === undefined) {
      store.delete(documentRange(artifactId));
    } else {
      const request = store.openCursor(documentRange(artifactId));
      request.onsuccess = () => {
        const cursor = request.result;
        if (cursor === null) {
          return;
        }
        if (((cursor.value as PendingRow).deletes ?? 0) <= through) {
          cursor.delete();
        }
        cursor.continue();
      };
    }
    await committed(transaction);
  } finally {
    database.close();
  }
}

/**
 * The rows a document holds, from every client, in key order, that were written at the count of
 * the document's deletes `deleteCount`, the count a connection's fresh text read answered, and no
 * others. A row written at a lower count is deleted in the same transaction that reads the rows,
 * and is not returned: the document was deleted after such a row was written, so the row may hold
 * what a person typed while it was deleted, and the restore that brought the document back would
 * let a reload send it to a room. A row written at a higher count is left where it is and not
 * returned: a tab that read the document after a restore this page has not heard of wrote it,
 * against a document this page's socket does not carry the count of, and it is that tab's to send
 * or to drop. A row that names no count, written by an earlier build, reads as count 0, so it is
 * sent only where the document was never deleted. A count that is undefined, a server that
 * answers none, leaves every row and returns them all. The rows a writable admission replays are
 * read here, long after the sweep (`deleteStalePendingEdits`) ran when the connection opened, and
 * they are every other tab's: a tab that is still open at a lower count, offline, can record a
 * row after the sweep, and this rule is what keeps that row from the socket that carries the
 * row's count.
 */
async function readCurrentRows(
  database: IDBDatabase,
  artifactId: string,
  deleteCount: number | undefined
): Promise<PendingRow[]> {
  const transaction = database.transaction(STORE, "readwrite");
  const current: PendingRow[] = [];
  const request = transaction.objectStore(STORE).openCursor(documentRange(artifactId));
  request.onsuccess = () => {
    const cursor = request.result;
    if (cursor === null) {
      return;
    }
    const row = cursor.value as PendingRow;
    const written = row.deletes ?? 0;
    if (deleteCount === undefined || written === deleteCount) {
      current.push(row);
    } else if (written < deleteCount) {
      cursor.delete();
    }
    cursor.continue();
  };
  await committed(transaction);
  return current;
}

/**
 * Deletes every row a document holds, from every client, that was written at a lower count of the
 * document's deletes than `deleteCount`, the count its fresh text read answered (`readCurrentRows`
 * says why). A count that is undefined or 0 drops nothing. The connection runs it before its store
 * opens, so the store's first count of the rows it holds is of the rows that stand.
 */
export async function deleteStalePendingEdits(
  artifactId: string,
  deleteCount: number | undefined
): Promise<void> {
  if (deleteCount === undefined || deleteCount <= 0) {
    return;
  }
  dropMemoryRows(artifactId, (row) => (row.deletes ?? 0) < deleteCount);
  const database = await openDatabase();
  if (database === undefined) {
    return;
  }
  try {
    await readCurrentRows(database, artifactId, deleteCount);
  } finally {
    database.close();
  }
}
