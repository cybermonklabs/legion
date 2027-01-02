import * as Y from "yjs";

import { committed, settled } from "./indexed-db";
import type { OutlineMoveRecord } from "./move-capture";
import {
  type FrozenUndoHistory,
  type MoveItemRef,
  type PendingKey,
  type PendingMove,
  type PendingRow,
  type PendingUndo,
  PROTECTED_FORM,
  type UndoScopeKey,
} from "./pending-rows";

export const PROTECTED_DATABASE = "dispatch-pending-moves";
export const PROTECTED_EDITS = "edits";
export const UNDO_HISTORY = "undo-history";

export const MOVE_REPAIR_PARAM = "move_repair";
export const MOVE_MESSAGE_PREFIX = "dispatch-move/1:";
export const MOVE_READY_PREFIX = `${MOVE_MESSAGE_PREFIX}ready:`;
export const MOVE_HISTORY_REQUEST = `${MOVE_MESSAGE_PREFIX}history`;
export const MOVE_HISTORY_PREFIX = `${MOVE_HISTORY_REQUEST}:`;

const REFUSED = "Moves made in a document will not survive a reload: IndexedDB refused";

export function openProtectedDatabase(): Promise<IDBDatabase | undefined> {
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) {
    return Promise.resolve(undefined);
  }
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(PROTECTED_DATABASE, 1);
  } catch (error) {
    console.error(REFUSED, error);
    return Promise.resolve(undefined);
  }
  const { promise, resolve } = Promise.withResolvers<IDBDatabase | undefined>();
  request.onupgradeneeded = () => {
    request.result.createObjectStore(PROTECTED_EDITS, {
      keyPath: ["artifactId", "clientId", "seq"],
    });
    request.result.createObjectStore(UNDO_HISTORY);
  };
  request.onsuccess = () => resolve(request.result);
  request.onerror = () => {
    console.error(REFUSED, request.error);
    resolve(undefined);
  };
  return promise;
}

export async function withProtectedDatabase<T>(
  none: T,
  use: (database: IDBDatabase) => Promise<T>
): Promise<T> {
  const database = await openProtectedDatabase();
  if (database === undefined) {
    return none;
  }
  try {
    return await use(database);
  } finally {
    database.close();
  }
}

export function protectedRange(artifactId: string): IDBKeyRange {
  const storedId = PROTECTED_FORM + artifactId;
  return IDBKeyRange.bound([storedId], [storedId, []]);
}

export async function readProtectedRows(
  database: IDBDatabase,
  artifactId: string
): Promise<PendingRow[]> {
  const store = database.transaction(PROTECTED_EDITS, "readonly").objectStore(PROTECTED_EDITS);
  return (await settled(store.getAll(protectedRange(artifactId)))) as PendingRow[];
}

export async function readEveryProtectedRow(database: IDBDatabase): Promise<PendingRow[]> {
  const store = database.transaction(PROTECTED_EDITS, "readonly").objectStore(PROTECTED_EDITS);
  return (await settled(store.getAll())) as PendingRow[];
}

export function splitByForm(keys: readonly PendingKey[]): {
  guarded: PendingKey[];
  legacy: PendingKey[];
} {
  const guarded: PendingKey[] = [];
  const legacy: PendingKey[] = [];
  for (const key of keys) {
    (key[0].startsWith(PROTECTED_FORM) ? guarded : legacy).push(key);
  }
  return { guarded, legacy };
}

export interface PendingUndoHistory {
  readonly scope: UndoScopeKey;
  freeze(): FrozenUndoHistory;
}

const histories = new WeakMap<Y.Doc, PendingUndoHistory>();

export function bindPendingUndoHistory(doc: Y.Doc, history: PendingUndoHistory): () => void {
  histories.set(doc, history);
  return () => {
    if (histories.get(doc) === history) {
      settlePendingUndo(doc);
      histories.delete(doc);
    }
  };
}

export function pendingUndoHistoryOf(doc: Y.Doc): PendingUndoHistory | undefined {
  return histories.get(doc);
}

