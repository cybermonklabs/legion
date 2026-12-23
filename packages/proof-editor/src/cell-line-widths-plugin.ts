import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { CELL_LINE_CLASS, drawCellLineWidths, editorCellLineBox } from "./cell-line-widths";

const key = new PluginKey<DecorationSet>("cell-line-widths");

const BOX_SPEC = { ignoreSelection: true, key: CELL_LINE_CLASS, side: 1 };

function drawBox(view: EditorView): HTMLElement {
  return editorCellLineBox(view.dom.ownerDocument);
}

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

function cellBoxes(doc: ProseMirrorNode): DecorationSet {
  const boxes: Decoration[] = [];
  cellsBetween(doc, 0, doc.content.size, (position, size) => {
    boxes.push(Decoration.widget(position + size - 1, drawBox, BOX_SPEC));
  });
  return DecorationSet.create(doc, boxes);
}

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
