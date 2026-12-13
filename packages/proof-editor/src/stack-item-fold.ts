import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";

/** Yjs does not export the class of the items on an UndoManager's stacks. */
export type StackItem = Y.UndoManager["undoStack"][number];

/**
 * Folds into `stackItem` each Yjs transaction the editor's sync view writes with
 * `addToHistory: false`, while the item is on one of `manager`'s stacks, until the answered
 * function is called. The fold mirrors the capture in UndoManager's afterTransaction handler.
 * UndoManager never captures a sync write that says `addToHistory: false`, and captures every
 * other write the sync view makes itself (`captureTransaction` in ./shared-undo.ts), so folding
 * that other write here too would count it twice. An item that a later Undo or Redo popped, or
 * that a clear dropped, receives nothing.
 */
export function foldIntoStackItem(manager: Y.UndoManager, stackItem: StackItem): () => void {
  const fold = (transaction: Y.Transaction) => {
    if (transaction.origin !== ySyncPluginKey || transaction.meta.get("addToHistory") !== false) {
      return;
    }
    const insertions = Y.createDeleteSet();
    transaction.afterState.forEach((end, client) => {
      const start = transaction.beforeState.get(client) ?? 0;
      if (end > start) insertions.clients.set(client, [{ clock: start, len: end - start }]);
    });
    // As UndoManager's capture does, skip a transaction that changed nothing.
    if (insertions.clients.size === 0 && transaction.deleteSet.clients.size === 0) return;
    if (!(manager.undoStack.includes(stackItem) || manager.redoStack.includes(stackItem))) return;
    stackItem.insertions = Y.mergeDeleteSets([stackItem.insertions, insertions]);
    stackItem.deletions = Y.mergeDeleteSets([stackItem.deletions, transaction.deleteSet]);
    // As in UndoManager's capture, retain deleted content and its parents until a clear
    // discards the item, so the opposite operation can restore a repair that removed content.
    Y.iterateDeletedStructs(transaction, transaction.deleteSet, (item) => {
      if (
        item instanceof Y.Item &&
        manager.scope.some(
          (type) =>
            type === transaction.doc || (type instanceof Y.AbstractType && Y.isParentOf(type, item))
        )
      ) {
        let kept: Y.Item | null = item;
        while (kept && !kept.keep) {
          kept.keep = true;
          kept = kept.parent instanceof Y.AbstractType ? kept.parent._item : null;
        }
      }
    });
  };
  manager.doc.on("afterTransaction", fold);
  return () => manager.doc.off("afterTransaction", fold);
}
