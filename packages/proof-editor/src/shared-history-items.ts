import type { EditorView } from "@milkdown/kit/prose/view";
import type * as Y from "yjs";

type UndoItem = Y.UndoManager["undoStack"][number];

export type SharedHistoryNotice = Extract<
  Parameters<Y.UndoManager["emit"]>[1][0],
  { stackItem: UndoItem }
>;

/** `source` is the item an Undo or Redo is replaying when it made or grew `notice.stackItem`. */
export type SharedHistoryObserver = (notice: SharedHistoryNotice, source: UndoItem | null) => void;

// Keyed by view, not by plugin instance, so a plugin reconfiguration keeps its observers until
// the shared Undo manager's final release forgets them.
const itemObservers = new WeakMap<EditorView, Map<object, SharedHistoryObserver>>();

export function observeSharedHistoryItems(
  view: EditorView,
  owner: object,
  observer: SharedHistoryObserver
): () => void {
  let owned = itemObservers.get(view);
  if (!owned) {
    owned = new Map();
    itemObservers.set(view, owned);
  }
  owned.set(owner, observer);
  return () => {
    if (owned.get(owner) === observer) owned.delete(owner);
    if (owned.size === 0) itemObservers.delete(view);
  };
}

export function notifySharedHistoryItem(
  view: EditorView,
  notice: SharedHistoryNotice,
  source: UndoItem | null
): void {
  for (const observer of [...(itemObservers.get(view)?.values() ?? [])]) observer(notice, source);
}

export function forgetSharedHistoryItems(view: EditorView): void {
  itemObservers.delete(view);
}
