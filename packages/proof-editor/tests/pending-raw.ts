/**
 * The pending-edit store as legion-envoy-v36.7.0's pages reach it, read and written below
 * `../src/pending-edits.ts`: the same database and object store at the same version, rows of the
 * old form keyed `[artifactId, clientId, seq]`, and that build's only reads, which all go through
 * one document's range (its `documentRange`). The suites write v36.7.0's rows and run its deletes
 * with these, so what they hold of that build never comes from the code under test.
 */

import { newFormKey } from "../src/pending-edits";

const DATABASE = "dispatch-pending-edits";
const STORE = "edits";

/** A row as v36.7.0 writes it: no count of the document's deletes, no login, no name. */
export interface OldFormRow {
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  at: number;
}

function open(): Promise<IDBDatabase> {
  const { promise, resolve, reject } = Promise.withResolvers<IDBDatabase>();
  const request = indexedDB.open(DATABASE, 1);
  request.onupgradeneeded = () => {
    request.result.createObjectStore(STORE, { keyPath: ["artifactId", "clientId", "seq"] });
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

async function inTransaction<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => IDBRequest<T> | undefined
): Promise<T | undefined> {
  const database = await open();
  try {
    const transaction = database.transaction(STORE, mode);
    const request = run(transaction.objectStore(STORE));
    const { promise, resolve, reject } = Promise.withResolvers<T | undefined>();
    transaction.oncomplete = () => resolve(request?.result);
    transaction.onerror = () => reject(transaction.error);
    transaction.onabort = () => reject(transaction.error ?? new Error("IndexedDB aborted"));
    return await promise;
  } finally {
    database.close();
  }
}

/** v36.7.0's every key of one document (`documentRange`). */
function v36DocumentRange(artifactId: string): IDBKeyRange {
  return IDBKeyRange.bound([artifactId], [artifactId, []]);
}

/** Stores `row` as a v36.7.0 tab does. */
export async function putOldFormRow(row: OldFormRow): Promise<void> {
  await inTransaction("readwrite", (store) => store.add(row));
}

/** Stores a row of this build's form straight in the store, as another tab of this build does,
 *  under `artifactId`'s client `clientId` at `seq`: a store this tab holds open knows nothing of
 *  it. */
export async function putNewFormRow(row: {
  artifactId: string;
  at: number;
  clientId: number;
  seq: number;
  update: Uint8Array;
}): Promise<void> {
  const [storedId, clientId, seq] = newFormKey(row.artifactId, row.clientId, row.seq);
  await inTransaction("readwrite", (store) =>
    store.add({ artifactId: storedId, at: row.at, clientId, seq, update: row.update })
  );
}

/** What v36.7.0's page does to a document's rows when its admission read answers 404
 *  `ARTIFACT_NOT_FOUND` (`deletePendingEdits`): one delete of the document's range. */
export async function deleteAsV36(artifactId: string): Promise<void> {
  await inTransaction("readwrite", (store) => store.delete(v36DocumentRange(artifactId)));
}

/** How many rows v36.7.0's reads of the document reach (its `count`, `getAll`, `openCursor`). */
export async function v36Reach(artifactId: string): Promise<number> {
  return (
    (await inTransaction("readonly", (store) => store.count(v36DocumentRange(artifactId)))) ?? 0
  );
}

/** Every row the store holds for `artifactId`, in either form, as stored, in key order. */
export async function storedRowsOf(artifactId: string): Promise<Record<string, unknown>[]> {
  const newForm = newFormKey(artifactId, 0, 0)[0];
  const rows = (await inTransaction("readonly", (store) => store.getAll())) ?? [];
  return (rows as Record<string, unknown>[]).filter(
    (row) => row.artifactId === artifactId || row.artifactId === newForm
  );
}

/** Deletes every row the store holds for `artifactId`, in either form, below the code under test:
 *  what a browser's clearing of the site's data leaves of the document. */
export async function deleteStoredRowsOf(artifactId: string): Promise<void> {
  const newForm = newFormKey(artifactId, 0, 0)[0];
  await inTransaction("readwrite", (store) => {
    store.delete(v36DocumentRange(artifactId));
    store.delete(v36DocumentRange(newForm));
    return undefined;
  });
}
