import type { Ctx } from "@milkdown/kit/ctx";
import { closeHistory } from "@milkdown/kit/prose/history";
import {
  Fragment,
  type Node as ProseMirrorNode,
  type ResolvedPos,
} from "@milkdown/kit/prose/model";
import {
  type Command,
  type EditorState,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import {
  addColumn,
  deleteColumn,
  deleteRow,
  isInTable,
  selectedRect,
  TableMap,
  type TableRect,
} from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { addRowWithAlignment, createTable } from "@milkdown/preset-gfm";
import { dispatchAsOwnUndoStep } from "./shared-undo";
import { markPromotionWrite, PROMOTION_TR_META } from "./structural-carry-plugin";

const ITEMS = [
  "add-row-above",
  "add-row-below",
  "add-column-left",
  "add-column-right",
  "delete-row",
  "delete-column",
] as const;
export type TableItem = (typeof ITEMS)[number];

export function caretParagraph(state: EditorState): ResolvedPos | undefined {
  const { $head, empty } = state.selection;
  if (empty && $head.parent.type === state.schema.nodes.paragraph) return $head;
}

/** An empty paragraph, or a slash query with the caret at its end. */
export function slashQuery({ parent, parentOffset }: ResolvedPos): string | undefined {
  const size = parent.content.size;
  if (size === 0) return "";
  if (parentOffset !== size) return;
  const text = parent.textContent;
  if (text.length === size && text.startsWith("/")) return text.slice(1);
}

function paragraphForTable(state: EditorState) {
  const $head = caretParagraph(state);
  const table = state.schema.nodes.table;
  if (!$head || !table || slashQuery($head) === undefined) return;
  const depth = $head.depth - 1;
  const index = $head.index(depth);
  try {
    if ($head.node(depth).canReplaceWith(index, index + 1, table)) return $head;
  } catch {
    // A collaborative edit can leave a typed block off its content rule.
  }
}

export function tableFitsAt(state: EditorState): boolean {
  return paragraphForTable(state) !== undefined;
}

export function insertTable(ctx: Ctx, state: EditorState): Transaction | undefined {
  const $head = paragraphForTable(state);
  if (!$head) return;
  const table = createTable(ctx, 3, 3);
  const unaligned = table.copy(
    Fragment.from(
      table.children.map((row) =>
        row.copy(
          Fragment.from(
            row.children.map((cell) =>
              cell.type.create({ ...cell.attrs, alignment: "none" }, cell.content, cell.marks)
            )
          )
        )
      )
    )
  );
  const pos = $head.before();
  const tr = state.tr.replaceWith(pos, $head.after(), unaligned);
  return selectCell(tr, pos + 1, 0, 0);
}

function rectAtCaret(state: EditorState): TableRect | undefined {
  if (!state.selection.empty || !isInTable(state)) return;
  return selectedRect(state);
}

function allowed(rect: TableRect, item: TableItem): boolean {
  switch (item) {
    case "add-row-above":
      return rect.top > 0;
    case "delete-row":
      return rect.map.height > 2;
    case "delete-column":
      return rect.map.width > 1;
    default:
      return true;
  }
}

export function tableItems(state: EditorState): TableItem[] {
  const rect = rectAtCaret(state);
  return rect ? ITEMS.filter((item) => allowed(rect, item)) : [];
}

/** Promote a body row without changing the text, inline nodes or marks in its cells. */
export function promotedHeader(
  body: ProseMirrorNode,
  priorHeader?: ProseMirrorNode
): ProseMirrorNode {
  const { table_header_row, table_header } = body.type.schema.nodes;
  const cells = body.children.map((cell, column) => {
    const prior = priorHeader?.maybeChild(column);
    const attrs = prior ? { ...cell.attrs, alignment: prior.attrs.alignment } : cell.attrs;
    return table_header.create(attrs, cell.content, cell.marks);
  });
  return table_header_row.create(body.attrs, cells, body.marks);
}

/** The transaction `command` would dispatch in `state`, dispatching nothing. */
export function capture(command: Command, state: EditorState): Transaction | undefined {
  let captured: Transaction | undefined;
  command(state, (tr) => {
    captured = tr;
  });
  return captured;
}

function selectCell(tr: Transaction, tableStart: number, row: number, column: number): Transaction {
  const table = tr.doc.nodeAt(tableStart - 1);
  if (!table) throw new Error("The table command did not leave a table");
  const map = TableMap.get(table);
  return finishAtCell(tr, tableStart + map.map[row * map.width + column]);
}

function finishAtCell(tr: Transaction, cellPos: number): Transaction {
  // The position in the cell's paragraph, past the cell and paragraph open tokens.
  tr.setSelection(TextSelection.create(tr.doc, cellPos + 2));
  // ProseMirror's own transaction flag: it shows the cell where the reader's pick put the caret.
  return closeHistory(tr).scrollIntoView();
}

export function tableItemTransaction(
  ctx: Ctx,
  state: EditorState,
  item: TableItem
): Transaction | undefined {
  const rect = rectAtCaret(state);
  if (!rect || !allowed(rect, item)) return;
  const { tableStart, table, top, left, map } = rect;
  let row = top;
  let column = left;
  let tr: Transaction | undefined;
  switch (item) {
    case "add-row-above":
    case "add-row-below":
      row = item === "add-row-above" ? top : rect.bottom;
      tr = addRowWithAlignment(ctx, state.tr, rect, row);
      break;
    case "add-column-left":
    case "add-column-right": {
      column = item === "add-column-left" ? left : rect.right;
      tr = addColumn(state.tr, rect, column);
      const updated = tr.doc.nodeAt(tableStart - 1);
      if (!updated) return;
      const next = TableMap.get(updated);
      for (let i = 0; i < next.height; ++i) {
        tr.setNodeAttribute(tableStart + next.map[i * next.width + column], "alignment", "none");
      }
      break;
    }
    case "delete-row":
      if (top === 0) {
        const header = table.child(0);
        const body = table.child(1);
        tr = state.tr.replaceWith(
          tableStart,
          tableStart + header.nodeSize + body.nodeSize,
          promotedHeader(body, header)
        );
        // A promotion: `run` marks its Yjs write for the promotion yield (./promotion-yield.ts).
        tr.setMeta(PROMOTION_TR_META, true);
      } else {
        tr = capture(deleteRow, state);
        row = Math.min(top, map.height - 2);
      }
      break;
    case "delete-column":
      tr = capture(deleteColumn, state);
      column = Math.min(left, map.width - 2);
      break;
  }
  return tr && selectCell(tr, tableStart, row, column);
}

/** Dispatches `tr`, where there is one, as an undo step of its own; a header-row delete's write
 *  marked as a promotion (`PROMOTION_TR_META`). */
export function run(view: EditorView, tr: Transaction | undefined): boolean {
  if (!tr) return false;
  if (tr.getMeta(PROMOTION_TR_META) === true) {
    markPromotionWrite(view, () => dispatchAsOwnUndoStep(view, tr));
  } else {
    dispatchAsOwnUndoStep(view, tr);
  }
  return true;
}

export function runTableInsert(view: EditorView, ctx: Ctx): boolean {
  return !view.isDestroyed && view.editable && run(view, insertTable(ctx, view.state));
}

export function runTableAction(view: EditorView, ctx: Ctx, item: TableItem): boolean {
  return (
    !view.isDestroyed && view.editable && run(view, tableItemTransaction(ctx, view.state, item))
  );
}
