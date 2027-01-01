export const NEW_FORM = "\u0001";

export type PendingKey = [storedId: string, clientId: number, seq: number];

export function newFormKey(artifactId: string, clientId: number, seq: number): PendingKey {
  return [NEW_FORM + artifactId, clientId, seq];
}

export interface RowDocument {
  issue: string | null;
  slug: string;
  name: string;
}

export interface RowWriter {
  login: string | undefined;
  document: RowDocument | undefined;
}

// An edit that a page keeps in localStorage as it is left (unload-fallback.ts). It lives here, with
// the other rows, so that the modules that take it import no module of the unload fallback.
export interface UnloadRow {
  artifactId: string;
  at: number;
  clientId: number;
  deletes: number | undefined;
  document: RowDocument | undefined;
  login: string | undefined;
  update: Uint8Array;
}

export type PendingRowKind = "recovery";

export interface PendingRow {
  artifactId: string;
  clientId: number;
  seq: number;
  update: Uint8Array;
  at: number;
  kind?: PendingRowKind;
  deletes?: number;
  login?: string;
  document?: RowDocument;
  parked?: true;
}

export interface RestoredEdit {
  key: PendingKey;
  update: Uint8Array;
  at: number;
  kind?: PendingRowKind;
}

export interface NewPendingRow {
  update: Uint8Array;
  kind?: PendingRowKind;
}

export interface KeptRow {
  key: PendingKey;
  clientId: number;
  seq: number;
  update: Uint8Array;
  kind: PendingRowKind | undefined;
  at: number;
  deletes: number | undefined;
  login: string | undefined;
  document: RowDocument | undefined;
  parked: boolean;
  tabOnly: boolean;
}

export interface PendingTally {
  count: number;
  kept: number;
  oldestAt: number | undefined;
}

export function keyTaken(error: unknown): boolean {
  return (
    typeof error === "object" &&
    error !== null &&
    "name" in error &&
    error.name === "ConstraintError"
  );
}

export function sameBytes(left: Uint8Array, right: Uint8Array): boolean {
  return left.length === right.length && left.every((byte, index) => byte === right[index]);
}

export interface PendingEdits {
  record(update: Uint8Array, at?: number): { seq: number; written: Promise<number> };
  clear(seq: number): Promise<void>;
  clearThrough(seq: number): Promise<void>;
  restoreRows(): Promise<readonly RestoredEdit[]>;
  drop(keys: readonly PendingKey[]): Promise<void>;
  replace(change: { park: readonly PendingKey[]; add: readonly NewPendingRow[] }): Promise<void>;
  park(keys: readonly PendingKey[]): Promise<void>;
  adopt(keys: readonly PendingKey[]): Promise<(PendingKey | undefined)[]>;
  tally(): Promise<PendingTally>;
  refresh(): void;
  onChangedElsewhere(listener: () => void): () => void;
  close(): void;
}

export function visibleTo(row: PendingRow, login: string | undefined): boolean {
  return row.login === undefined || row.login === login;
}

export function rowParks(row: { parked?: boolean }): boolean {
  return row.parked === true;
}

export function rowBelowDeleteCount(
  row: { deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return deleteCount !== undefined && (row.deletes ?? 0) < deleteCount;
}

export function keptUnsent(
  row: { parked?: boolean; deletes?: number | undefined },
  deleteCount: number | undefined
): boolean {
  return rowParks(row) || rowBelowDeleteCount(row, deleteCount);
}

export function restorable(row: PendingRow, deleteCount: number | undefined): boolean {
  return (
    !keptUnsent(row, deleteCount) &&
    (deleteCount === undefined || (row.deletes ?? 0) === deleteCount)
  );
}

export function keptRow(row: PendingRow, tabOnly: boolean): KeptRow {
  return {
    at: row.at,
    clientId: row.clientId,
    deletes: row.deletes,
    document: row.document,
    key: [row.artifactId, row.clientId, row.seq],
    kind: row.kind,
    login: row.login,
    parked: row.parked === true,
    seq: row.seq,
    tabOnly,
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

export function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
}

export function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

export function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) ? storedId.slice(NEW_FORM.length) : storedId;
}

export function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
}