interface QueuedFreeze {
  resolve(undo: PendingUndo): void;
  reject(error: unknown): void;
}

interface FreezeQueue {
  operations: Map<PendingUndoHistory, QueuedFreeze[]>;
  saves: { resolve(done?: PromiseLike<void>): void; reject(error: unknown): void }[];
}

const queuedFreezes = new WeakMap<Y.Doc, FreezeQueue>();

function queueOf(doc: Y.Doc): FreezeQueue {
  let queue = queuedFreezes.get(doc);
  if (queue === undefined) {
    queue = { operations: new Map(), saves: [] };
    queuedFreezes.set(doc, queue);
    queueMicrotask(() => settlePendingUndo(doc));
  }
  return queue;
}

export function freezeUndoLater(doc: Y.Doc, history: PendingUndoHistory): Promise<PendingUndo> {
  const { promise, resolve, reject } = Promise.withResolvers<PendingUndo>();
  const { operations } = queueOf(doc);
  const queued = operations.get(history);
  const operation = { reject, resolve };
  if (queued === undefined) operations.set(history, [operation]);
  else queued.push(operation);
  return promise;
}

export function saveUndoHistoryOnly(doc: Y.Doc): Promise<void> {
  if (!histories.has(doc)) {
    return Promise.resolve();
  }
  const save = Promise.withResolvers<void>();
  queueOf(doc).saves.push(save);
  return save.promise;
}

function settleQueue(doc: Y.Doc, journaled: boolean): void {
  const queue = queuedFreezes.get(doc);
  if (queue === undefined) {
    return;
  }
  queuedFreezes.delete(doc);
  for (const [history, operations] of queue.operations) {
    try {
      const undo = { frozen: history.freeze(), scope: history.scope };
      operations.forEach(({ resolve }, index) => {
        resolve(index === operations.length - 1 ? undo : { ...undo, checkpoint: false });
      });
    } catch (error) {
      for (const operation of operations) operation.reject(error);
    }
  }
  const history = histories.get(doc);
  if (queue.saves.length === 0) {
    return;
  }
  if (journaled || queue.operations.size > 0 || history === undefined) {
    for (const save of queue.saves) save.resolve();
    return;
  }
  let undo: PendingUndo;
  try {
    undo = { frozen: history.freeze(), scope: history.scope };
  } catch (error) {
    for (const save of queue.saves) save.reject(error);
    return;
  }
  const written = withProtectedDatabase<void>(undefined, (database) =>
    writeProtected(database, [UNDO_HISTORY], (transaction) => putUndoHistory(transaction, undo))
  );
  for (const save of queue.saves) save.resolve(written);
}

export function settlePendingUndo(doc: Y.Doc): void {
  settleQueue(doc, false);
}

export function freezeUndoNow(doc: Y.Doc, history: PendingUndoHistory): PendingUndo {
  settleQueue(doc, true);
  return { frozen: history.freeze(), scope: history.scope };
}

const DELETED_CONTENT = "deleted-content";
const archiveIds = new WeakMap<Uint8Array, string>();

interface StoredUndoHistory extends FrozenUndoHistory {
  archive?: string;
}

interface StoredUndoArchive {
  id: string;
  bytes: Uint8Array;
}

export function readPendingUndoHistory(
  scope: UndoScopeKey
): Promise<FrozenUndoHistory | undefined> {
  return withProtectedDatabase<FrozenUndoHistory | undefined>(undefined, async (database) => {
    const store = database.transaction(UNDO_HISTORY, "readonly").objectStore(UNDO_HISTORY);
    const [held, archive] = (await Promise.all([
      settled(store.get([...scope])),
      settled(store.get([...scope, DELETED_CONTENT])),
    ])) as [StoredUndoHistory | undefined, StoredUndoArchive | undefined];
    if (held?.archive === undefined) return held;
    if (
      archive?.id !== held.archive ||
      !(archive.bytes instanceof Uint8Array) ||
      typeof held.history !== "object" ||
      held.history === null
    ) {
      throw new Error("The document Undo checkpoint is missing its deleted content");
    }
    archiveIds.set(archive.bytes, archive.id);
    return {
      revision: held.revision,
      history: { ...held.history, deletedContent: archive.bytes },
    };
  });
}

