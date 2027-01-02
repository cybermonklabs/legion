import type { Doc } from "yjs";
import type { HistoryId, HistoryRange, TranslateUndoRange } from "./durable-y-undo";

export interface SavedUndoPoint {
  type: HistoryId | null;
  tname: string | null;
  item: HistoryId | null;
  assoc: number;
}

export interface SavedUndoCaret {
  type: string;
  anchor: SavedUndoPoint | null;
  head: SavedUndoPoint | null;
  anchorBlock?: string | null;
  headBlock?: string | null;
  node?: unknown;
  unheld?: SavedUndoCaret;
}

export interface SavedUndoCarets {
  before: SavedUndoCaret;
  after: SavedUndoCaret;
}

export interface SavedMoveBack {
  blocks: readonly string[];
  place: {
    parent: string | null;
    before: string | null;
    after: string | null;
    index: number;
    wrapper?: unknown;
  };
}

export type SavedUndoItem = {
  caret?: SavedUndoCaret;
  carets?: SavedUndoCarets;
} & (
  | { kind: "move"; moves: readonly SavedMoveBack[] }
  | { kind: "yjs"; insertions: readonly HistoryRange[]; deletions: readonly HistoryRange[] }
);

export interface UndoHistorySnapshot {
  version: 1;
  undo: readonly SavedUndoItem[];
  redo: readonly SavedUndoItem[];
  deletedContent?: Uint8Array;
}

export interface UndoHistoryScope {
  artifactId: string;
  tabId: string;
  login: string;
  generation: string;
}

export interface UndoHistoryPort {
  readonly scope: UndoHistoryScope;
  readonly translate?: TranslateUndoRange;
  takeRestored(): UndoHistorySnapshot | undefined;
  setSnapshotReader(read: (() => UndoHistorySnapshot) | undefined): void;
  beforeMove?(): void;
  prepareAction?(force?: boolean): Promise<boolean> | undefined;
  historyChanged(): void;
}

export interface UndoHistoryRevision {
  revision: number;
  history: UndoHistorySnapshot;
}

export interface UndoHistoryConnectionOptions {
  scope: UndoHistoryScope;
  stored?: { revision: number; history: unknown };
  translate?: TranslateUndoRange;
  beforeMove?(): void;
  prepareAction?(force?: boolean): Promise<boolean> | undefined;
  historyChanged?(): void;
}

export interface UndoHistoryConnection {
  port: UndoHistoryPort;
  pending: {
    scope: readonly [artifactId: string, tabId: string, login: string, generation: string];
    freeze(): UndoHistoryRevision;
  };
}

function isUndoHistory(value: unknown): value is UndoHistorySnapshot {
  return (
    value !== null &&
    typeof value === "object" &&
    "version" in value &&
    value.version === 1 &&
    "undo" in value &&
    Array.isArray(value.undo) &&
    "redo" in value &&
    Array.isArray(value.redo)
  );
}

export function createUndoHistoryConnection({
  scope,
  stored,
  translate,
  beforeMove,
  prepareAction,
  historyChanged,
}: UndoHistoryConnectionOptions): UndoHistoryConnection {
  let revision = stored?.revision ?? 0;
  let restored = isUndoHistory(stored?.history) ? stored.history : undefined;
  let latest: UndoHistorySnapshot = restored ?? { version: 1, undo: [], redo: [] };
  let read: (() => UndoHistorySnapshot) | undefined;
  return {
    port: {
      scope,
      translate,
      beforeMove,
      prepareAction,
      takeRestored() {
        const snapshot = restored;
        restored = undefined;
        return snapshot;
      },
      setSnapshotReader(reader) {
        if (reader === undefined && read !== undefined) {
          latest = read();
          restored = latest;
        }
        read = reader;
      },
      historyChanged() {
        historyChanged?.();
      },
    },
    pending: {
      scope: [scope.artifactId, scope.tabId, scope.login, scope.generation],
      freeze() {
        latest = read?.() ?? latest;
        revision += 1;
        return { revision, history: latest };
      },
    },
  };
}

const histories = new WeakMap<Doc, UndoHistoryPort>();
const historyListeners = new WeakMap<Doc, (port: UndoHistoryPort | undefined) => void>();

export function bindSharedUndoHistory(doc: Doc, port: UndoHistoryPort): () => void {
  histories.set(doc, port);
  historyListeners.get(doc)?.(port);
  return () => {
    if (histories.get(doc) !== port) return;
    histories.delete(doc);
    historyListeners.get(doc)?.(undefined);
  };
}

export function sharedUndoHistoryOf(doc: Doc): UndoHistoryPort | undefined {
  return histories.get(doc);
}

export function observeSharedUndoHistory(
  doc: Doc,
  change: (port: UndoHistoryPort | undefined) => void
): () => void {
  historyListeners.set(doc, change);
  return () => {
    if (historyListeners.get(doc) === change) historyListeners.delete(doc);
  };
}
