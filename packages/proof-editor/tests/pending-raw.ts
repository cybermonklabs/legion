import { newFormKey } from "../src/pending-rows";

/** The database the previous release's pages and v36.7.0's keep their rows in. */
export const PREVIOUS_DATABASE = "dispatch-pending-edits";
/** The database this release's pages keep their rows in. */
export const ROWS_DATABASE = "dispatch-pending-rows";
const STORE = "edits";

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

function v36DocumentRange(artifactId: string): IDBKeyRange {
  return IDBKeyRange.bound([artifactId], [artifactId, []]);
}

export async function putOldFormRow(row: OldFormRow): Promise<void> {
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) => store.add(row));
}

/** Stores `row`, as it is, in the previous release's database, as a page of that release wrote
 *  it. */
export async function putPreviousReleaseRow(row: Record<string, unknown>): Promise<void> {
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) => store.add(row));
}

export async function putNewFormRow(row: {
  artifactId: string;
  at: number;
  clientId: number;
  seq: number;
  update: Uint8Array;
}): Promise<void> {
  const [storedId, clientId, seq] = newFormKey(row.artifactId, row.clientId, row.seq);
  await inTransaction(ROWS_DATABASE, "readwrite", (store) =>
    store.add({ artifactId: storedId, at: row.at, clientId, seq, update: row.update })
  );
}

export async function deleteAsV36(artifactId: string): Promise<void> {
  await inTransaction(PREVIOUS_DATABASE, "readwrite", (store) =>
    store.delete(v36DocumentRange(artifactId))
  );
}

export async function v36Reach(artifactId: string): Promise<number> {
  return (
    (await inTransaction(PREVIOUS_DATABASE, "readonly", (store) =>
      store.count(v36DocumentRange(artifactId))
    )) ?? 0
  );
}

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

export async function allRowsIn(name: string): Promise<Record<string, unknown>[]> {
  return ((await inTransaction(name, "readonly", (store) => store.getAll())) ?? []) as Record<
    string,
    unknown
  >[];
}

export async function storedRowsOf(artifactId: string): Promise<Record<string, unknown>[]> {
  const key = (row: Record<string, unknown>) =>
    [row.artifactId, row.clientId, row.seq] as [string, number, number];
  return [
    ...(await storedRowsIn(PREVIOUS_DATABASE, artifactId)),
    ...(await storedRowsIn(ROWS_DATABASE, artifactId)),
  ].sort((left, right) => indexedDB.cmp(key(left), key(right)));
}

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
