import { CellSelection } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { documentQuoteRange } from "./quote-selection";

export interface QuoteTableSelection {
  readonly startCell: number;
  readonly endCell: number;
  readonly ranges: readonly { from: number; to: number; dom: Range }[];
}

export interface DocumentQuoteSelection {
  readonly range: Range;
  readonly table: QuoteTableSelection | undefined;
}

export function documentQuoteSelection(view: EditorView): DocumentQuoteSelection | undefined {
  const range = documentQuoteRange(view.dom);
  const selection = view.state.selection;
  if (selection instanceof CellSelection) {
    const { $anchorCell, $headCell } = selection;
    const primary = view.nodeDOM($headCell.pos);
    const native = view.dom.ownerDocument.getSelection();
    if (
      primary instanceof HTMLElement &&
      native?.anchorNode != null &&
      native.focusNode !== null &&
      primary.contains(native.anchorNode) &&
      primary.contains(native.focusNode)
    ) {
      const ranges = [];
      for (const { $from, $to } of selection.ranges) {
        const cell = view.nodeDOM($from.pos - 1);
        if (!(cell instanceof HTMLElement) || cell.closest(".ProseMirror") !== view.dom) {
          return undefined;
        }
        const dom = view.dom.ownerDocument.createRange();
        dom.selectNodeContents(cell);
        ranges.push({ from: $from.pos - 1, to: $to.pos + 1, dom });
      }
      ranges.sort((left, right) => left.from - right.from);
      const first = ranges[0];
      if (first !== undefined && ranges.some(({ dom }) => dom.toString().trim() !== "")) {
        const table: QuoteTableSelection = {
          startCell: Math.min($anchorCell.pos, $headCell.pos),
          endCell: Math.max($anchorCell.pos, $headCell.pos),
          ranges,
        };
        return { range: range ?? first.dom, table };
      }
    }
  }
  return range === undefined ? undefined : { range, table: undefined };
}
