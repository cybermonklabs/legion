import { committed, settled } from "./indexed-db";
import { PendingCount } from "./pending-count";
import {
  applyInMemory,
  discardInMemory,
  dropAppliedCopies,
  everyMemoryRow,
  memoryDocumentRows,
  onlyInTab,
  withMemoryRows,
} from "./pending-memory";
import {
  openProtectedDatabase,
  PROTECTED_EDITS,
  putUndoHistory,
  readEveryProtectedRow,
  readProtectedRows,
  splitByForm,
  UNDO_HISTORY,
  withProtectedDatabase,
  writeProtected,
} from "./pending-move-store";
import { announce, type Follower, listen } from "./pending-notices";
import {
  documentOf,
  editText,
  type KeptRow,
  keptRow,
  keptUnsent,
  keyTaken,
  keyText,
  NEW_FORM,
  newFormKey,
  newRow,
  type PendingEdits,
  type PendingKey,
  type PendingRow,
  type PendingRowKind,
  PROTECTED_FORM,
  type RecordOptions,
  type RowExtras,
  type RowWriter,
  restorable,
  restored,
  rowParks,
  sameBytes,
  visibleTo,
} from "./pending-rows";

const DATABASE = "dispatch-pending-edits";
const STORE = "edits";

function documentRanges(artifactId: string): IDBKeyRange[] {
  return [NEW_FORM + artifactId, artifactId].map((storedId) =>
    IDBKeyRange.bound([storedId], [storedId, []])
  );
}

declare global {
  interface Window {
    __dispatchAbortPagehideWrite?: boolean;
  }
}

let pageHiding = false;

export function setPageHiding(hiding: boolean): void {
  pageHiding = hiding;
}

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

function moveToNewForm(store: IDBObjectStore, key: PendingKey, row: PendingRow): PendingKey {
  store.delete(key);
  store.add({ ...row, artifactId: NEW_FORM + row.artifactId });
  return newFormKey(row.artifactId, row.clientId, row.seq);
}

function parkRows(store: IDBObjectStore, keys: readonly PendingKey[]): void {
  eachStoredRow(store, keys, (row, key) => {
    if (row.artifactId.startsWith(NEW_FORM)) {
      store.put({ ...row, parked: true });
      return;
    }
    moveToNewForm(store, key, { ...row, parked: true });
  });
}

async function readDocumentRows(database: IDBDatabase, artifactId: string): Promise<PendingRow[]> {
  const store = database.transaction(STORE, "readonly").objectStore(STORE);
  const forms = await Promise.all(
    documentRanges(artifactId).map((range) => settled(store.getAll(range)))
  );
  return forms.flat() as PendingRow[];
}

function inReplayOrder(
  legacy: readonly PendingRow[],
  guarded: readonly PendingRow[]
): PendingRow[] {
  const newForm = legacy.filter((row) => row.artifactId.startsWith(NEW_FORM));
  const oldForm = legacy.filter((row) => !row.artifactId.startsWith(NEW_FORM));
  return [
    ...[...newForm, ...guarded].sort(
      (left, right) => left.clientId - right.clientId || left.seq - right.seq
    ),
    ...oldForm,
  ];
}

async function readBothForms(
  database: IDBDatabase,
  moves: IDBDatabase,
  artifactId: string
): Promise<PendingRow[]> {
  const [legacy, guarded] = await Promise.all([
    readDocumentRows(database, artifactId),
    readProtectedRows(moves, artifactId),
  ]);
  return inReplayOrder(legacy, guarded);
}

function parkProtected(store: IDBObjectStore, keys: readonly PendingKey[]): void {
  eachStoredRow(store, keys, (row) => {
    store.put({ ...row, parked: true });
  });
}