export function putUndoHistory(transaction: IDBTransaction, { scope, frozen }: PendingUndo): void {
  const store = transaction.objectStore(UNDO_HISTORY);
  const key = [...scope];
  const current = store.get(key);
  current.onsuccess = () => {
    const held = current.result as StoredUndoHistory | undefined;
    const { history, revision } = frozen;
    if ((held?.revision ?? 0) >= revision) return;

    const archiveKey = [...scope, DELETED_CONTENT];
    if (
      typeof history === "object" &&
      history !== null &&
      "deletedContent" in history &&
      history.deletedContent instanceof Uint8Array
    ) {
      const { deletedContent, ...checkpoint } = history;
      let archive = archiveIds.get(deletedContent);
      if (archive === undefined) {
        archive = newMoveChallenge();
        archiveIds.set(deletedContent, archive);
      }
      if (held?.archive !== archive) {
        store.put({ id: archive, bytes: deletedContent }, archiveKey);
      }
      store.put({ history: checkpoint, revision, archive }, key);
      return;
    }
    if (held?.archive !== undefined) store.delete(archiveKey);
    store.put({ history, revision }, key);
  };
}

export async function writeProtected(
  database: IDBDatabase,
  stores: readonly string[],
  change: (transaction: IDBTransaction) => void
): Promise<void> {
  const transaction = database.transaction([...stores], "readwrite");
  const done = committed(transaction);
  try {
    change(transaction);
  } catch (error) {
    done.catch(() => {});
    transaction.abort();
    throw error;
  }
  return done;
}

export function moveRecordPayload({ item, record }: PendingMove): string {
  return MOVE_MESSAGE_PREFIX + JSON.stringify({ item, move: record });
}

function holds(items: readonly Y.Item[], { client, clock }: MoveItemRef): boolean {
  return items.some(
    (item) =>
      item.id.client === client && item.id.clock <= clock && clock < item.id.clock + item.length
  );
}

export function pairedMove(update: Uint8Array, record: OutlineMoveRecord): PendingMove | undefined {
  const items = Y.decodeUpdate(update).structs.filter(
    (struct): struct is Y.Item => struct instanceof Y.Item
  );
  const owner = record.destination.find((element) => holds(items, element.owner))?.owner;
  const first = items.find((item) => !(item.content instanceof Y.ContentDeleted)) ?? items[0];
  const item = owner ?? (first === undefined ? undefined : first.id);
  return item === undefined
    ? undefined
    : { item: { client: item.client, clock: item.clock }, record };
}

export function newMoveChallenge(): string {
  const source = globalThis.crypto;
  if (typeof source.randomUUID === "function") {
    return source.randomUUID();
  }
  const bytes = source.getRandomValues(new Uint8Array(16));
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export function withMoveChallenge(url: string, challenge: string): string {
  return `${url}${url.includes("?") ? "&" : "?"}${MOVE_REPAIR_PARAM}=${challenge}`;
}

const BYTES_TAG = "$bytes";

export function bytesReplacer(_key: string, value: unknown): unknown {
  if (!(value instanceof Uint8Array)) {
    return value;
  }
  let binary = "";
  for (const byte of value) binary += String.fromCharCode(byte);
  return { [BYTES_TAG]: btoa(binary) };
}

export function bytesReviver(_key: string, value: unknown): unknown {
  if (
    typeof value === "object" &&
    value !== null &&
    Object.keys(value).length === 1 &&
    typeof (value as Record<string, unknown>)[BYTES_TAG] === "string"
  ) {
    const encoded = (value as Record<string, string>)[BYTES_TAG] ?? "";
    return Uint8Array.from(atob(encoded), (character) => character.charCodeAt(0));
  }
  return value;
}
