import { $prose } from "@milkdown/kit/utils";
import { isHistoryTransaction } from "@milkdown/prose/history";
import { keydownHandler } from "@milkdown/prose/keymap";
import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/prose/model";
import {
  type Command,
  type EditorState,
  Plugin,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/prose/state";
import {
  __fixTable,
  __normalizeSelection,
  CellSelection,
  cellAround,
  inSameTable,
  TableMap,
  tableEditing,
} from "@milkdown/prose/tables";
import { Mapping } from "@milkdown/prose/transform";
import type { EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { normalizeTableIn } from "./table-frame-protection";

export const DOCUMENT_LOAD_META = "proof-editor:document-load";

export function isADocumentLoad(transaction: Transaction): boolean {
  return (
    (transaction.getMeta("appendedTransaction") ?? transaction).getMeta(DOCUMENT_LOAD_META) === true
  );
}

function tableLacksOnlyCells(table: ProseMirrorNode): boolean {
  const { problems } = TableMap.get(table);
  if (problems === null) return true;
  for (let i = 0; i < problems.length; i++) if (problems[i].type !== "missing") return false;
  return true;
}

function eachTable(
  node: ProseMirrorNode,
  pos: number,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  if (node.type.spec.tableRole === "table") return visit(node, pos);
  if (node.inlineContent) return true;
  for (let i = 0, at = pos + 1; i < node.childCount; i++) {
    const child = node.child(i);
    if (!eachTable(child, at, visit)) return false;
    at += child.nodeSize;
  }
  return true;
}

function eachTableOfChangedDescendants(
  before: ProseMirrorNode,
  doc: ProseMirrorNode,
  start: number,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  outer: for (let i = 0, j = 0, pos = start; i < doc.childCount; i++) {
    const child = doc.child(i);
    const at = pos;
    pos += child.nodeSize;
    for (let scan = j, end = Math.min(before.childCount, i + 3); scan < end; scan++) {
      if (before.child(scan) === child) {
        j = scan + 1;
        continue outer;
      }
    }
    const old = j < before.childCount ? before.child(j) : undefined;
    const went =
      old?.sameMarkup(child) && child.type.spec.tableRole !== "table" && !child.inlineContent
        ? eachTableOfChangedDescendants(old, child, at + 1, visit)
        : eachTable(child, at, visit);
    if (!went) return false;
  }
  return true;
}

const tablesOfBefore = new WeakMap<ProseMirrorNode, Set<ProseMirrorNode>>();

export function eachChangedTable(
  before: ProseMirrorNode,
  doc: ProseMirrorNode,
  visit: (table: ProseMirrorNode, pos: number) => boolean
): boolean {
  return eachTableOfChangedDescendants(before, doc, 0, (table, pos) => {
    return tablesOf(before).has(table) || visit(table, pos);
  });
}

export function tablesOf(before: ProseMirrorNode): Set<ProseMirrorNode> {
  const known = tablesOfBefore.get(before);
  if (known !== undefined) return known;
  const tables = new Set<ProseMirrorNode>();
  eachTable(before, -1, (old) => {
    tables.add(old);
    return true;
  });
  tablesOfBefore.set(before, tables);
  return tables;
}

function lacksOnlyCells(before: ProseMirrorNode, doc: ProseMirrorNode): boolean {
  return eachChangedTable(before, doc, tableLacksOnlyCells);
}

function waitsForAnEdit(
  transactions: readonly Transaction[],
  before: ProseMirrorNode,
  doc: ProseMirrorNode
): boolean {
  let byAnotherWriter = false;
  for (const transaction of transactions) {
    if (isADocumentLoad(transaction)) return true;
    const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
    const sync = root.getMeta(ySyncPluginKey) as
      | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
      | undefined;
    byAnotherWriter ||= sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true;
  }
  return byAnotherWriter && lacksOnlyCells(before, doc);
}

function mappingBack(transactions: readonly Transaction[]): Mapping {
  const forward = new Mapping();
  for (const transaction of transactions) forward.appendMapping(transaction.mapping);
  return forward.invert();
}

function keptFrom(
  node: ProseMirrorNode,
  pos: number,
  back: Mapping,
  before: ProseMirrorNode,
  role: "row" | "table"
): ProseMirrorNode | null {
  const opening = back.mapResult(pos, 1);
  const atOpening = opening.deleted ? null : before.nodeAt(opening.pos);
  if (atOpening?.type.spec.tableRole === role) return atOpening;
  const closing = back.mapResult(pos + node.nodeSize, -1);
  const atClosing = closing.deleted ? null : before.resolve(closing.pos).nodeBefore;
  return atClosing?.type.spec.tableRole === role ? atClosing : null;
}

function repairChangedTables(
  transactions: readonly Transaction[],
  before: ProseMirrorNode,
  state: EditorState
): Transaction | undefined {
  if (before === state.doc) return undefined;
  const undoesOrRedoes = transactions.some((transaction) => {
    const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
    const sync = root.getMeta(ySyncPluginKey) as { isUndoRedoOperation?: boolean } | undefined;
    return isHistoryTransaction(root) || sync?.isUndoRedoOperation === true;
  });
  let back: Mapping | undefined;
  let tr: Transaction | undefined;
  eachTableOfChangedDescendants(before, state.doc, 0, (table, pos) => {
    if (TableMap.get(table).problems === null) return true;
    const rowStarts: number[] = [];
    for (let index = 0, at = pos + 1; index < table.childCount; index++) {
      rowStarts.push(at);
      at += table.child(index).nodeSize;
    }
    tr = __fixTable(state, table, pos, tr, (index) => {
      if (undoesOrRedoes) return false;
      back ??= mappingBack(transactions);
      const row = table.child(index);
      const old =
        keptFrom(row, rowStarts[index], back, before, "row") ??
        (index === 0 && row.childCount === 0
          ? (keptFrom(table, pos, back, before, "table")?.firstChild ?? null)
          : null);
      return old !== null && old.childCount > row.childCount;
    });
    return true;
  });
  return tr;
}

const MISSING_SLOT = 0;

type Axis = "horiz" | "vert";
type Direction = 1 | -1;

function nextSlot($cell: ResolvedPos, axis: Axis, dir: Direction): number | null {
  return TableMap.get($cell.node(-1)).nextCell($cell.pos - $cell.start(-1), axis, dir);
}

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

function caretPastAMissingSlot(dir: Direction): Command {
  return (state, dispatch, view) => {
    if (view === undefined || !state.selection.empty) return false;
    const cell = cellAtEdge(view, "vert", dir);
    if (cell === null) return false;
    const $cell = state.doc.resolve(cell);
    if (nextSlot($cell, "vert", dir) !== MISSING_SLOT) return false;
    const $past = state.doc.resolve(dir > 0 ? $cell.after(-1) : $cell.before(-1));
    const past = Selection.findFrom($past, dir);
    // as prosemirror-tables' `arrow` does, not the page's saved place.
    if (past !== null && dispatch) dispatch(state.tr.setSelection(past).scrollIntoView());
    return true;
  };
}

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
    if (nextSlot(cells.$headCell, axis, dir) !== MISSING_SLOT) return false;
    // selected, as prosemirror-tables' `shiftArrow` does, not the page's saved place.
    if (cells !== selection && dispatch) dispatch(state.tr.setSelection(cells).scrollIntoView());
    return true;
  };
}

