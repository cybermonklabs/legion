/**
 * prosemirror-tables' `tableEditing`, as `@milkdown/preset-gfm`'s `tableEditingPlugin` registers
 * it (`allowTableNodeSelection: true`, so a whole table can stay node-selected), whose repair
 * waits for this reader's first edit of a table rather than running on a load or on another
 * writer's change.
 *
 * `tableEditing` runs `fixTables` after every transaction that changes a table, and a table with a
 * header row alone reads, in the headless engine and in Go's parse
 * (`packages/envoy/internal/dispatch/pmdoc/parse.go`, `parseTable`), as that row and one empty
 * body row, which `fixTables` fills with a cell for each column. So, unwrapped, the live editor
 * would read such a table otherwise than every other reader of the same document, and its
 * binding would write that repair to the Yjs document as a version no one made.
 *
 * The repair runs after a local edit, a paste, a local undo and a redo, and skips a load and
 * another writer's change, so a table another writer sent waits for this reader's first edit of
 * it, as a table does after an open, and that edit changes the table in any case. A load is not
 * an edit: `setMarkdown` and `setDocumentJSON` (./lib.ts) mark the transaction that loads their
 * document with `DOCUMENT_LOAD_META`, and so does the live document's first sync on each batch
 * that builds it (./progressive-build.ts, `place`). Nor is another writer's change an edit of this
 * reader's: y-prosemirror marks each change it applies from the Yjs document with
 * `ySyncPluginKey`'s `isChangeOrigin` (`sync-plugin.js`, `_typeChanged`), and the progressive
 * build marks another person's change it applies before the binding exists the same way
 * (./progressive-build.ts, `change`). A change a person makes in a live editor already carries
 * that editor's repair, so only a writer with no live editor, such as an agent writing through
 * the API, sends a header-only table, and every editor open on the document would otherwise
 * write the same repair, each as a version nobody made. y-prosemirror marks a local undo or redo
 * `isChangeOrigin` too, with `isUndoRedoOperation` beside it, so the skip reads both: a table a
 * local undo or redo brings back, such as one the reader deleted, is repaired as after any local
 * change.
 *
 * ProseMirror calls `appendTransaction` again with only the transactions appended since its last
 * call, each naming the transaction it was appended to as `appendedTransaction`
 * (`prosemirror-state`'s `applyTransaction`). The block-id plugin is registered after this one
 * and appends a transaction, unmarked, that stamps the blocks `setMarkdown` and
 * `setDocumentJSON` load (./editor/schema/block-ids-plugin.ts), so the guard reads the marks off
 * that root as well, as `./record-mark-history.ts` reads it: a guard reading only its own
 * transactions would let the repair run on that second call.
 *
 * No key and no drag takes a cell from a missing slot of an unrepaired table: a slot of the
 * table's grid that no cell fills, such as each of the two under a header row alone, or the one
 * after a short row's last cell, which prosemirror-tables' `TableMap` holds as `0`, the offset of
 * the table's first row. Its arrows take that `0` for the next cell, so the wrapped
 * `handleKeyDown` answers those arrows itself (`missingSlotArrows`), before `tableEditing`'s. A
 * cell selection, a drag's or any other, holds the cells of its rectangle as
 * `TableMap.cellsInRect` lists them, and the repository's patch of prosemirror-tables keeps that
 * list from naming a missing slot (`patches/prosemirror-tables@1.8.5.patch` at the root,
 * docs/upstream.md).
 */

