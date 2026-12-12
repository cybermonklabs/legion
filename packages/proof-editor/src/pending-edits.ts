/**
 * The edits a browser made to a live document that the server has not yet said it applied, kept
 * in IndexedDB so a reload does not lose them. One database for every document, one object store
 * of rows keyed `[artifactId, clientId, seq]`: each tab writes under its own document's client id,
 * so no tab overwrites another's rows, and `seq` counts that client's edits in the order it made
 * them. `pending-sync.ts` decides what is recorded and when a row is cleared.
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
  /** Every row this document holds, from any client, in IndexedDB key order. */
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

/** The row of `clientId` at `seq` that holds `update`, recorded now. */
function newRow(
  artifactId: string,
  clientId: number,
  seq: number,
  update: Uint8Array,
  kind: PendingRowKind | undefined
): PendingRow {
  const row: PendingRow = { artifactId, at: Date.now(), clientId, seq, update };
  if (kind !== undefined) {
    row.kind = kind;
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

export async function openPendingEdits(
  artifactId: string,
  clientId: number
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
    return newRow(artifactId, clientId, seq, update, kind);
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
      const rows = (await settled(
        database.transaction(STORE, "readonly").objectStore(STORE).getAll(documentRange(artifactId))
      )) as PendingRow[];
      return rows.map(restored);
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

function sameKey(row: PendingRow, key: PendingKey): boolean {
  return row.clientId === key[1] && row.seq === key[2];
}

/**
 * A store of the same rows in memory, for a browser that cannot open IndexedDB. It keeps the
 * order and the answers of an IndexedDB store, and each of its writes is done when it returns.
 */
export function memoryPendingEdits(artifactId: string, clientId: number): PendingEdits {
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
    const added = newRow(artifactId, clientId, seq, update, kind);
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
      return [...rowsOf()]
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

/** Deletes every row a document holds, from every client: the server said the document is gone. */
export async function deletePendingEdits(artifactId: string): Promise<void> {
  memoryRows.delete(artifactId);
  const database = await openDatabase();
  if (database === undefined) {
    return;
  }
  try {
    const transaction = database.transaction(STORE, "readwrite");
    transaction.objectStore(STORE).delete(documentRange(artifactId));
    await committed(transaction);
  } finally {
    database.close();
  }
}
