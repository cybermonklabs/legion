import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { keydownHandler } from "@milkdown/kit/prose/keymap";
import {
  EditorState,
  NodeSelection,
  Plugin,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { BLOCK_ID_DOM_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { editSelectedListItems } from "./list-tab";
import { isListTabExit } from "./list-tab-exit";
import {
  canFold,
  changeRowFolds,
  foldHides,
  outlineFoldsKey,
  toggleFold,
  visibleSiblings,
} from "./outliner-folds";
import { moveDirection } from "./outliner-keys";
import { firstChildRow, OUTLINE_ROW_ATTR, outlineRowAt } from "./outliner-row-types";
import { moveSelectedOutline, sectionEnd, selectedOutlineNodes } from "./outliner-structure";
import { zoomKeepsRow } from "./outliner-zoom";
import { readThePage } from "./progressive-build";
import { asElement } from "./record-mark-target";
import { rowKeys } from "./row-keys";
import {
  type DocumentRow,
  relocateRows,
  rowIndex,
  selectedRows,
  setRowSelection,
} from "./row-selection";
import { deleteRows, headingLevel, indentParagraphs, splitOutlineRow } from "./row-transactions";
import { dispatchAsOwnUndoStep, undoEditor } from "./shared-undo";

const tabStops = "a[href], button, input, select, textarea, [tabindex], [contenteditable=true]";

function leaveEditor(view: EditorView): void {
  const frame = view.dom.closest(".proof-editor") ?? view.dom;
  const after = Array.from(view.dom.ownerDocument.querySelectorAll<HTMLElement>(tabStops)).find(
    (candidate) =>
      !frame.contains(candidate) &&
      (frame.compareDocumentPosition(candidate) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
      candidate.tabIndex >= 0 &&
      !candidate.matches(":disabled") &&
      !candidate.closest("[inert]") &&
      candidate.getClientRects().length > 0 &&
      getComputedStyle(candidate).visibility === "visible"
  );
  view.dispatch(setRowSelection(view.state.tr, []));
  if (after) after.focus();
  else view.dom.blur();
}

function select(view: EditorView, rows: readonly DocumentRow[], scroll = false): void {
  if (rows.length && !view.hasFocus()) view.focus();
  const tr = setRowSelection(view.state.tr, rows).setMeta("addToHistory", false);
  if (scroll) tr.scrollIntoView();
  view.dispatch(tr);
}

function visibleRows(view: EditorView): DocumentRow[] {
  const { state } = view;
  const block = `[${BLOCK_ID_DOM_ATTR}]`;
  const concealment = `:is([hidden], [${OUTLINE_HIDDEN_ATTR}])`;
  const hidden = new Set(
    Array.from(
      view.dom.querySelectorAll(`${concealment}${block}, ${concealment} ${block}`),
      (node) => node.getAttribute(BLOCK_ID_DOM_ATTR)
    )
  );
  return rowIndex(state.doc).rows.filter(
    ({ node, pos }) =>
      zoomKeepsRow(state, pos) && !foldHides(state, pos) && !hidden.has(blockIdOf(node))
  );
}

function joinAboveFold(view: EditorView): Transaction | undefined {
  const { state } = view;
  const { doc, selection } = state;
  if (!(selection instanceof TextSelection) || selection.$cursor?.parentOffset !== 0)
    return undefined;
  const folds = outlineFoldsKey.getState(state);
  if (!folds?.folds.size) return undefined;
  const cursor = selection.$cursor;
  const current = outlineRowAt(cursor);
  if (!current) return undefined;
  const { node, pos } = current;
  const end = pos + node.nodeSize;
  const listItem = node.type.name === "list_item";
  if (listItem) {
    if (node.childCount !== 1 || node.firstChild !== cursor.parent || node.attrs.checked === true)
      return undefined;
  } else if (node.type.name !== "heading" || sectionEnd(doc, pos) !== end) {
    return undefined;
  }

  const visible = visibleRows(view);
  const index = visible.findIndex((row) => row.pos === pos);
  if (index <= 0) return undefined;
  const above = visible[index - 1];
  if (
    node.type !== above.node.type ||
    (!listItem && node.attrs.level !== above.node.attrs.level) ||
    visible[index].parent !== above.parent ||
    !folds.folds.has(above.pos) ||
    !doc.resolve(pos).sameParent(doc.resolve(above.pos)) ||
    sectionEnd(doc, above.pos) !== pos
  )
    return undefined;

  const title = listItem ? above.node.firstChild : above.node;
  if (title?.type !== cursor.parent.type) return undefined;
  if (listItem && (node.attrs.checked == null) !== (above.node.attrs.checked == null))
    return undefined;
  const caret = above.pos + (listItem ? 2 : 1) + title.content.size;
  const tr = state.tr.delete(pos, end).insert(caret, cursor.parent.content);
  return tr.setSelection(TextSelection.create(tr.doc, caret)).scrollIntoView();
}

function editRow(view: EditorView, row: DocumentRow): void {
  if (!view.editable) return;
  const { node, pos } = row;
  const { doc } = view.state;
  const text = node.isTextblock ? node : firstChildRow(node) > 0 ? node.firstChild : null;
  const inside = text
    ? pos + (node === text ? 1 : 2) + text.content.size
    : node.isLeaf
      ? undefined
      : Selection.findFrom(doc.resolve(pos + 1), 1, true)?.$from.end();
  if (inside === undefined || inside >= pos + node.nodeSize) return;
  if (foldHides(view.state, inside)) return;
  const tr = view.state.tr.setSelection(TextSelection.create(doc, inside));
  view.dispatch(setRowSelection(tr, []).setMeta("addToHistory", false).scrollIntoView());
  view.focus();
}

function indentGroup(
  state: EditorState,
  rows: readonly DocumentRow[],
  outdent: boolean
): Transaction | undefined {
  switch (rows[0]?.node.type.name) {
    case "heading":
      return headingLevel(state, rows, outdent ? -1 : 1);
    case "list_item":
      return editSelectedListItems(state, rows, outdent);
    case "paragraph":
      return outdent ? undefined : indentParagraphs(state, rows);
    default:
      return undefined;
  }
}

function changeIndent(
  view: EditorView,
  rows: readonly DocumentRow[],
  outdent: boolean
): Transaction | undefined {
  const { state } = view;
  if (rows.length === 1) return indentGroup(state, rows, outdent);
  const headings = rows.filter(({ node }) => node.type.name === "heading");
  const tr = headings.length ? headingLevel(state, headings, outdent ? -1 : 1) : state.tr;
  if (!tr) return undefined;
  const groups: DocumentRow[][] = [];
  for (const row of [...rows].sort((a, b) => a.pos - b.pos)) {
    if (row.node.type.name === "heading") continue;
    const group = groups.at(-1);
    const last = group?.at(-1);
    if (
      group &&
      last &&
      last.node.type === row.node.type &&
      row.pos === last.pos + last.node.nodeSize &&
      row.parent === last.parent
    )
      group.push(row);
    else groups.push([row]);
  }
  for (const group of groups.reverse()) {
    const pending = EditorState.create({
      doc: tr.doc,
      selection: new GapCursor(tr.doc.resolve(group[0].pos)),
    });
    const change = indentGroup(pending, group, outdent);
    if (!change) return undefined;
    for (const step of change.steps) tr.step(step);
  }
  return tr.scrollIntoView();
}

function applyRowEdit(
  view: EditorView,
  tr: Transaction | undefined,
  rows: readonly DocumentRow[]
): void {
  if (!tr) return;
  dispatchAsOwnUndoStep(view, tr);
  const visible = new Set(visibleRows(view).map(({ pos }) => pos));
  const moved = relocateRows(view.state.doc, rows).filter(({ pos }) => visible.has(pos));
  select(view, moved, moved.length > 0);
}

function moveRows(
  view: EditorView,
  direction: -1 | 1,
  selected: readonly DocumentRow[]
): Transaction | undefined {
  const { state } = view;
  return keepRowParents(
    state,
    moveSelectedOutline(state, direction, visibleSiblings(state), {
      selected,
      visible: visibleRows(view),
    })
  );
}

function keepRowParents(
  state: EditorState,
  tr: Transaction | undefined,
  positions?: ReadonlySet<number>
): Transaction | undefined {
  if (!tr) return undefined;
  const before = rowIndex(state.doc).rows;
  const after = rowIndex(tr.doc).byId;
  for (const { pos, node, parent } of before) {
    if (positions && !positions.has(pos)) continue;
    const id = blockIdOf(node);
    if (id === null) continue;
    const moved = after.get(id);
    if (
      !moved ||
      (moved.parent && blockIdOf(moved.parent.node)) !== (parent && blockIdOf(parent.node))
    )
      return undefined;
  }
  return tr;
}

function navigate(
  view: EditorView,
  row: DocumentRow,
  selected: readonly DocumentRow[],
  key: string
): boolean {
  const next = rowKeys.next.keys.find((value) => value === key);
  const previous = rowKeys.previous.keys.find((value) => value === key);
  const take = key === rowKeys.takeNext.key || key === rowKeys.takeAbove.key;
  if (!next && !previous && !take && key !== rowKeys.first.key && key !== rowKeys.last.key)
    return false;
  const visible = visibleRows(view);
  const first = visible.findIndex(({ pos }) => pos === row.pos);
  const last = visible.findIndex(({ pos }) => pos === selected.at(-1)?.pos);
  const direction = key === rowKeys.takeNext.key || next ? 1 : -1;
  const index =
    key === rowKeys.first.key
      ? 0
      : key === rowKeys.last.key
        ? visible.length - 1
        : (take ? last : first) + direction;
  const landing = visible[index];
  if (!landing) return true;
  if (!take) select(view, [landing], true);
  else if (first >= 0 && last >= 0) {
    const range = visible.slice(Math.min(first, index), Math.max(first, index) + 1);
    if (index < first) range.reverse();
    select(view, range);
    const target = view.nodeDOM(landing.pos) as Element | null;
    target?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  }
  return true;
}

function foldKey(view: EditorView, row: DocumentRow, key: string): boolean {
  const { state } = view;
  const folded = outlineFoldsKey.getState(state)?.folds.has(row.pos) === true;
  switch (key) {
    case rowKeys.fold.key:
      if (!folded && canFold(state.doc, row.pos, true)) toggleFold(view, row.pos);
      else if (row.parent) select(view, [row.parent], true);
      return true;
    case rowKeys.unfold.key: {
      if (folded) toggleFold(view, row.pos);
      else {
        const child = visibleRows(view).find(({ parent }) => parent?.pos === row.pos);
        if (child) select(view, [child], true);
      }
      return true;
    }
    case rowKeys.foldToggle.key:
      toggleFold(view, row.pos);
      return true;
    case rowKeys.unfoldAll.key:
      changeRowFolds(view, [], false, true);
      return true;
    case rowKeys.foldDescendants.key:
    case rowKeys.unfoldDescendants.key: {
      const fold = key === rowKeys.foldDescendants.key;
      const end = sectionEnd(state.doc, row.pos);
      const positions = rowIndex(state.doc).rows.flatMap(({ parent, pos }) =>
        (fold ? parent?.pos === row.pos : pos >= row.pos && pos < end) ? [pos] : []
      );
      changeRowFolds(view, positions, fold);
      return true;
    }
    default:
      return false;
  }
}

function rowKey(
  view: EditorView,
  selected: readonly DocumentRow[],
  key: string,
  event: KeyboardEvent
): boolean {
  const row = selected[0];
  if (key === rowKeys.leave.key) {
    if (selected.length > 1) select(view, [row]);
    else if (view.dom.contains(event.target as Node) && event.target !== view.dom) view.focus();
    else leaveEditor(view);
    return true;
  }
  if (key === rowKeys.edit.key || key === rowKeys.enter.key) {
    if (
      event.target !== view.dom &&
      view.dom.contains(event.target as Node) &&
      key === rowKeys.enter.key
    ) {
      const link = asElement(event.target)?.closest<HTMLAnchorElement>("a[href]");
      if (!link) return false;
      if (!event.repeat) link.click();
      return true;
    }
    editRow(view, row);
    return true;
  }
  if (navigate(view, row, selected, key)) return true;
  if (foldKey(view, row, key)) {
    const active = selectedRows(view.state);
    if (active.length > 1) {
      const visible = new Set(visibleRows(view).map(({ pos }) => pos));
      const remaining = active.filter(({ pos }) => visible.has(pos));
      if (remaining.length < active.length) select(view, remaining);
    }
    return true;
  }
  if (key === rowKeys.indent.key || key === rowKeys.outdent.key) {
    if (view.editable)
      applyRowEdit(view, changeIndent(view, selected, key === rowKeys.outdent.key), selected);
    return true;
  }
  if (rowKeys.delete.keys.some((name) => key === name)) {
    if (view.editable) {
      const tr = deleteRows(view.state, selected);
      if (tr) {
        const { doc } = tr;
        const at = tr.mapping.map(Math.min(...selected.map(({ pos }) => pos)), -1);
        const candidates = relocateRows(doc, visibleRows(view));
        const next = candidates.find(({ pos }) => pos >= at) ?? candidates.at(-1);
        const landing = next ?? rowIndex(doc).rows[0];
        if (landing) setRowSelection(tr, [landing]);
        dispatchAsOwnUndoStep(view, tr);
      }
    }
    return true;
  }
  if (key === rowKeys.undo.keys[1]) {
    if (view.editable) undoEditor(view);
    return true;
  }
  if (key === rowKeys.nextLink.key) {
    const element = view.nodeDOM(row.pos) as Element | null;
    const links = Array.from(element?.querySelectorAll<HTMLAnchorElement>("a[href]") ?? []).filter(
      (link) => link.closest(`[${OUTLINE_ROW_ATTR}]`) === element
    );
    const focus = view.dom.ownerDocument.activeElement?.closest<HTMLAnchorElement>("a[href]");
    const active = focus ? links.indexOf(focus) : -1;
    links[(active + 1) % links.length]?.focus();
    return true;
  }
  if (key === rowKeys.zoomIn.key || key === rowKeys.zoomOut.key) return false;
  return event.key.length === 1;
}

export const documentRowKeysPlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleKeyDown: keydownHandler({
          [rowKeys.split.key](state, _dispatch, view) {
            if (!view?.editable || view.composing || selectedRows(state).length) return false;
            const split = splitOutlineRow(state);
            if (!split) return false;
            dispatchAsOwnUndoStep(view, split);
            return true;
          },
          [rowKeys.join.key](state, _dispatch, view) {
            if (!view?.editable || view.composing || selectedRows(state).length) return false;
            const join = joinAboveFold(view);
            if (!join) return false;
            dispatchAsOwnUndoStep(view, join);
            return true;
          },
        }),
        handleDOMEvents: {
          keydown(view, event) {
            if (
              view.isDestroyed ||
              event.defaultPrevented ||
              isListTabExit(event) ||
              event.isComposing ||
              view.composing ||
              event.keyCode === 229
            )
              return false;
            const selected = selectedRows(view.state);
            if (!view.hasFocus() && (!selected.length || !view.dom.contains(event.target as Node)))
              return false;
            const move = moveDirection(event);
            if (move !== undefined && selected.length === 0) {
              if (!view.editable) return false;
              readThePage(view);
              const { doc, selection } = view.state;
              const current = outlineRowAt(selection.$from, selection instanceof NodeSelection);
              if (!current) return false;
              const last = outlineRowAt(selection.$to);
              let tr: Transaction | undefined;
              if (!selection.empty && last?.pos !== current.pos) {
                tr = keepRowParents(
                  view.state,
                  moveSelectedOutline(view.state, move, visibleSiblings(view.state)),
                  new Set(selectedOutlineNodes(view.state).map(({ pos }) => pos))
                );
              } else {
                const row = rowIndex(doc).byPosition.get(current.pos);
                tr = row && moveRows(view, move, [row]);
              }
              if (!tr) return false;
              dispatchAsOwnUndoStep(view, tr);
              event.preventDefault();
              return true;
            }
            const unmodified = !event.ctrlKey && !event.metaKey && !event.altKey;
            if (!unmodified && (!selected.length || move === undefined)) return false;
            const key = event.shiftKey
              ? `Shift+${event.key}`
              : event.key.length === 1
                ? event.key.toLowerCase()
                : event.key;
            if (
              !selected.length &&
              ![rowKeys.leaveEditor.key, rowKeys.indent.key, rowKeys.outdent.key].some(
                (name) => key === name
              )
            )
              return false;
            readThePage(view);
            let handled = false;
            if (selected.length > 0) {
              if (move !== undefined) {
                if (view.editable) applyRowEdit(view, moveRows(view, move, selected), selected);
                handled = true;
              } else handled = rowKey(view, selected, key, event);
            } else if (key === rowKeys.leaveEditor.key) {
              const { selection, doc } = view.state;
              const current = outlineRowAt(selection.$from, selection instanceof NodeSelection);
              const row = current && rowIndex(doc).byPosition.get(current.pos);
              if (row) {
                select(view, [row]);
                handled = true;
              }
            } else if (view.editable) {
              const { state } = view;
              let tr: Transaction | undefined;
              if (
                state.selection.$from.sameParent(state.selection.$to) &&
                state.selection.$from.parent.isTextblock
              ) {
                const current = outlineRowAt(state.selection.$from);
                const row = current && rowIndex(state.doc).byPosition.get(current.pos);
                if (row?.node.isTextblock) {
                  tr = changeIndent(view, [row], key === rowKeys.outdent.key);
                  handled = row.node.type.name === "heading";
                }
              }
              if (tr) {
                dispatchAsOwnUndoStep(view, tr);
                handled = true;
              }
            }
            if (handled) event.preventDefault();
            return handled;
          },
          beforeinput(view, event) {
            if (!selectedRows(view.state).length) return false;
            event.preventDefault();
            return true;
          },
          focusout(view, event) {
            if (
              event.relatedTarget &&
              !view.dom.contains(event.relatedTarget as Node) &&
              selectedRows(view.state).length
            )
              select(view, []);
            return false;
          },
          pointerdown(view) {
            if (selectedRows(view.state).length) select(view, []);
            return false;
          },
        },
      },
    })
);
