/**
 * The pending-edit store's two databases read and written below `../src/pending-edits.ts`: the
 * previous release's, `dispatch-pending-edits`, as that release's pages and legion-envoy-v36.7.0's
 * reach it, and this release's own, `dispatch-pending-rows`, each with one object store of rows
 * keyed `[artifactId, clientId, seq]` at version 1. v36.7.0's rows are of the old form, and that
 * build's only reads all go through one document's range (its `documentRange`). The suites write
 * those builds' rows and run their deletes with these, so what they hold of those builds never
 * comes from the code under test.
 */

import { newFormKey } from "../src/pending-edits";

/** The database the previous release's pages and v36.7.0's keep their rows in. */
export const PREVIOUS_DATABASE = "dispatch-pending-edits";
/** The database this release's pages keep their rows in. */
export const ROWS_DATABASE = "dispatch-pending-rows";
const STORE = "edits";

/** A row as v36.7.0 writes it: no count of the document's deletes, no login, no name. */
export interface OldFormRow {
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  at: number;
}

function open(name: string): Promise<IDBDatabase> {
  const { promise, resolve, reject } = Promise.withResolvers<IDBDatabase>();
  const request = indexedDB.open(name, 1);
  request.onupgradeneeded = () => {
    request.result.createObjectStore(STORE, { keyPath: ["artifactId", "clientId", "seq"] });
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => reject(request.error);
  return promise;
}

async function inTransaction<T>(
  name: string,
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => IDBRequest<T> | undefined
): Promise<T | undefined> {
  const database = await open(name);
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
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) => store.add(row));
}

/** Stores `row`, as it is, in the previous release's database, as a page of that release wrote
 *  it. */
export async function putPreviousReleaseRow(row: Record<string, unknown>): Promise<void> {
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) => store.add(row));
}

/** What v36.7.0's page does to a document's rows when its admission read answers 404
 *  `ARTIFACT_NOT_FOUND` (`deletePendingEdits`): one delete of the document's range. */
export async function deleteAsV36(artifactId: string): Promise<void> {
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) =>
    store.delete(v36DocumentRange(artifactId))
  );
}

/** How many rows v36.7.0's reads of the document reach (its `count`, `getAll`, `openCursor`). */
export async function v36Reach(artifactId: string): Promise<number> {
  return (
    (await inTransaction(PREVIOUS_DATABASE, "readonly", (store) =>
      store.count(v36DocumentRange(artifactId))
    )) ?? 0
  );
}

/** Every row database `name` holds for `artifactId`, in either form, as stored, in key order. */
export async function storedRowsIn(
  name: string,
  artifactId: string
): Promise<Record<string, unknown>[]> {
  const newForm = newFormKey(artifactId, 0, 0)[0];
  const rows = (await inTransaction(name, "readonly", (store) => store.getAll())) ?? [];
  return (rows as Record<string, unknown>[]).filter(
    (row) => row.artifactId === artifactId || row.artifactId === newForm
  );
}

/** Every row database `name` holds, in any key form, as stored. */
export async function allRowsIn(name: string): Promise<Record<string, unknown>[]> {
  return ((await inTransaction(name, "readonly", (store) => store.getAll())) ?? []) as Record<
    string,
    unknown
  >[];
}

/** Every row the store holds for `artifactId`, in either form and either database, as stored, in
 *  key order across both databases, as the store reads them. */
export async function storedRowsOf(artifactId: string): Promise<Record<string, unknown>[]> {
  const key = (row: Record<string, unknown>) =>
    [row.artifactId, row.clientId, row.seq] as [string, number, number];
  return [
    ...(await storedRowsIn(PREVIOUS_DATABASE, artifactId)),
    ...(await storedRowsIn(ROWS_DATABASE, artifactId)),
  ].sort((left, right) => indexedDB.cmp(key(left), key(right)));
}

/** Deletes every row the store holds for `artifactId`, in either form and either database, below
 *  the code under test: what a browser's clearing of the site's data leaves of the document. */
export async function deleteStoredRowsOf(artifactId: string): Promise<void> {
  const newForm = newFormKey(artifactId, 0, 0)[0];
  for (const name of [PREVIOUS_DATABASE, ROWS_DATABASE]) {
    await inTransaction(name, "readwrite", (store) => {
      store.delete(v36DocumentRange(artifactId));
      store.delete(v36DocumentRange(newForm));
      return undefined;
    });
  }
}

/** The version of each database the browser holds, by name. */
export async function databaseVersions(): Promise<Record<string, number>> {
  const versions: Record<string, number> = {};
  for (const { name, version } of await indexedDB.databases()) {
    if (name !== undefined && version !== undefined) versions[name] = version;
  }
  return versions;
}
