import type { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { isTheDocumentsOwn } from "./progressive-build";
import { promotedHeader } from "./promoted-header";
import { eachChangedTable, isADocumentLoad } from "./table-editing";
import { normalizeTableIn } from "./table-frame-protection";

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

type StackItem = Y.UndoManager["undoStack"][number];

type UndoStep = { release?: () => void };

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
    if (insertions.clients.size === 0 && transaction.deleteSet.clients.size === 0) return;
    if (!(manager.undoStack.includes(stackItem) || manager.redoStack.includes(stackItem))) return;
    stackItem.insertions = Y.mergeDeleteSets([stackItem.insertions, insertions]);
    stackItem.deletions = Y.mergeDeleteSets([stackItem.deletions, transaction.deleteSet]);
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
      view.dispatch(view.state.tr.setMeta(repairKey, false).setMeta("addToHistory", false));
      endUndoStep();
    });
  };
  return new Plugin<boolean>({
    key: repairKey,
    state: {
      init: () => false,
      apply(tr, pending) {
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
          const step: UndoStep = {};
          undoStep = step;
          manager.once("stack-item-added", ({ stackItem, origin }) => {
            if (origin !== manager || undoStep !== step) return;
            step.release = foldIntoStackItem(manager, stackItem);
          });
        }
      }
      if (peerRepair && !repairKey.getState(state)) {
        repair ??= state.tr;
        repair.setMeta(repairKey, true);
      }
      return repair === undefined
        ? undefined
        : normalizeTableIn(repair.setMeta("addToHistory", false));
    },
  });
});