const missingSlotArrows = keydownHandler({
  ArrowUp: caretPastAMissingSlot(-1),
  ArrowDown: caretPastAMissingSlot(1),
  "Shift-ArrowLeft": cellSelectionPastAMissingSlot("horiz", -1),
  "Shift-ArrowRight": cellSelectionPastAMissingSlot("horiz", 1),
  "Shift-ArrowUp": cellSelectionPastAMissingSlot("vert", -1),
  "Shift-ArrowDown": cellSelectionPastAMissingSlot("vert", 1),
});

const ALLOW_TABLE_NODE_SELECTION = true;

function cellAtPointer(view: EditorView, event: MouseEvent): ResolvedPos | null {
  const hit = view.posAtCoords({ left: event.clientX, top: event.clientY });
  if (hit === null) return null;
  const doc = view.state.doc;
  return (
    (hit.inside >= 0 ? cellAround(doc.resolve(hit.inside)) : null) ??
    cellAround(doc.resolve(hit.pos))
  );
}

function pointerOnCellText(event: MouseEvent): boolean {
  const target = event.target;
  if (!(target instanceof Element) || target.closest("td, th") === null) return false;
  const doc = target.ownerDocument;
  const text = doc.createTreeWalker(target, NodeFilter.SHOW_TEXT);
  const range = doc.createRange();
  for (let node = text.nextNode(); node !== null; node = text.nextNode()) {
    range.selectNodeContents(node);
    for (const rect of range.getClientRects()) {
      if (
        rect.width > 0 &&
        event.clientX >= rect.left &&
        event.clientX <= rect.right &&
        event.clientY >= rect.top &&
        event.clientY <= rect.bottom
      ) {
        return true;
      }
    }
  }
  return false;
}

export const proofTableEditingPlugin = (selectsWords?: (view: EditorView) => boolean) =>
  $prose(() => {
    const tables = tableEditing({ allowTableNodeSelection: ALLOW_TABLE_NODE_SELECTION });
    const keyDown = tables.spec.props?.handleKeyDown;
    const tableEvents = tables.spec.props?.handleDOMEvents;
    let textStart: ResolvedPos | null = null;
    return new Plugin({
      ...tables.spec,
      props: {
        ...tables.spec.props,
        handleDOMEvents: selectsWords
          ? {
              ...tableEvents,
              mousedown(view, event) {
                textStart = null;
                if (
                  selectsWords(view) &&
                  event.button === 0 &&
                  !event.shiftKey &&
                  !event.ctrlKey &&
                  !event.metaKey &&
                  !event.altKey &&
                  pointerOnCellText(event)
                ) {
                  textStart = cellAtPointer(view, event);
                  if (textStart !== null) return false;
                }
                return tableEvents?.mousedown?.call(this, view, event);
              },
              dragstart() {
                textStart = null;
                return false;
              },
              mouseup(view, event) {
                const start = textStart;
                textStart = null;
                if (start === null || start.doc !== view.state.doc || pointerOnCellText(event)) {
                  return false;
                }
                const end = cellAtPointer(view, event);
                if (end === null || start.pos === end.pos || !inSameTable(start, end)) return false;
                view.dispatch(view.state.tr.setSelection(new CellSelection(start, end)));
                return true;
              },
            }
          : tableEvents,
        handleKeyDown(view, event) {
          if (missingSlotArrows(view, event)) return true;
          return keyDown?.call(this, view, event);
        },
      },
      appendTransaction(transactions, oldState, newState) {
        if (waitsForAnEdit(transactions, oldState.doc, newState.doc)) return null;
        const repair = repairChangedTables(transactions, oldState.doc, newState);
        const normalized = __normalizeSelection(newState, repair, ALLOW_TABLE_NODE_SELECTION);
        return normalized == null ? normalized : normalizeTableIn(normalized);
      },
    });
  });