const REFUSED = "Edits typed in a document will not survive a reload: IndexedDB refused";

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
  const moves = await openProtectedDatabase();
  if (moves === undefined) {
    database.close();
    return undefined;
  }
  const storedId = NEW_FORM + artifactId;
  const guardedId = PROTECTED_FORM + artifactId;
  const ownRows = (id: string): IDBKeyRange =>
    IDBKeyRange.bound([id, clientId, 0], [id, clientId, Number.MAX_VALUE]);
  const lastSeqIn = async (held: IDBDatabase, store: string, id: string): Promise<number> => {
    const last = await settled(
      held.transaction(store, "readonly").objectStore(store).openKeyCursor(ownRows(id), "prev")
    );
    return last === null ? 0 : (last.primaryKey as PendingKey)[2];
  };
  const lastSeq = async (): Promise<number> =>
    Math.max(
      await lastSeqIn(database, STORE, storedId),
      await lastSeqIn(moves, PROTECTED_EDITS, guardedId)
    );
  let seq = await lastSeq();
  let lastWritten = seq;
  let queuedWrite: Promise<void> = Promise.resolve();
  let writesOut = 0;
  const guardedSeqs = new Set<number>();
  const heldSeq = async (update: Uint8Array, guarded: boolean): Promise<number | undefined> => {
    const [held, store, id] = guarded
      ? [moves, PROTECTED_EDITS, guardedId]
      : [database, STORE, storedId];
    const rows = (await settled(
      held.transaction(store, "readonly").objectStore(store).getAll(ownRows(id))
    )) as PendingRow[];
    return rows.find((row) => sameBytes(row.update, update))?.seq;
  };

  const writeIn = async (
    held: IDBDatabase,
    stores: readonly string[],
    change: (transaction: IDBTransaction) => void
  ): Promise<void> => {
    const transaction = held.transaction([...stores], "readwrite");
    const done = committed(transaction);
    try {
      change(transaction);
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
  const recordGuarded = async (target: PendingRow, { recover, undo }: RecordOptions) => {
    const checkpoint = undo?.checkpoint === false ? undefined : undo;
    let recorded = target.seq;
    await writeIn(
      moves,
      checkpoint === undefined ? [PROTECTED_EDITS] : [PROTECTED_EDITS, UNDO_HISTORY],
      (transaction) => {
        const store = transaction.objectStore(PROTECTED_EDITS);
        if (recover === undefined) {
          store.add(target);
          if (checkpoint !== undefined) putUndoHistory(transaction, checkpoint);
          return;
        }
        const held = store.getAll(ownRows(guardedId));
        held.onsuccess = () => {
          const match = (held.result as PendingRow[]).find(
            (row) =>
              row.at === target.at &&
              row.login === target.login &&
              row.deletes === target.deletes &&
              sameBytes(row.update, target.update)
          );
          if (match === undefined) {
            store.add(target);
          } else {
            recorded = match.seq;
            const move = match.move ?? target.move;
            const stamp = match.undo ?? target.undo;
            if (move !== match.move || stamp !== match.undo) {
              store.put({
                ...match,
                ...(move === undefined ? {} : { move }),
                ...(stamp === undefined ? {} : { undo: stamp }),
              });
            }
          }
          if (checkpoint !== undefined) putUndoHistory(transaction, checkpoint);
        };
      }
    );
    return recorded;
  };
  const write = (change: (store: IDBObjectStore) => void): Promise<void> =>
    writeIn(database, [STORE], (transaction) => change(transaction.objectStore(STORE)));
  const writeGuarded = (change: (store: IDBObjectStore) => void): Promise<void> =>
    writeIn(moves, [PROTECTED_EDITS], (transaction) =>
      change(transaction.objectStore(PROTECTED_EDITS))
    );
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
  const nextRow = (
    update: Uint8Array,
    kind?: PendingRowKind,
    at?: number,
    id = storedId,
    extras: RowExtras = {}
  ): PendingRow => {
    seq += 1;
    return newRow([id, clientId, seq], update, kind, deleteCount, writer, at, extras);
  };
  const readable = async (): Promise<PendingRow[]> =>
    (await readBothForms(database, moves, artifactId)).filter((row) =>
      visibleTo(row, writer.login)
    );

  let count: PendingCount | undefined;
  let reading: Promise<PendingCount> | undefined;
  let readStale = false;
  let sinceRead: ((counted: PendingCount) => void)[] | undefined;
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
  const follower: Follower = {
    forget,
    notify: () => {
      for (const listener of changedElsewhere) listener();
    },
  };
  const stopListening = listen(artifactId, follower);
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
        const rows = readable();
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
        const heldOldForm = stored.some(
          (row) =>
            !row.artifactId.startsWith(NEW_FORM) && !row.artifactId.startsWith(PROTECTED_FORM)
        );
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
  const addRows = (
    add: readonly { kind?: PendingRowKind; update: Uint8Array; protect?: boolean }[],
    guarded: boolean
  ): PendingRow[] =>
    add
      .filter((row) => (row.protect === true) === guarded)
      .map(({ kind, update }) => {
        const row = nextRow(update, kind, undefined, guarded ? guardedId : storedId);
        lastWritten = Math.max(lastWritten, row.seq);
        return row;
      });

  return {
    record(update, at = Date.now(), options: RecordOptions = {}) {
      const { move, recover, undo } = options;
      const guarded = options.protect === true || move !== undefined || undo !== undefined;
      const id = guarded ? guardedId : storedId;
      const extras: RowExtras = {
        move,
        undo:
          undo === undefined ? undefined : { revision: undo.frozen.revision, scope: undo.scope },
      };
      const original =
        recover !== undefined && recover !== true && recover[0] === id && recover[1] === clientId
          ? recover
          : undefined;
      const row =
        original === undefined
          ? nextRow(update, undefined, at, id, extras)
          : newRow(original, update, undefined, deleteCount, writer, at, extras);
      seq = Math.max(seq, row.seq);
      if (guarded) guardedSeqs.add(row.seq);
      const stored = inOrder(async (): Promise<number> => {
        let writing =
          original !== undefined || row.seq > lastWritten
            ? row
            : nextRow(update, undefined, at, id, extras);
        for (let tries = 0; ; tries += 1) {
          try {
            if (guarded) {
              const actual = await recordGuarded(writing, options);
              if (actual !== writing.seq) writing = { ...writing, seq: actual };
            } else {
              const target = writing;
              await write((store) => store.add(target));
            }
            break;
          } catch (error) {
            if (tries >= 5 || !keyTaken(error)) {
              throw error;
            }
            if (guarded && recover !== undefined) {
              seq = Math.max(seq, await lastSeq());
              writing = nextRow(update, undefined, at, id, extras);
              continue;
            }
            const held = await heldSeq(update, guarded);
            if (held !== undefined) {
              if (guarded) guardedSeqs.add(held);
              return held;
            }
            seq = Math.max(seq, await lastSeq());
            writing = nextRow(update, undefined, at, id, extras);
          }
        }
        if (guarded) guardedSeqs.add(writing.seq);
        lastWritten = Math.max(lastWritten, writing.seq);
        const counted = writing;
        change((tally) =>
          tally.add(keyText([id, clientId, counted.seq]), {
            at: counted.at,
            kept: keptUnsent(counted, deleteCount),
          })
        );
        return writing.seq;
      });
      return {
        seq: row.seq,
        storedId: id,
        written: written(stored, { forgetsOnRefusal: false }),
      };
    },
    clear(at) {
      const guarded = guardedSeqs.delete(at);
      const id = guarded ? guardedId : storedId;
      change((counted) => counted.remove(keyText([id, clientId, at])));
      return written(
        inOrder(() => (guarded ? writeGuarded : write)((store) => store.delete([id, clientId, at])))
      );
    },
    clearThrough(through) {
      const from = lowestOwn;
      lowestOwn = Math.max(lowestOwn, through + 1);
      for (const held of guardedSeqs) {
        if (held <= through) guardedSeqs.delete(held);
      }
      change((counted) => {
        for (let at = from; at <= through; at += 1) {
          counted.remove(keyText([storedId, clientId, at]));
          counted.remove(keyText([guardedId, clientId, at]));
        }
      });
      return written(
        inOrder(async () => {
          await write((store) =>
            store.delete(IDBKeyRange.bound([storedId, clientId, 0], [storedId, clientId, through]))
          );
          await writeGuarded((store) =>
            store.delete(
              IDBKeyRange.bound([guardedId, clientId, 0], [guardedId, clientId, through])
            )
          );
        })
      );
    },
    async restoreRows() {
      return (await readable()).filter((row) => restorable(row, deleteCount)).map(restored);
    },
    drop(keys) {
      forget();
      const { guarded, legacy } = splitByForm(keys);
      return written(
        inOrder(async () => {
          if (legacy.length > 0) {
            await write((store) => {
              for (const key of legacy) store.delete(key);
            });
          }
          if (guarded.length > 0) {
            await writeGuarded((store) => {
              for (const key of guarded) store.delete(key);
            });
          }
        })
      );
    },
    replace({ add, park }) {
      forget();
      const { guarded, legacy } = splitByForm(park);
      return written(
        inOrder(async () => {
          const legacyRows = addRows(add, false);
          const guardedRows = addRows(add, true);
          if (legacy.length > 0 || legacyRows.length > 0) {
            await write((store) => {
              parkRows(store, legacy);
              for (const row of legacyRows) store.add(row);
            });
          }
          if (guarded.length > 0 || guardedRows.length > 0) {
            await writeGuarded((store) => {
              parkProtected(store, guarded);
              for (const row of guardedRows) store.add(row);
            });
          }
        })
      );
    },
    park(keys) {
      forget();
      const { guarded, legacy } = splitByForm(keys);
      return written(
        inOrder(async () => {
          if (legacy.length > 0) await write((store) => parkRows(store, legacy));
          if (guarded.length > 0) await writeGuarded((store) => parkProtected(store, guarded));
        })
      );
    },
    async adopt(keys) {
      forget();
      const held: (PendingKey | undefined)[] = keys.map(() => undefined);
      const legacy = keys.flatMap((key, index) =>
        key[0].startsWith(PROTECTED_FORM) ? [] : [{ index, key }]
      );
      const guarded = keys.flatMap((key, index) =>
        key[0].startsWith(PROTECTED_FORM) ? [{ index, key }] : []
      );
      await written(
        inOrder(async () => {
          if (legacy.length > 0) {
            await write((store) =>
              eachStoredRow(
                store,
                legacy.map(({ key }) => key),
                (row, key, at) => {
                  if (rowParks(row)) return;
                  const index = legacy[at]?.index;
                  if (index === undefined) return;
                  held[index] = row.artifactId.startsWith(NEW_FORM)
                    ? key
                    : moveToNewForm(store, key, row);
                }
              )
            );
          }
          if (guarded.length > 0) {
            await writeGuarded((store) =>
              eachStoredRow(
                store,
                guarded.map(({ key }) => key),
                (row, key, at) => {
                  const index = guarded[at]?.index;
                  if (index !== undefined && !rowParks(row)) held[index] = key;
                }
              )
            );
          }
        })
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
      void Promise.allSettled([queuedWrite, reading]).then(() => {
        database.close();
        moves.close();
      });
    },
  };
}

function listed(row: PendingRow): KeptRow {
  return keptRow(row, onlyInTab(editText([row.artifactId, row.clientId, row.seq])));
}

export interface KeptDocumentRows {
  artifactId: string;
  rows: KeptRow[];
}

function byDocument(rows: readonly PendingRow[]): KeptDocumentRows[] {
  const documents = new Map<string, KeptRow[]>();
  for (const row of rows) {
    const artifactId = documentOf(row.artifactId);
    const kept = documents.get(artifactId);
    if (kept === undefined) {
      documents.set(artifactId, [listed(row)]);
    } else {
      kept.push(listed(row));
    }
  }
  return [...documents].map(([artifactId, kept]) => ({ artifactId, rows: kept }));
}

export async function readKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<KeptRow[]> {
  const stored = await withDatabase<PendingRow[]>([], async (database) =>
    inReplayOrder(
      await readDocumentRows(database, artifactId),
      await withProtectedDatabase<PendingRow[]>([], (moves) => readProtectedRows(moves, artifactId))
    )
  );
  return withMemoryRows(stored, memoryDocumentRows(artifactId), login).map(listed);
}

async function rowsInStorage(
  read: (database: IDBDatabase) => Promise<PendingRow[]>,
  readGuarded: (database: IDBDatabase) => Promise<PendingRow[]>
): Promise<{ stored: PendingRow[]; storageFailed: boolean }> {
  let stored: PendingRow[] | undefined;
  let guarded: PendingRow[] | undefined;
  try {
    stored = await withDatabase<PendingRow[] | undefined>(undefined, read);
  } catch (error) {
    console.error("Could not read the browser's stored document edits", error);
  }
  try {
    guarded = await withProtectedDatabase<PendingRow[] | undefined>(undefined, readGuarded);
  } catch (error) {
    console.error("Could not read the browser's stored document moves", error);
  }
  return {
    stored: inReplayOrder(stored ?? [], guarded ?? []),
    storageFailed: stored === undefined || guarded === undefined,
  };
}

export async function listKeptRows(
  artifactId: string,
  login: string | undefined
): Promise<{ rows: KeptRow[]; storageFailed: boolean }> {
  const { stored, storageFailed } = await rowsInStorage(
    (database) => readDocumentRows(database, artifactId),
    (moves) => readProtectedRows(moves, artifactId)
  );
  const rows = withMemoryRows(stored, memoryDocumentRows(artifactId), login).map(listed);
  return { rows, storageFailed };
}

export async function listKeptForInbox(
  login: string | undefined
): Promise<{ documents: KeptDocumentRows[]; storageFailed: boolean }> {
  const { stored, storageFailed } = await rowsInStorage(
    async (database) =>
      (await settled(
        database.transaction(STORE, "readonly").objectStore(STORE).getAll()
      )) as PendingRow[],
    readEveryProtectedRow
  );
  return { documents: byDocument(withMemoryRows(stored, everyMemoryRow(), login)), storageFailed };
}

async function discardGuarded(keys: readonly PendingKey[]): Promise<boolean> {
  if (keys.length === 0) return true;
  return withProtectedDatabase(false, async (moves) => {
    await writeProtected(moves, [PROTECTED_EDITS], (transaction) => {
      const store = transaction.objectStore(PROTECTED_EDITS);
      for (const key of keys) store.delete(key);
    });
    return true;
  });
}

export function discardPendingEdits(keys: readonly PendingKey[]): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  const named = new Set(keys.map(editText));
  const { guarded, legacy } = splitByForm(keys);
  const done = Promise.all([
    withDatabase(false, async (database) => {
      const transaction = database.transaction(STORE, "readwrite");
      const store = transaction.objectStore(STORE);
      for (const key of legacy) {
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
    }),
    discardGuarded(guarded),
  ])
    .then(([legacyDeleted, guardedDeleted]) => legacyDeleted && guardedDeleted)
    .catch((error: unknown) => {
      if (![...named].every(onlyInTab)) throw error;
      console.error("Could not reach the browser's stored document edits for a Discard", error);
      return false;
    })
    .then((deleted) => discardInMemory(documents, named, deleted));
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}

export function applyKeptRows(
  keys: readonly PendingKey[],
  { deleteCount, login }: { deleteCount: number | undefined; login: string | undefined }
): Promise<void> {
  const documents = new Set(keys.map(([storedId]) => documentOf(storedId)));
  const [clientId = 0] = crypto.getRandomValues(new Uint32Array(1));
  const copyOf = (row: PendingRow, index: number): PendingRow => ({
    artifactId:
      (row.artifactId.startsWith(PROTECTED_FORM) ? PROTECTED_FORM : NEW_FORM) +
      documentOf(row.artifactId),
    at: row.at,
    clientId,
    seq: index + 1,
    update: row.update,
    ...(row.kind === undefined ? {} : { kind: row.kind }),
    ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
    ...(login === undefined ? {} : { login }),
    ...(row.document === undefined ? {} : { document: row.document }),
    ...(row.move === undefined ? {} : { move: row.move }),
  });
  const refusalCopies = applyInMemory(keys, documents, copyOf);
  const indexed = keys.map((key, index) => ({ index, key }));
  const legacy = indexed.filter(({ key }) => !key[0].startsWith(PROTECTED_FORM));
  const guarded = indexed.filter(({ key }) => key[0].startsWith(PROTECTED_FORM));
  const copyInto = (
    store: IDBObjectStore,
    key: PendingKey,
    index: number,
    fallback: () => void
  ): void => {
    const found = store.get(key);
    found.onsuccess = () => {
      const row = found.result as PendingRow | undefined;
      if (row === undefined) {
        fallback();
        return;
      }
      store.add(copyOf(row, index));
      store.delete(key);
    };
  };
  const fromCopy = (store: IDBObjectStore, key: PendingKey, index: number): void => {
    const copy = refusalCopies.get(editText(key));
    if (copy !== undefined) store.add(copyOf(copy, index));
  };
  const done = Promise.all([
    withDatabase(false, async (database) => {
      const transaction = database.transaction(STORE, "readwrite");
      const store = transaction.objectStore(STORE);
      for (const { index, key } of legacy) {
        const [storedId, keyClient, keySeq] = key;
        copyInto(store, key, index, () => {
          if (storedId.startsWith(NEW_FORM)) {
            fromCopy(store, key, index);
            return;
          }
          const movedKey = newFormKey(storedId, keyClient, keySeq);
          copyInto(store, movedKey, index, () => fromCopy(store, key, index));
        });
      }
      await committed(transaction);
      return true;
    }),
    guarded.length === 0
      ? Promise.resolve(true)
      : withProtectedDatabase(false, async (moves) => {
          await writeProtected(moves, [PROTECTED_EDITS], (transaction) => {
            const store = transaction.objectStore(PROTECTED_EDITS);
            for (const { index, key } of guarded) {
              copyInto(store, key, index, () => fromCopy(store, key, index));
            }
          });
          return true;
        }),
  ]).then(([legacyStored, guardedStored]) =>
    dropAppliedCopies(refusalCopies, documents, legacyStored && guardedStored)
  );
  for (const artifactId of documents) {
    announce(artifactId, undefined, done);
  }
  return done;
}
