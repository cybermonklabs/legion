import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { CELL_LINE_CLASS, drawCellLineWidths, editorCellLineBox } from "./cell-line-widths";

const key = new PluginKey<DecorationSet>("cell-line-widths");

/** One box for every cell: boxes are interchangeable, so ProseMirror keeps the drawn one, and
 *  the width written in it, for as long as its cell stands. */
const BOX_SPEC = { ignoreSelection: true, key: CELL_LINE_CLASS, side: 1 };

function drawBox(view: EditorView): HTMLElement {
  return editorCellLineBox(view.dom.ownerDocument);
}

/** Calls `visit` with the position and size of each table cell of `doc` that overlaps `from` to
 *  `to`, as `nodesBetween` reads the range. */
function cellsBetween(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  visit: (position: number, size: number) => void
): void {
  doc.nodesBetween(from, to, (node, position) => {
    const role = node.type.spec.tableRole;
    if (role !== "cell" && role !== "header_cell") return !node.inlineContent;
    visit(position, node.nodeSize);
    return false;
  });
}

/** A box at the end of each table cell's content, after the cell's paragraph. */
function cellBoxes(doc: ProseMirrorNode): DecorationSet {
  const boxes: Decoration[] = [];
  cellsBetween(doc, 0, doc.content.size, (position, size) => {
    boxes.push(Decoration.widget(position + size - 1, drawBox, BOX_SPEC));
  });
  return DecorationSet.create(doc, boxes);
}

/**
 * The boxes after `transaction`, as `cellBoxes` draws them for its document: each box of a cell
 * no step of it reached, mapped, and a box drawn anew for each cell a step replaced, moved or
 * inserted any of. A box the steps left where they replaced is dropped, and so is a box of a
 * cell they removed, which the mapping drops itself.
 */
function mapBoxes(boxes: DecorationSet, transaction: Transaction): DecorationSet {
  const { doc, mapping } = transaction;
  const mapped = boxes.map(mapping, doc);
  const stale: Decoration[] = [];
  const fresh = new Map<number, Decoration>();
  mapping.maps.forEach((map, index) => {
    const later = mapping.slice(index + 1);
    map.forEach((_oldStart, _oldEnd, newStart, newEnd) => {
      const from = later.map(newStart, -1);
      const to = later.map(newEnd, 1);
      stale.push(...mapped.find(from, to));
      cellsBetween(doc, from, to, (position, size) => {
        stale.push(...mapped.find(position, position + size));
        fresh.set(position, Decoration.widget(position + size - 1, drawBox, BOX_SPEC));
      });
    });
  });
  return mapped.remove(stale).add(doc, [...fresh.values()]);
}

/**
 * The one-line width of each table cell, for the page's table rules (`./cell-line-widths.ts`).
 * A host writes nothing into the editor's DOM, so the width goes into a hidden, empty widget at
 * the end of each cell, as the `width` attribute of its `<svg>`, which the page's rules cap. The
 * widgets follow the document alone, so they change only with a transaction that changes the
 * document, and the width is written into a widget's own DOM, which ProseMirror leaves alone:
 * this plugin dispatches no transaction, so it never redraws the view or sets a selection. A
 * widget holds no text and is no node, so it is in no saved document, no copy and no node's text.
 */
export const cellLineWidthsPlugin = $prose(
  () =>
    new Plugin<DecorationSet>({
      key,
      state: {
        init: (_config, state) => cellBoxes(state.doc),
        apply(transaction, boxes) {
          return transaction.docChanged ? mapBoxes(boxes, transaction) : boxes;
        },
      },
      props: { decorations: (state) => key.getState(state) },
      view: (view) => ({ destroy: drawCellLineWidths(view.dom, "editor") }),
    })
);