import { $prose } from "@milkdown/kit/utils";
import { keydownHandler } from "@milkdown/prose/keymap";
import type { ResolvedPos } from "@milkdown/prose/model";
import {
  type Command,
  Plugin,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/prose/state";
import { CellSelection, TableMap, tableEditing } from "@milkdown/prose/tables";
import type { EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

/** The meta `setMarkdown` and `setDocumentJSON` (./lib.ts) set on the transaction that loads
 *  their document, and the live build (./progressive-build.ts) on each batch of the live
 *  document's first sync. It is not the `"document-load"` meta that
 *  ./editor/schema/block-ids-plugin.ts reads (`tr.getMeta("document-load")`), on which the
 *  block-id plugin stamps nothing, so the blocks `setMarkdown` and `setDocumentJSON` load still
 *  get their ids. */
export const DOCUMENT_LOAD_META = "proof-editor:document-load";

/** Whether `transaction`, or the transaction it was appended to, is a document load or another
 *  writer's change, after either of which the repair waits for this reader's first edit. */
function waitsForAnEdit(transaction: Transaction): boolean {
  const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
  if (root.getMeta(DOCUMENT_LOAD_META) === true) return true;
  const sync = root.getMeta(ySyncPluginKey) as
    | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
    | undefined;
  return sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true;
}

/** What prosemirror-tables' `TableMap` holds for a slot of the table's grid that no cell fills,
 *  and what `TableMap.nextCell` answers where the next slot is one: the offset of the table's
 *  first row, which is no cell's, since each cell starts inside its row. */
const MISSING_SLOT = 0;

type Axis = "horiz" | "vert";
/** Towards the table's end (1: right or down) or its start (-1: left or up). */
type Direction = 1 | -1;

/** The slot next to the cell at `$cell`, along `axis` in the direction `dir`, as
 *  `TableMap.nextCell` answers it: a cell's offset in its table, `MISSING_SLOT`, or null at the
 *  table's edge. */
function nextSlot($cell: ResolvedPos, axis: Axis, dir: Direction): number | null {
  return TableMap.get($cell.node(-1)).nextCell($cell.pos - $cell.start(-1), axis, dir);
}

/** Whether the cell selection from the cell at `$anchorCell` to the slot `head` of its table
 *  would hold a missing slot: `head` itself, or one inside the rectangle the two span, which
 *  prosemirror-tables' `CellSelection` takes, with every slot of its rectangle, for a cell. */
function holdsAMissingSlot($anchorCell: ResolvedPos, head: number): boolean {
  if (head === MISSING_SLOT) return true;
  const map = TableMap.get($anchorCell.node(-1));
  const anchor = $anchorCell.pos - $anchorCell.start(-1);
  const { left, top, right, bottom } = map.rectBetween(anchor, head);
  for (let row = top; row < bottom; row++) {
    for (let column = left; column < right; column++) {
      if (map.map[row * map.width + column] === MISSING_SLOT) return true;
    }
  }
  return false;
}

/** The position before the cell whose edge the head of `view`'s text selection stands at, along
 *  `axis` in the direction `dir`, or null where it stands short of that edge or in no cell. A
 *  copy of prosemirror-tables' `atEndOfCell` (src/input.ts), which it does not export. */
function cellAtEdge(view: EditorView, axis: Axis, dir: Direction): number | null {
  const { selection } = view.state;
  if (!(selection instanceof TextSelection)) return null;
  const { $head } = selection;
  for (let depth = $head.depth - 1; depth >= 0; depth--) {
    const parent = $head.node(depth);
    const index = dir < 0 ? $head.index(depth) : $head.indexAfter(depth);
    if (index !== (dir < 0 ? 0 : parent.childCount)) return null;
    const role = parent.type.spec.tableRole;
    if (role === "cell" || role === "header_cell") {
      const towards = axis === "vert" ? (dir > 0 ? "down" : "up") : dir > 0 ? "right" : "left";
      return view.endOfTextblock(towards) ? $head.before(depth) : null;
    }
  }
  return null;
}

/**
 * A plain vertical arrow where prosemirror-tables' `arrow` would take a missing slot: a caret at
 * its cell's edge in the direction `dir`, with a missing slot next. `arrow` resolves the
 * `MISSING_SLOT` that `TableMap.nextCell` answers as a position, the table's start, so ArrowDown
 * from a header cell of a header-only table puts the caret at the start of the table's first cell.
 * Here the caret leaves the table in the arrow's direction, for the nearest place past the table
 * that holds a selection, as `arrow` leaves it at the table's edge. Where the document holds
 * nothing past the table the caret stays: `arrow`'s `Selection.near` would then turn back into
 * the table, to the end of its last cell or the start of its first, another cell than the
 * reader's. `arrow` reads a slot nowhere else: it moves a caret left or right by a position, and
 * collapses a cell selection into its head cell.
 */
function caretPastAMissingSlot(dir: Direction): Command {
  return (state, dispatch, view) => {
    if (view === undefined || !state.selection.empty) return false;
    const cell = cellAtEdge(view, "vert", dir);
    if (cell === null) return false;
    const $cell = state.doc.resolve(cell);
    if (nextSlot($cell, "vert", dir) !== MISSING_SLOT) return false;
    const $past = state.doc.resolve(dir > 0 ? $cell.after(-1) : $cell.before(-1));
    const past = Selection.findFrom($past, dir);
    // ProseMirror's own transaction flag: it shows the caret the reader's arrow key just moved,
    // as prosemirror-tables' `arrow` does, not the page's saved place.
    if (past !== null && dispatch) dispatch(state.tr.setSelection(past).scrollIntoView());
    return true;
  };
}

/**
 * Shift with an arrow where prosemirror-tables' `shiftArrow` would take a missing slot: a cell
 * selection, or a text selection whose head stands at its cell's edge along `axis` in the
 * direction `dir`, that the arrow would extend to or over a missing slot. `shiftArrow` takes the
 * `MISSING_SLOT` next to the head cell for the new head cell, and the cell selection it builds
 * then holds the table's whole first row as one cell, which Backspace or a typed character
 * replaces; so does one it extends to a cell whose rectangle with the anchor cell spans a missing
 * slot. Here a cell selection stays as it is, ending at its last cell, and the text selection
 * becomes the selection of its cell, the one `shiftArrow` extends from.
 */
function cellSelectionPastAMissingSlot(axis: Axis, dir: Direction): Command {
  return (state, dispatch, view) => {
    if (view === undefined) return false;
    const { selection } = state;
    let cells: CellSelection;
    if (selection instanceof CellSelection) {
      cells = selection;
    } else {
      const cell = cellAtEdge(view, axis, dir);
      if (cell === null) return false;
      cells = new CellSelection(state.doc.resolve(cell));
    }
    const head = nextSlot(cells.$headCell, axis, dir);
    if (head === null || !holdsAMissingSlot(cells.$anchorCell, head)) return false;
    // ProseMirror's own transaction flag: it shows the cell the reader's Shift+arrow just
    // selected, as prosemirror-tables' `shiftArrow` does, not the page's saved place.
    if (cells !== selection && dispatch) dispatch(state.tr.setSelection(cells).scrollIntoView());
    return true;
  };
}

/** Answers each arrow that prosemirror-tables would move to or over a missing slot, which is
 *  every binding of its keymap that reads the next slot (`arrow` on the vertical axis,
 *  `shiftArrow` on both), and no other key: any other arrow is `tableEditing`'s own. The bindings
 *  are read as prosemirror-tables' own are, by prosemirror-keymap's `keydownHandler`, so an arrow
 *  with Mod or Alt held is none of them. */
const missingSlotArrows = keydownHandler({
  ArrowUp: caretPastAMissingSlot(-1),
  ArrowDown: caretPastAMissingSlot(1),
  "Shift-ArrowLeft": cellSelectionPastAMissingSlot("horiz", -1),
  "Shift-ArrowRight": cellSelectionPastAMissingSlot("horiz", 1),
  "Shift-ArrowUp": cellSelectionPastAMissingSlot("vert", -1),
  "Shift-ArrowDown": cellSelectionPastAMissingSlot("vert", 1),
});

/** `tableEditing({ allowTableNodeSelection: true })` with its key, state and props, whose
 *  `appendTransaction` does nothing after a load or another writer's change, and whose
 *  `handleKeyDown` offers each key to `missingSlotArrows` first, so that a key it answers reaches
 *  neither prosemirror-tables nor the browser. */
export const proofTableEditingPlugin = $prose(() => {
  const tables = tableEditing({ allowTableNodeSelection: true });
  const repair = tables.spec.appendTransaction;
  const keyDown = tables.spec.props?.handleKeyDown;
  return new Plugin({
    ...tables.spec,
    props: {
      ...tables.spec.props,
      handleKeyDown(view, event) {
        if (missingSlotArrows(view, event)) return true;
        return keyDown?.call(this, view, event);
      },
    },
    appendTransaction(transactions, oldState, newState) {
      if (repair === undefined || transactions.some(waitsForAnEdit)) return null;
      return repair.call(this, transactions, oldState, newState);
    },
  });
});
