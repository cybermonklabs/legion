import type { OutlineMoveRecord } from "./move-capture";

export const NEW_FORM = "\u0001";

export const PROTECTED_FORM = "\u0002";

export type PendingKey = [storedId: string, clientId: number, seq: number];

export function newFormKey(artifactId: string, clientId: number, seq: number): PendingKey {
  return [NEW_FORM + artifactId, clientId, seq];
}

export function isProtectedKey([storedId]: PendingKey): boolean {
  return storedId.startsWith(PROTECTED_FORM);
}

export interface MoveItemRef {
  client: number;
  clock: number;
}

export interface PendingMove {
  item: MoveItemRef;
  record: OutlineMoveRecord;
}

export type UndoScopeKey = readonly [
  artifactId: string,
  tabId: string,
  login: string,
  generation: string,
];

export interface FrozenUndoHistory {
  revision: number;
  history: unknown;
}

export interface PendingUndo {
  scope: UndoScopeKey;
  frozen: FrozenUndoHistory;
  checkpoint?: false;
}

export interface PendingUndoStamp {
  scope: UndoScopeKey;
  revision: number;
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
  move?: PendingMove;
  undo?: PendingUndoStamp;
}

export interface RestoredEdit {
  key: PendingKey;
  update: Uint8Array;
  at: number;
  kind?: PendingRowKind;
  move?: PendingMove;
  undo?: PendingUndoStamp;
}

export interface NewPendingRow {
  update: Uint8Array;
  kind?: PendingRowKind;
  protect?: boolean;
}

export interface RecordOptions {
  protect?: boolean;
  move?: PendingMove;
  undo?: PendingUndo;
  recover?: PendingKey | true;
}

export interface RecordedRow {
  seq: number;
  storedId?: string;
  written: Promise<number>;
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
  record(update: Uint8Array, at?: number, options?: RecordOptions): RecordedRow;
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
  if (row.move !== undefined) {
    edit.move = row.move;
  }
  if (row.undo !== undefined) {
    edit.undo = row.undo;
  }
  return edit;
}

export interface RowExtras {
  move?: PendingMove | undefined;
  undo?: PendingUndoStamp | undefined;
}

export function newRow(
  [artifactId, clientId, seq]: PendingKey,
  update: Uint8Array,
  kind: PendingRowKind | undefined,
  deleteCount: number | undefined,
  writer: RowWriter,
  at = Date.now(),
  { move, undo }: RowExtras = {}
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
    ...(move === undefined ? {} : { move }),
    ...(undo === undefined ? {} : { undo }),
  };
}

export function keyText([storedId, clientId, seq]: PendingKey): string {
  return `${storedId}\u0000${clientId}\u0000${seq}`;
}

export function sameKey(row: PendingRow, [storedId, clientId, seq]: PendingKey): boolean {
  return row.artifactId === storedId && row.clientId === clientId && row.seq === seq;
}

export function documentOf(storedId: string): string {
  return storedId.startsWith(NEW_FORM) || storedId.startsWith(PROTECTED_FORM)
    ? storedId.slice(1)
    : storedId;
}

export function editText([storedId, clientId, seq]: PendingKey): string {
  return keyText([documentOf(storedId), clientId, seq]);
}
