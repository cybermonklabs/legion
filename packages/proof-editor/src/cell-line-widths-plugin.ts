import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { CELL_LINE_CLASS, cellLineBox, drawCellLineWidths } from "./cell-line-widths";

const key = new PluginKey<DecorationSet>("cell-line-widths");

/** One box for every cell: boxes are interchangeable, so ProseMirror keeps the drawn one, and
 *  the width written on it, for as long as its cell stands. */
const BOX_SPEC = { ignoreSelection: true, key: CELL_LINE_CLASS, side: 1 };

function drawBox(view: EditorView): HTMLElement {
  return cellLineBox(view.dom.ownerDocument);
}

/** A box at the end of each table cell's content, after the cell's paragraph. */
function cellBoxes(doc: ProseMirrorNode): DecorationSet {
  const boxes: Decoration[] = [];
  doc.descendants((node, position) => {
    const role = node.type.spec.tableRole;
    if (role === "cell" || role === "header_cell") {
      boxes.push(Decoration.widget(position + node.nodeSize - 1, drawBox, BOX_SPEC));
      return false;
    }
    return !node.inlineContent;
  });
  return DecorationSet.create(doc, boxes);
}

/**
 * The one-line width of each table cell, for the page's table rules (`./cell-line-widths.ts`).
 * A host writes nothing into the editor's DOM, so the width goes on a hidden, empty widget at the
 * end of each cell, which the page's rules size to the width, up to their cap. The widgets follow
 * the document alone, so they change only with a transaction that changes the document, and the
 * width is written into a widget's own DOM, which ProseMirror leaves alone: this plugin
 * dispatches no transaction, so it never redraws the view or sets a selection. A widget holds no
 * text and is no node, so it is in no saved document, no copy and no node's text.
 */
export const cellLineWidthsPlugin = $prose(
  () =>
    new Plugin<DecorationSet>({
      key,
      state: {
        init: (_config, state) => cellBoxes(state.doc),
        apply(transaction, boxes) {
          return transaction.docChanged ? cellBoxes(transaction.doc) : boxes;
        },
      },
      props: { decorations: (state) => key.getState(state) },
      view: (view) => ({ destroy: drawCellLineWidths(view.dom, "editor") }),
    })
);
