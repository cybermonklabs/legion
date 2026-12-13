import type { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { isTheDocumentsOwn } from "./progressive-build";
import { promotedHeader } from "./table-commands";
import { eachChangedTable, isADocumentLoad } from "./table-editing";

/** Let the live Yjs reader construct an incomplete table instead of deleting its Yjs element.
 *  Leave the content match, used by local editing commands, unchanged. */
export function relaxTableContentCheck(schema: Schema): void {
  const { table, table_header_row, table_row } = schema.nodes;
  if (!table) return;
  table.validContent = (content) => {
    for (let i = 0; i < content.childCount; ++i) {
      const row = content.child(i);
      if (row.type !== table_row && !(i === 0 && row.type === table_header_row)) return false;
      if (!table.allowsMarks(row.marks)) return false;
    }
    return true;
  };
}

function changedTables(
  before: ProseMirrorNode,
  doc: ProseMirrorNode,
  transactions: readonly Transaction[]
) {
  const tables = new Map<number, ProseMirrorNode>();
  const read = (from: number, to: number) => {
    doc.nodesBetween(from, to, (node, pos) => {
      if (node.type.name !== "table") return true;
      tables.set(pos, node);
      return false;
    });
  };
  if (transactions.some(isTheDocumentsOwn)) {
    // y-prosemirror replaces the entire document even when the peer changed one cell, so the step
    // maps would cover every table; `eachChangedTable` reads only the tables the change changed.
    eachChangedTable(before, doc, (table, pos) => {
      tables.set(pos, table);
      return true;
    });
  } else {
    const mapping = new Mapping();
    for (const tr of transactions) mapping.appendMapping(tr.mapping);
    for (const [i, map] of mapping.maps.entries()) {
      const after = mapping.slice(i + 1);
      map.forEach((_oldFrom, _oldTo, from, to) => {
        read(after.map(from, -1), after.map(to, 1));
      });
    }
  }
  return tables;
}

/** Yjs does not export the class of the items on an UndoManager's stacks. */
type StackItem = Y.UndoManager["undoStack"][number];

/** An Undo or Redo during which a peer repair was queued. `release` is set once UndoManager pushes
 *  the step's item, and stops folding writes into that item. */
type UndoStep = { release?: () => void };

/**
 * Folds into `stackItem` each Yjs transaction the editor's sync view writes with
 * `addToHistory: false`, while the item is on one of `manager`'s stacks, until the answered
 * function is called. The fold mirrors the capture in UndoManager's afterTransaction handler.
 * UndoManager never captures a sync write that says `addToHistory: false`, and captures every
 * other write the sync view makes itself (`captureTransaction` in ./shared-undo.ts), so folding
 * that other write here too would count it twice. An item that a later Undo or Redo popped, or
 * that a clear dropped, receives nothing.
 */
function foldIntoStackItem(manager: Y.UndoManager, stackItem: StackItem): () => void {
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

const repairKey = new PluginKey<boolean>("dispatch-table-repair");

export const tableRepairPlugin = $prose(() => {
  let view: EditorView | undefined;
  let queued = false;
  let undoStep: UndoStep | undefined;
  const endUndoStep = () => {
    undoStep?.release?.();
    undoStep = undefined;
  };
  const flush = () => {
    if (queued || !view?.editable || !repairKey.getState(view.state)) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      if (!view || view.isDestroyed || !view.editable || !repairKey.getState(view.state)) return;
      // The remote dispatch has left the y-prosemirror mutex. This update gives its sync view a
      // chance to write the already-repaired document back to Yjs, where no other dispatch since
      // has written it. After an Undo or Redo, the repair's write folds into the item that step
      // pushed when a dispatch that changes no document of its own writes it with
      // `addToHistory: false`, as this flush and a code highlighter's redraw do
      // (`foldIntoStackItem`), so it adds no separate history event and leaves the Redo stack as
      // it is.
      view.dispatch(view.state.tr.setMeta(repairKey, false).setMeta("addToHistory", false));
      endUndoStep();
    });
  };
  return new Plugin<boolean>({
    key: repairKey,
    state: {
      init: () => false,
      apply(tr, pending) {
        // Once UndoManager has pushed the step's item, the next change ends the step unless a
        // plugin appended it: neither that change's own write nor the repair a peer's change
        // brings then folds into this Undo's or Redo's item, and the next Undo or Redo can
        // register a step of its own. The step ends here, in state.apply, before the sync view
        // writes the change. A change dispatched inside the Undo's or Redo's own redraw, such as
        // the id Milkdown's heading-id plugin gives a heading whose words it changed, comes
        // before that push, so it keeps the step for the item the push gives it.
        if (tr.docChanged && !tr.getMeta("appendedTransaction") && undoStep?.release) {
          endUndoStep();
        }
        return tr.getMeta(repairKey) ?? pending;
      },
    },
    view(current) {
      view = current;
      flush();
      return {
        update: flush,
        destroy() {
          view = undefined;
          endUndoStep();
        },
      };
    },
    appendTransaction(transactions, oldState, state) {
      if (!view?.editable || oldState.doc === state.doc) return;
      // A load is not an edit: a table it brings, such as a header row alone, waits for the
      // reader's first edit of it to be repaired, as ./table-editing.ts's repair waits.
      if (transactions.some(isADocumentLoad)) return;
      const remote = transactions.some((tr) =>
        isTheDocumentsOwn(tr.getMeta("appendedTransaction") ?? tr)
      );
      const { paragraph, table_cell, table_header_row, table_row } = state.schema.nodes;
      let repair: Transaction | undefined;
      for (const [pos, table] of changedTables(oldState.doc, state.doc, transactions)) {
        const first = table.firstChild;
        if (!first) {
          repair ??= state.tr;
          const at = repair.mapping.map(pos);
          const $at = repair.doc.resolve(at);
          const index = $at.index();
          if ($at.parent.canReplace(index, index + 1)) repair.delete(at, at + table.nodeSize);
          else repair.replaceWith(at, at + table.nodeSize, paragraph.create());
        } else if (first.type === table_header_row) {
          // A zero-column table is GFM's tableEditing's to remove, which it does in this same
          // batch for a table the batch changed.
          if (table.childCount > 1 || first.childCount === 0) continue;
          const empty = paragraph.create();
          const cells = first.children.map((cell) =>
            table_cell.create({ alignment: cell.attrs.alignment }, empty)
          );
          repair ??= state.tr;
          repair.insert(
            repair.mapping.map(pos + table.nodeSize - 1),
            table_row.create(null, cells)
          );
        } else {
          repair ??= state.tr;
          const at = repair.mapping.map(pos + 1);
          repair.replaceWith(at, at + first.nodeSize, promotedHeader(first));
        }
      }
      const peerRepair =
        remote &&
        (repair !== undefined ||
          transactions.some((tr) => tr.docChanged && !isTheDocumentsOwn(tr)));
      if (peerRepair && !undoStep) {
        const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(state)?.undoManager;
        if (manager && (manager.undoing || manager.redoing)) {
          // The event gives the item this Undo or Redo pushed: y-prosemirror's observers, which
          // run this repair, run before UndoManager pushes it. The fold is armed there, not
          // around this plugin's own write: the sync view writes the whole document on every
          // view update, so the first dispatch after the Undo or Redo writes the repair, whoever
          // makes it. That write folds into the item when the dispatch changes no document of
          // its own and says `addToHistory: false`, as a code highlighter's redraw does; a
          // document change that no plugin appended ends the step first, in state.apply, and
          // its write carries the repair outside the item. Yjs calls the afterTransaction
          // listeners it had when it began to call them, so the fold, added while the Undo's or
          // Redo's own transaction calls them, does not take that transaction, which UndoManager
          // captured itself.
          const step: UndoStep = {};
          undoStep = step;
          manager.once("stack-item-added", ({ stackItem, origin }) => {
            // A step that ended before the push arms no fold, which nothing would release.
            if (origin !== manager || undoStep !== step) return;
            step.release = foldIntoStackItem(manager, stackItem);
          });
        }
      }
      if (peerRepair && !repairKey.getState(state)) {
        repair ??= state.tr;
        repair.setMeta(repairKey, true);
      }
      return repair?.setMeta("addToHistory", false);
    },
  });
});
