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

const repairKey = new PluginKey<boolean>("dispatch-table-repair");

export const tableRepairPlugin = $prose(() => {
  let view: EditorView | undefined;
  let queued = false;
  let historyRepair:
    | { manager: Y.UndoManager; item: Y.UndoManager["undoStack"][number] }
    | undefined;
  let recordingHistory = false;
  const flush = () => {
    if (queued || !view?.editable || !repairKey.getState(view.state)) return;
    queued = true;
    queueMicrotask(() => {
      queued = false;
      if (!view || view.isDestroyed || !view.editable || !repairKey.getState(view.state)) return;
      // The remote dispatch has left the y-prosemirror mutex. This update gives its
      // sync view a chance to write the already-repaired document back to Yjs.
      const tr = view.state.tr.setMeta(repairKey, false).setMeta("addToHistory", false);
      const history = historyRepair;
      historyRepair = undefined;
      // The item is gone where a Redo or Undo before this microtask popped it, or a clear
      // replaced the stacks.
      const stacks = history?.manager;
      if (
        !history ||
        !(stacks?.undoStack.includes(history.item) || stacks?.redoStack.includes(history.item))
      ) {
        view.dispatch(tr);
        return;
      }
      // The UndoManager has already pushed the opposite operation. Fold this deferred write
      // into that item, rather than adding a separate history event or clearing the Redo stack.
      const capture = (transaction: Y.Transaction) => {
        if (transaction.origin !== ySyncPluginKey) return;
        const insertions = Y.createDeleteSet();
        transaction.afterState.forEach((end, client) => {
          const start = transaction.beforeState.get(client) ?? 0;
          if (end > start) insertions.clients.set(client, [{ clock: start, len: end - start }]);
        });
        history.item.insertions = Y.mergeDeleteSets([history.item.insertions, insertions]);
        history.item.deletions = Y.mergeDeleteSets([history.item.deletions, transaction.deleteSet]);
        // As in UndoManager's capture, retain deleted content and its parents until the item
        // is discarded, so the opposite operation can restore a repair that removed content.
        Y.iterateDeletedStructs(transaction, transaction.deleteSet, (item) => {
          if (
            item instanceof Y.Item &&
            history.manager.scope.some(
              (type) =>
                type === transaction.doc ||
                (type instanceof Y.AbstractType && Y.isParentOf(type, item))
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
      history.manager.doc.on("afterTransaction", capture);
      try {
        view.dispatch(tr);
      } finally {
        history.manager.doc.off("afterTransaction", capture);
      }
    });
  };
  return new Plugin<boolean>({
    key: repairKey,
    state: {
      init: () => false,
      apply(tr, pending) {
        if (tr.docChanged && !tr.getMeta("appendedTransaction")) {
          historyRepair = undefined;
          recordingHistory = false;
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
      if (peerRepair && !recordingHistory) {
        const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(state)?.undoManager;
        if (manager && (manager.undoing || manager.redoing)) {
          recordingHistory = true;
          // Observers repair the view before UndoManager records the Undo or Redo transaction.
          // Its event identifies the item this repair belongs to, even if another key follows
          // before the microtask runs.
          manager.once("stack-item-added", ({ stackItem, origin }) => {
            if (origin === manager) historyRepair = { manager, item: stackItem };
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
