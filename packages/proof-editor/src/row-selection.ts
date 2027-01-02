import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import type { Node } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { firstChildRow, isOutlineList, ownsOutlineRows } from "./outliner-row-types";
import type { OutlineNode } from "./outliner-structure";

export interface DocumentRow extends OutlineNode {
  parent: DocumentRow | undefined;
}

interface RowIndex {
  rows: DocumentRow[];
  byPosition: Map<number, DocumentRow>;
  byId: Map<string, DocumentRow>;
}

const indices = new WeakMap<Node, RowIndex>();

export function rowIndex(doc: Node): RowIndex {
  const previous = indices.get(doc);
  if (previous) return previous;
  const rows: DocumentRow[] = [];
  const byPosition = new Map<number, DocumentRow>();
  const byId = new Map<string, DocumentRow>();
  function visit(container: Node, start: number, parent: DocumentRow | undefined) {
    const headings: DocumentRow[] = [];
    const first = firstChildRow(container);
    container.forEach((node, offset, index) => {
      if (index < first) return;
      const pos = start + offset;
      if (node.type.name === "heading") {
        while (headings.length && headings.at(-1)?.node.attrs.level >= node.attrs.level)
          headings.pop();
      }
      const owner = headings.at(-1) ?? parent;
      if (isOutlineList(node)) {
        visit(node, pos + 1, owner);
        return;
      }
      const row = { node, pos, parent: owner };
      rows.push(row);
      byPosition.set(pos, row);
      const id = blockIdOf(node);
      if (id) byId.set(id, row);
      if (firstChildRow(node) === 1 && node.firstChild) {
        const title = blockIdOf(node.firstChild);
        if (title) byId.set(title, row);
      }
      if (node.type.name === "heading") headings.push(row);
      if (ownsOutlineRows(node)) visit(node, pos + 1, row);
    });
  }
  visit(doc, 0, undefined);
  const result = { rows, byPosition, byId };
  indices.set(doc, result);
  return result;
}

const rowSelectionKey = new PluginKey<readonly DocumentRow[]>("document-row-selection");
const noRows: readonly DocumentRow[] = [];

export function hasOutlineRows(state: EditorState): boolean {
  return rowSelectionKey.getState(state) !== undefined;
}

export function selectedRows(state: EditorState): readonly DocumentRow[] {
  return rowSelectionKey.getState(state) ?? noRows;
}

export function selectedRow(state: EditorState): number | undefined {
  return selectedRows(state)[0]?.pos;
}

export function setRowSelection(tr: Transaction, rows: readonly DocumentRow[]): Transaction {
  const first = rows[0];
  if (first) tr.setSelection(new GapCursor(tr.doc.resolve(first.pos)));
  else if (tr.selection instanceof GapCursor) tr.setSelection(Selection.near(tr.selection.$from));
  return tr.setMeta(rowSelectionKey, rows);
}

export function relocateRows(doc: Node, rows: readonly DocumentRow[]): DocumentRow[] {
  const index = rowIndex(doc);
  const relocated = new Set<DocumentRow>();
  for (const row of rows) {
    const id = blockIdOf(row.node);
    const title =
      row.node.type.name === "list_item" && row.node.firstChild && blockIdOf(row.node.firstChild);
    const found = (id && index.byId.get(id)) || (title && index.byId.get(title));
    if (found) relocated.add(found);
  }
  return [...relocated];
}

export const rowSelectionPlugin = $prose(
  () =>
    new Plugin<readonly DocumentRow[]>({
      key: rowSelectionKey,
      state: {
        init: () => noRows,
        apply(tr, previous) {
          const set = tr.getMeta(rowSelectionKey) as readonly DocumentRow[] | undefined;
          if (set) return set;
          if (!previous.length) return previous;
          if (tr.docChanged) return relocateRows(tr.doc, previous);
          return tr.selectionSet ? noRows : previous;
        },
      },
      props: {
        attributes: (state): Record<string, string> =>
          selectedRows(state).length > 0 ? { "data-outline-row-mode": "" } : {},
        handleScrollToSelection(view) {
          const pos = selectedRow(view.state);
          if (pos === undefined) return false;
          const node = view.nodeDOM(pos) as Element | null;
          node?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
          return true;
        },
        decorations(state) {
          return DecorationSet.create(
            state.doc,
            selectedRows(state).map(({ node, pos }) =>
              Decoration.node(pos, pos + node.nodeSize, { "data-outline-selected": "" })
            )
          );
        },
      },
    })
);
