/**
 * The rows of a browser's unsent document edits, as both of their stores hold them: IndexedDB's
 * (`./pending-edits.ts`) and this tab's memory (`./pending-memory.ts`). A row's key is
 * `[storedId, clientId, seq]`: the document's id, behind `NEW_FORM` in this build's form and bare
 * in legion-envoy-v36.7.0's, the Yjs client that wrote it, and that client's count of its edits.
 * This module holds the row's shape, the store interface both stores answer (`PendingEdits`), and
 * the rules both read a row by: whom it shows to, whether it parks or was written below the
 * document's count of deletes, and how its key names its document and its edit.
 */

/** What a row of this build's form holds before the document's id in its key's first member. */
export const NEW_FORM = "\u0001";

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

export interface PendingRow {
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
export interface NewPendingRow {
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
}

/** What a store says of the rows it holds for the reader: `count` the rows it can send and
 *  `oldestAt` the oldest of them, and `kept` the rows it keeps but cannot send, those that park
 *  and those stamped below its count of the document's deletes. */
export interface PendingTally {
  count: number;
  kept: number;
  oldestAt: number | undefined;
}

/** Whether `error` is IndexedDB's refusal of a key a row already holds (`ConstraintError`): the
 *  store took the key between this tab's read of the client's last number and its write. */
export function keyTaken(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    error.name === "ConstraintError"
  );
}

/** Whether `left` and `right` hold the same bytes: how a row is matched to the edit it holds. */
export function sameBytes(left: Uint8Array, right: Uint8Array): boolean {
  return left.length === right.length && left.every((byte, index) => byte === right[index]);
}

export interface PendingEdits {
  /** Appends `update` as this client's next row, recorded at `at` (now where it is not given: a
   * row the page kept elsewhere as it went keeps the time it was typed). The sequence number is
   * assigned at once, and `written` settles with the number the row holds when it is stored,
   * from when the tally counts it. The two differ where another tab took the number first (a tab
   * the back-forward cache brought back meets a move of kept input under its own client): the
   * store reads the client's last number again and writes the row above it, so a caller that
   * clears or parks the row by its number uses the number `written` answers. */
  record(update: Uint8Array, at?: number): { seq: number; written: Promise<number> };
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
  /** In one transaction, created at the call: marks each row `park` names that is still stored as
   * one that parks (as `park` does), and appends each of `add` as this client's next row. The
   * store holds every change or, should the transaction fail, none. */
  replace(change: { park: readonly PendingKey[]; add: readonly NewPendingRow[] }): Promise<void>;
  /** Marks each row `keys` names that is still stored as one that parks, in one transaction, and
   * moves each such row of the old form to the new form in it. */
  park(keys: readonly PendingKey[]): Promise<void>;
  /** Moves each row `keys` names that is still stored in the old form to the new form, in one
   * transaction, so no path of v36.7.0 reaches it any longer, and answers the key each row is
   * stored under after it, in the order of `keys`: undefined for a row no longer stored, or one
   * that parks by then, which no page sends and which is not moved. */
  adopt(keys: readonly PendingKey[]): Promise<(PendingKey | undefined)[]>;
  /** The rows this document holds for this store's reader, from every client, those this tab keeps
   * in memory that the reader keeps and cannot send among them (`PendingTally`). The first tally
   * reads them; the store then keeps the count, changed by each of its records as its write
   * commits and by its clears, until something it does not follow changes the rows - its drop or
   * park, a clear it refused, a write of another store of this tab or of another tab, a row this
   * tab keeps in memory, or `refresh`. A record whose write is still out, or was refused, is not
   * counted. */
  tally(): Promise<PendingTally>;
  /** Reads the document's rows again at the next tally: an admission's, where another tab, or a
   * build that announces nothing, may have changed them. */
  refresh(): void;
  /** Calls `listener` when another store of this tab, or another tab, changed the document's
   * rows, whose count the next tally reads again; answers the call that stops it. */
  onChangedElsewhere(listener: () => void): () => void;
  close(): void;
}

/** Whether a row shows to, and is sent for, `login`: its own, or a row with no login. */
export function visibleTo(row: PendingRow, login: string | undefined): boolean {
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
export function keptUnsent(
  row: { parked?: boolean; deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return rowParks(row) || rowBelowDeleteCount(row, deleteCount);
}

/** Whether a store at `deleteCount` sends `row`: a row it keeps and never sends aside
 *  (`keptUnsent`), one written at that count, or any row where the store has no count. */
export function restorable(row: PendingRow, deleteCount: number | undefined): boolean {
  return (
    !keptUnsent(row, deleteCount) &&
    (deleteCount === undefined || (row.deletes ?? 0) === deleteCount)
  );
}

export function keptRow(row: PendingRow): KeptRow {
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

export function restored(row: PendingRow): RestoredEdit {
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

/** The row under `key` holding `update`, recorded at `at` (now where it is undefined): it names
 *  `deleteCount` and what `writer` names, each only where it is defined. */
export function newRow(
  [artifactId, clientId, seq]: PendingKey,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deleteCount: number | undefined,
  writer: RowWriter,
  at = Date.now()
): PendingRow {
  return {
    artifactId,
    at,
    clientId,
    seq,
    update,
    ...(kind === undefined ? {} : { kind }),
    ...(deleteCount === undefined ? {} : { deletes: deleteCount }),
    ...(writer.login === undefined ? {} : { login: writer.login }),
    ...(writer.document === undefined ? {} : { document: writer.document }),
  };
}

/** A row's key as one string, for the count's map. */
export function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
}

/** Whether `row` is stored under exactly `key`. */
export function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

/** The document a key's first member names, in either form. */
export function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId;
}

/** The edit `key` names as one string, in either form: a park moves a row of the old form to the
 *  new form under the same client and seq, so a copy this tab keeps in memory and the row
 *  IndexedDB holds can name one edit under keys of two forms. */
export function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
}
