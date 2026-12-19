/**
 * The frame of each GFM table the editor draws, legion's own.
 *
 * Two node views draw a table inside the frame's DOM, built from `./table-frame-dom.ts`, which
 * Dispatch's painted posts build from too
 * (`packages/dispatch/web/src/components/markdown-table-dom-host.ts`): the line above the table,
 * the box that scrolls, a `<colgroup>`, the body that holds ProseMirror's rows, a second body for
 * the rows a host projects, and in each header cell a slot for its controls and one for the edge
 * that resizes its column. This module imports nothing of the web
 * app: the host draws its controls into those places (`EditorTableFrame`), and none of them is
 * part of the document, so none of what the host does there reaches the document or Yjs.
 *
 * While a host has frozen a table (`setActive(true)`, a sort, a search or a filter), a filter of
 * transactions refuses each local change to it - a comment's, a suggestion's or an ask's mark
 * changes no text, and passes - and each cell selection in it, whose body cells are hidden; an
 * undo or a redo that would fall through to y-prosemirror's undo manager - which writes the shared
 * document before ProseMirror hears of it - is consumed before it runs, and so is every undo and
 * redo of an editor whose undo is Yjs's (`consumesSharedUndo`). A drag begun in the
 * editor's text ends where the pointer is in its copied rows, which the browser would stop it short
 * of, and the editor reads no page selection that has an end in its copied rows or its bar, so the
 * range the reader drew stays on the page. While the page's selection has an end there, a key
 * pressed reaches none of the editor's key handlers, which would act at the editor's own
 * selection, a copy or a cut is the page's to write, a paste writes nothing, no drag starts from
 * the editor's text, a drop of a drag begun in the editor moves nothing, and a host's command on
 * that selection, the selection bar's among them, does nothing (`selectionIsElsewhere`).
 */

import { redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import { keydownHandler } from "@milkdown/kit/prose/keymap";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { DOMSerializer } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  type Selection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import { Mapping, type StepMap } from "@milkdown/kit/prose/transform";
import type {
  EditorView,
  NodeView,
  NodeViewConstructor,
  ViewMutationRecord,
} from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { blockIdOf } from "./editor/schema/block-ids";
import { isRecordMarkStep } from "./record-mark-history";
import { frameHeaderCell, frameParts, tableParts } from "./table-frame-dom";
import { TABLE_FRAME_MARKS } from "./table-frame-marks";

/** One header cell of a table, with the places its controls go in. */
export interface TableFrameHeaderSlot {
  readonly cell: HTMLTableCellElement;
  /** `[data-markdown-table-header-controls]`, beside the header's text. */
  readonly controls: HTMLElement;
  /** `[data-markdown-table-header-resize]`, the edge at the header's right. */
  readonly resize: HTMLElement;
}

/** What the host holds of one table the editor draws. Each member reads the view as it is now. */
export interface EditorTableFrame {
  /** Stable while this view is mounted. */
  readonly key: number;
  /** The table's `data-block-id`. */
  readonly blockId: string | null;
  readonly frame: HTMLElement;
  readonly bar: HTMLElement;
  readonly scrollBox: HTMLElement;
  readonly table: HTMLTableElement;
  readonly colgroup: HTMLTableColElement;
  readonly projected: HTMLTableSectionElement;
  /** In column order, current. */
  readonly headers: readonly TableFrameHeaderSlot[];
  /** The table node as it is now. */
  readonly node: ProseMirrorNode;
  /** Moves at each update of the node. */
  readonly revision: number;
  /** Freezes the table: the editor refuses each local change to it, and the frame hides its
   *  own body rows (`data-markdown-table-active="true"` on the frame). False gives both back. */
  setActive(active: boolean): void;
}

export interface TableFrameOptions {
  /** The tables the editor draws now, in document order, at each mount, update and destroy. */
  readonly onTablesChange: (tables: readonly EditorTableFrame[]) => void;
  /** Draws into a table's bar what it shows before the host's frame draws there: called as the
   *  table's view is built, and again at each change of its node, inside the editor's own update
   *  of its DOM, where ProseMirror reads none of what it writes. */
  readonly drawBar?: (bar: HTMLElement, node: ProseMirrorNode) => void;
}

/** A frame whose table is frozen, and so whose body rows are hidden: `./lib.ts`'s `markOffsets`
 *  reads a mark's top through `shownTop` only while the editor holds one. */
export const FROZEN_FRAME = `[${TABLE_FRAME_MARKS.frame}][${TABLE_FRAME_MARKS.active}="true"]`;

/** The metadata `asHostLoad` puts on a host's whole load. */
const HOST_LOAD = new PluginKey("table-frame-host-load");

const tableFrameKey = new PluginKey<Since | null>("table-frame");

/** The next view's `key`, unique in the page, so two editors' tables never share one. */
let nextFrameKey = 1;

/** The maps of the transactions applied since the document the editor's view holds, in order:
 *  what places a frozen table in the document an appended transaction starts from. */
interface Since {
  readonly base: ProseMirrorNode;
  readonly maps: readonly StepMap[];
}

/** The node views of a table and its header cells, as `tableFrameNodeViews` answers them. */
export type TableFrameNodeViews = {
  readonly table: NodeViewConstructor;
  readonly table_header: NodeViewConstructor;
};

/** `node` as its schema's `toDOM` draws it - `data-block-id`, the alignment and every other
 *  attribute - and the place its content goes. A table's and a header cell's spec draws an
 *  element. */
function drawn(
  node: ProseMirrorNode,
  document: Document
): { dom: HTMLElement; contentDOM: HTMLElement | undefined } {
  const toDOM = node.type.spec.toDOM;
  if (toDOM === undefined) throw new Error(`The ${node.type.name} node has no toDOM to draw`);
  const { contentDOM, dom } = DOMSerializer.renderSpec(document, toDOM(node));
  return { contentDOM, dom: dom as HTMLElement };
}

/**
 * Puts on `target` the attributes `toDOM` draws for `node` now, takes off it those of
 * `drawnBefore` it no longer draws, and answers the names it draws. An attribute the host set on
 * the element, which `toDOM` never draws - a width, `aria-sort` - stays.
 */
function redrawAttributes(
  target: HTMLElement,
  node: ProseMirrorNode,
  drawnBefore: readonly string[]
): string[] {
  const source = drawn(node, target.ownerDocument).dom;
  for (const name of drawnBefore) {
    if (!source.hasAttribute(name)) target.removeAttribute(name);
  }
  const names = source.getAttributeNames();
  for (const name of names) {
    const value = source.getAttribute(name) ?? "";
    if (target.getAttribute(name) !== value) target.setAttribute(name, value);
  }
  return names;
}

/** Whether `target` is a DOM node inside `container`. An event or a mutation with no node for a
 *  target is outside it. */
function inside(container: HTMLElement, target: EventTarget | Node | null): boolean {
  return target !== null && "nodeType" in target && container.contains(target);
}

/**
 * Whether `tr` changes the table that stands at `pos` of `doc`, the document it starts from:
 * deletes or replaces it, or any part of it, puts content at either of its edges - a table
 * command's exit, Enter in a cell, puts its paragraph right after the table - or leaves at the
 * table's mapped position a node that is not `eq` to it. A step elsewhere moves the table and
 * leaves it as it was.
 */
function changesTable(tr: Transaction, doc: ProseMirrorNode, pos: number): boolean {
  const before = doc.nodeAt(pos);
  if (before === null) return false;
  // Each edge maps away from the table, so content put at an edge lands inside the mapped span.
  const start = tr.mapping.mapResult(pos, -1);
  const end = tr.mapping.mapResult(pos + before.nodeSize, 1);
  if (start.deletedAfter || end.deletedBefore) return true;
  const after = tr.doc.nodeAt(start.pos);
  return after === null || end.pos - start.pos !== before.nodeSize || !after.eq(before);
}

/** The members of prosemirror-view's `EditorView` that `keepPageSelection` uses. `EditorView`
 *  keeps them in fields its declarations leave out, and prosemirror-view exports no type for
 *  either, so they are read through a cast: the DOM observer, ProseMirror's own reader of the
 *  page's selection, and the input state, which holds the press a mouse drag is made with. */
interface ViewInternals {
  readonly domObserver: { setCurSelection(): void };
  readonly input: { readonly mouseDown: { delayedSelectionSync: boolean } | null };
}

/**
 * Has ProseMirror take the page's selection as read and draw the editor's own over it neither now
 * nor once a mouse drag ends, as it does for a selection a node view ignores
 * (`DOMObserver.ignoreSelectionChange`, which `setCurSelection`s it). A read that finds the
 * selection unchanged still draws the editor's selection over the page's when the observer last
 * saw another (`DOMObserver.flush`), and in a mouse drag Chromium's draws are put off while the
 * button is down and made once it is let go (`MouseDown.delayedSelectionSync`), by then over the
 * range the reader drew.
 */
function keepPageSelection(view: EditorView): void {
  const internals = view as unknown as ViewInternals;
  internals.domObserver.setCurSelection();
  const press = internals.input.mouseDown;
  if (press !== null) press.delayedSelectionSync = false;
}

/** The place in the DOM a caret takes at the point `x`, `y` of the screen: `caretPositionFromPoint`
 *  where the browser has it, else WebKit's `caretRangeFromPoint`. */
function caretAt(document: Document, x: number, y: number): { node: Node; offset: number } | null {
  if (typeof document.caretPositionFromPoint === "function") {
    const position = document.caretPositionFromPoint(x, y);
    return position === null ? null : { node: position.offsetNode, offset: position.offset };
  }
  const range = document.caretRangeFromPoint(x, y);
  return range === null ? null : { node: range.startContainer, offset: range.startOffset };
}

/**
 * The tables one editor draws: every table view mounted, the ones the host has frozen, and the
 * header views by their cell. The host is told of a change once ProseMirror has drawn it: at the
 * end of the view update in which a table view mounted, changed or went (the plugin view's
 * `update`), or in a microtask for a view ProseMirror destroyed after its plugin views, as
 * `EditorView.destroy` does.
 */
class TableFrames {
  view: EditorView | undefined;
  readonly mounted = new Set<TableFrameView>();
  readonly frozen = new Set<TableFrameView>();
  readonly headers = new WeakMap<Element, TableHeaderView>();
  readonly nodeViews: TableFrameNodeViews;
  private reportDue = false;
  /** Where a drag of the reader's main button stands, from a press in the editor's text
   *  (`dragOver`): none, pressed and not moved yet, or moved, with the selection the browser's. */
  drag: "none" | "pressed" | "selecting" = "none";

  constructor(private readonly options: TableFrameOptions) {
    this.nodeViews = {
      table: (node, view, getPos) => {
        this.bind(view);
        return new TableFrameView(node, view, getPos, this);
      },
      table_header: (node, view) => {
        this.bind(view);
        return new TableHeaderView(node, view, this);
      },
    };
  }

  bind(view: EditorView): void {
    if (this.view === view) return;
    this.view = view;
    registries.set(view, this);
  }

  drawBar(bar: HTMLElement, node: ProseMirrorNode): void {
    this.options.drawBar?.(bar, node);
  }

  changed(): void {
    if (this.reportDue) return;
    this.reportDue = true;
    queueMicrotask(() => this.report());
  }

  report(): void {
    if (!this.reportDue) return;
    this.reportDue = false;
    const placed = [...this.mounted].map((view) => ({ at: view.getPos(), view }));
    placed.sort((left, right) => {
      if (left.at === right.at) return 0;
      if (left.at === undefined) return 1;
      if (right.at === undefined) return -1;
      return left.at - right.at;
    });
    this.options.onTablesChange(placed.map(({ view }) => view.frame));
  }

  /** Whether an undo (`redo` false) or a redo would reach y-prosemirror's undo manager while a
   *  table is frozen: prosemirror-history holds nothing to take back, so the collab keymap's
   *  fallback would run, and it writes the shared document before any filter can read it. */
  consumesHistory(state: EditorState, redo: boolean): boolean {
    return this.frozen.size > 0 && (redo ? redoDepth(state) : undoDepth(state)) === 0;
  }

  /**
   * Whether the browser must not write what the reader types: the editor's selection touches a
   * frozen table, or the page's selection has an end in a frozen frame outside the rows that take
   * edits (`outsideRows`). A caret in a frozen table stands in a body row the sheet hides, and the
   * browser writes what is typed at the nearest place that shows, before or after the table, where
   * the filter reads it as an edit outside the table and lets it through.
   */
  holdsInput(view: EditorView): boolean {
    if (this.frozen.size === 0) return false;
    const { from, to } = view.state.selection;
    for (const table of this.frozen) {
      const at = table.getPos();
      if (at !== undefined && from < at + table.node.nodeSize && to > at) return true;
    }
    return this.outsideRows(view);
  }

  /**
   * Whether the page's selection has an end - its anchor or its focus - in a frozen frame outside
   * the rows that take edits: in its copied rows or its bar. The editor reads no such selection
   * (the table view's `ignoreMutation`, the plugin's `createSelectionBetween`), so its own
   * selection stays where it was and is not the one the reader sees: a key command, a copy, a cut,
   * a paste, a drag or a move of the editor's would act there.
   */
  outsideRows(view: EditorView): boolean {
    if (this.frozen.size === 0) return false;
    const selection = view.dom.ownerDocument.getSelection();
    if (selection === null) return false;
    for (const end of [selection.anchorNode, selection.focusNode]) {
      if (end === null) continue;
      for (const table of this.frozen) {
        if (table.dom.contains(end) && !table.contentDOM.contains(end)) return true;
      }
    }
    return false;
  }

  /**
   * Carries the end of a drag the reader began in the editor's text into a frozen frame's copied
   * rows. Chromium keeps the end of a selection that starts in editable text out of content inside
   * the same editing host that is not editable, as the copied rows are (`contenteditable="false"`):
   * over them it stops the end at their edge, where the range holds none of them, and a copy of it
   * none of the rows the reader dragged over. So while the pointer stands on the copied rows the
   * end goes where the pointer is, and the browser's own move of it is prevented; anywhere else the
   * browser moves it as it does. The drag's first move is the browser's wherever it goes: there it
   * settles that the press drags no selected text, which it would read the press as once the range
   * reached over the press, and starts its selection. The release also puts the end under the
   * pointer, so a drag with only one move reaches the copied rows. A press on the copied rows or
   * the bar is no drag of the editor's text: the browser carries its selection itself.
   */
  dragOver(event: MouseEvent): void {
    if (this.drag === "none") return;
    const released = event.type === "mouseup";
    if (!released && (event.buttons & 1) === 0) {
      this.drag = "none";
      return;
    }
    if (this.drag === "pressed") {
      this.drag = "selecting";
      return;
    }
    let projected: HTMLTableSectionElement | undefined;
    for (const table of this.frozen) {
      if (inside(table.projected, event.target)) projected = table.projected;
    }
    const view = this.view;
    if (projected === undefined || view === undefined) return;
    const document = view.dom.ownerDocument;
    const caret = caretAt(document, event.clientX, event.clientY);
    if (caret === null || !projected.contains(caret.node)) return;
    const selection = document.getSelection();
    if (selection === null || selection.anchorNode === null) return;
    event.preventDefault();
    selection.extend(caret.node, caret.offset);
    // On release, keep the range before ProseMirror's mouseup listener can schedule its redraw.
    if (released) keepPageSelection(view);
  }

  /**
   * The plugin state after `tr`: the maps since the document the view holds. A transaction applied
   * to the view's own state starts it again; one applied to a state that came from it - an
   * appended transaction, which prosemirror-state applies before the view hears of the first -
   * adds its maps. Nothing is kept while no table is frozen.
   */
  since(tr: Transaction, previous: Since | null, oldState: EditorState): Since | null {
    const base = this.view?.state.doc;
    if (base === undefined || this.frozen.size === 0) return null;
    if (oldState.doc === base) return { base, maps: tr.mapping.maps };
    if (previous?.base === base) return { base, maps: [...previous.maps, ...tr.mapping.maps] };
    return null;
  }

  /**
   * The filter: refuses `tr`, applied to `state`, when it changes a frozen table or sets a cell
   * selection in one, whose body cells are hidden. A transaction that changes no document and sets
   * no cell selection passes, and so does one that only writes or takes off a comment's, a
   * suggestion's or an ask's mark, which changes no text. So do the ones that are not the reader's:
   * y-prosemirror's own, which Yjs already holds and which must never be refused, and a host's
   * whole load or mark projection (`asHostLoad`). Each frozen table is read where its view stands,
   * mapped through the transactions applied since the view's document: an appended transaction is
   * filtered as any other. A whole document drawn again (a sync, a load) maps the table as
   * deleted, so the round's appended normalization of that accepted change is not held against the
   * table it replaced.
   */
  accepts(tr: Transaction, state: EditorState): boolean {
    if (this.frozen.size === 0) return true;
    const cells = tr.selectionSet && tr.selection instanceof CellSelection ? tr.selection : null;
    const edits = tr.docChanged && !tr.steps.every(isRecordMarkStep);
    if (!edits && cells === null) return true;
    // y-prosemirror's sync (a peer's edit, the binding's render, the progressive build's batches)
    // is already in Yjs and must never be refused; host whole loads carry HOST_LOAD.
    const sync = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
    if (sync?.isChangeOrigin === true || tr.getMeta(HOST_LOAD) === true) return true;
    // A cell selection lies in one table, so its anchor cell's table is the one it selects in.
    const cellTable = cells?.$anchorCell.before(-1);
    const view = this.view;
    if (view === undefined) return true;
    let toState: Mapping | undefined;
    if (state.doc !== view.state.doc) {
      const since = tableFrameKey.getState(state);
      // A state the view's own did not lead to has no table of this view in it.
      if (since?.base !== view.state.doc) return true;
      toState = new Mapping(since.maps);
    }
    for (const table of this.frozen) {
      const at = table.getPos();
      if (at === undefined) continue;
      const mapped = toState?.mapResult(at, 1);
      if (mapped?.deletedAfter === true) continue;
      const pos = mapped?.pos ?? at;
      if (state.doc.nodeAt(pos)?.type !== table.node.type) continue;
      if (edits && changesTable(tr, state.doc, pos)) return false;
      if (cellTable !== undefined && cellTable === tr.mapping.map(pos)) return false;
    }
    return true;
  }
}

/** Each editor's tables, by its view, for `tableFrameNodeViews`. */
const registries = new WeakMap<EditorView, TableFrames>();

/** Each editor's one hearer of a freeze or a thaw, by its view (`hearFreezes`). */
const freezeHearers = new WeakMap<EditorView, () => void>();

/**
 * A table's view: `dom` is the frame, `contentDOM` the body that holds ProseMirror's rows - its
 * header row and its body rows, in document order, which this view never edits, moves or hides.
 * Everything else is the host's: the bar, the scroll box, the `<colgroup>`, the projected body,
 * an attribute or a style on the frame, the box or the table. ProseMirror reads none of it
 * (`ignoreMutation`), and no event in it reaches the editor's keymaps or input handlers
 * (`stopEvent`). While the table is frozen, a press on its copied rows or its bar first collapses
 * a range the page holds into its projected body (`pressed`).
 */
class TableFrameView implements NodeView {
  readonly dom: HTMLDivElement;
  readonly contentDOM: HTMLTableSectionElement;
  readonly bar: HTMLDivElement;
  readonly scrollBox: HTMLDivElement;
  readonly table: HTMLTableElement;
  readonly colgroup: HTMLTableColElement;
  readonly projected: HTMLTableSectionElement;
  readonly frame: EditorTableFrame;
  node: ProseMirrorNode;
  revision = 0;
  private tableAttributes: readonly string[];
  private mounted = true;

  constructor(
    node: ProseMirrorNode,
    view: EditorView,
    readonly getPos: () => number | undefined,
    private readonly frames: TableFrames
  ) {
    const document = view.dom.ownerDocument;
    this.node = node;
    const spec = drawn(node, document);
    this.table = spec.dom as HTMLTableElement;
    this.tableAttributes = this.table.getAttributeNames();
    const hole = spec.contentDOM;
    this.contentDOM =
      hole !== undefined && hole !== this.table && hole.localName === "tbody"
        ? (hole as HTMLTableSectionElement)
        : document.createElement("tbody");
    this.contentDOM.setAttribute(TABLE_FRAME_MARKS.content, "");
    const { colgroup, projected } = tableParts(document);
    this.colgroup = colgroup;
    this.projected = projected;
    this.table.replaceChildren(this.colgroup, this.contentDOM, this.projected);
    const { bar, frame, scrollBox } = frameParts(document);
    frames.drawBar(bar, node);
    scrollBox.append(this.table);
    this.bar = bar;
    this.scrollBox = scrollBox;
    this.dom = frame;
    // In the capture phase, so the host's own handlers in the frame cannot keep it from running.
    frame.addEventListener("mousedown", (event) => this.pressed(event), true);
    this.frame = new TableFrameHandle(this);
    frames.mounted.add(this);
    frames.changed();
  }

  /** The header cells of the header row, each with its slots, in column order. */
  headerSlots(): TableFrameHeaderSlot[] {
    const slots: TableFrameHeaderSlot[] = [];
    const row = [...this.contentDOM.children].find((child) => child.localName === "tr");
    for (const cell of row?.children ?? []) {
      const header = this.frames.headers.get(cell);
      if (header !== undefined) slots.push(header.slot);
    }
    return slots;
  }

  setActive(active: boolean): void {
    if (!this.mounted) return;
    const { frozen, view } = this.frames;
    const was = frozen.has(this);
    if (active) frozen.add(this);
    else frozen.delete(this);
    this.dom.setAttribute(TABLE_FRAME_MARKS.active, String(active));
    // Tailwind's preflight holds `[hidden]` at `display: none`, over the sheet's rule for an
    // active frame's projected body.
    this.projected.hidden = !active;
    // No transaction carries a freeze or a thaw, so no plugin view's `update` hears of it.
    if (was !== active && view !== undefined) freezeHearers.get(view)?.();
  }

  /** The same view, and so the same slots and the host's portals in them, for every table node:
   *  a peer's edit of its cells or rows. Another node type is another view. */
  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    if (!node.sameMarkup(this.node)) {
      this.tableAttributes = redrawAttributes(this.table, node, this.tableAttributes);
    }
    if (!node.eq(this.node)) {
      this.revision += 1;
      this.frames.drawBar(this.bar, node);
      this.frames.changed();
    }
    this.node = node;
    return true;
  }

  stopEvent(event: Event): boolean {
    return !inside(this.contentDOM, event.target);
  }

  /**
   * A press on the copied rows or the bar of a frozen table while the page's selection is a range,
   * as a refused Delete of a selection that spans the table leaves it. Chromium takes a press
   * inside the selection as the start of a drag of it, and on release collapses the selection to
   * the press only where the press is editable: on these parts, which are not, it drops the
   * selection, and the next key puts a caret at the start of the editor - the words before a
   * first table - which ProseMirror reads as the reader's and where the browser writes the keys.
   * So the selection is collapsed in the projected body before the browser reads the press, which
   * then places the caret as it does from any caret: there, where the browser writes nothing. It
   * collapses in `projected` rather than `target` because the bar carries `user-select: none`: on
   * `mouseup` Chromium canonicalizes a collapsed selection inside a `user-select: none` element
   * out to the start of the editable host (again the words before the table), whereas `projected`
   * is selectable (`contenteditable="false"`, no `user-select: none`) and stays put. A press that
   * extends the selection (Shift) or opens a menu (another button) keeps it.
   */
  private pressed(event: MouseEvent): void {
    if (!this.frames.frozen.has(this) || event.button !== 0 || event.shiftKey) return;
    // A mouse event's target is an element, or null.
    const target = event.target as Element | null;
    if (!inside(this.projected, target) && !inside(this.bar, target)) return;
    const selection = this.dom.ownerDocument.getSelection();
    if (selection === null || selection.isCollapsed) return;
    selection.collapse(this.projected, 0);
  }

  /**
   * Every mutation outside the content body is the host's. A selection is read where it lies in
   * the content body or while the table is not frozen, as ProseMirror reads any; while frozen, a
   * selection whose common container lies outside the content body - inside the projected rows,
   * or spanning the header and the projected rows for a copy - is ignored, and kept
   * (`keepPageSelection`), so ProseMirror neither maps it into the hidden rows nor draws the
   * editor's own selection over it once a drag ends. A selection with an end there whose common
   * container lies above the frame is the plugin's to hold (`createSelectionBetween`).
   */
  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (inside(this.contentDOM, mutation.target)) return false;
    if (mutation.type !== "selection") return true;
    const view = this.frames.view;
    if (!this.frames.frozen.has(this) || view === undefined) return false;
    keepPageSelection(view);
    return true;
  }

  destroy(): void {
    this.mounted = false;
    this.frames.mounted.delete(this);
    this.frames.frozen.delete(this);
    this.frames.changed();
  }
}

/** What the host holds of a table's view: its parts, read as they are now. */
class TableFrameHandle implements EditorTableFrame {
  readonly key = nextFrameKey++;

  constructor(private readonly view: TableFrameView) {}

  get blockId(): string | null {
    return blockIdOf(this.view.node);
  }

  get frame(): HTMLElement {
    return this.view.dom;
  }

  get bar(): HTMLElement {
    return this.view.bar;
  }

  get scrollBox(): HTMLElement {
    return this.view.scrollBox;
  }

  get table(): HTMLTableElement {
    return this.view.table;
  }

  get colgroup(): HTMLTableColElement {
    return this.view.colgroup;
  }

  get projected(): HTMLTableSectionElement {
    return this.view.projected;
  }

  get headers(): readonly TableFrameHeaderSlot[] {
    return this.view.headerSlots();
  }

  get node(): ProseMirrorNode {
    return this.view.node;
  }

  get revision(): number {
    return this.view.revision;
  }

  readonly setActive = (active: boolean): void => {
    this.view.setActive(active);
  };
}

/**
 * A header cell's view: `dom` is the `th` its spec draws, holding the inner box with the text
 * slot - the `contentDOM`, which holds the header's paragraph - and the controls slot beside it,
 * and the resize slot at its right. The slots are the host's, as a table's bar is.
 */
class TableHeaderView implements NodeView {
  readonly dom: HTMLTableCellElement;
  readonly contentDOM: HTMLDivElement;
  readonly slot: TableFrameHeaderSlot;
  private node: ProseMirrorNode;
  private cellAttributes: readonly string[];

  constructor(
    node: ProseMirrorNode,
    view: EditorView,
    private readonly frames: TableFrames
  ) {
    this.node = node;
    this.dom = drawn(node, view.dom.ownerDocument).dom as HTMLTableCellElement;
    this.cellAttributes = this.dom.getAttributeNames();
    const { controls, resize, text } = frameHeaderCell(this.dom);
    this.contentDOM = text;
    this.slot = { cell: this.dom, controls, resize };
    frames.headers.set(this.dom, this);
    frames.changed();
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    if (!node.sameMarkup(this.node)) {
      this.cellAttributes = redrawAttributes(this.dom, node, this.cellAttributes);
    }
    this.node = node;
    return true;
  }

  stopEvent(event: Event): boolean {
    return !inside(this.contentDOM, event.target);
  }

  /** Everything outside the text slot is the host's; selections stay ProseMirror's. */
  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (mutation.type === "selection") return false;
    return !inside(this.contentDOM, mutation.target);
  }

  destroy(): void {
    this.frames.headers.delete(this.dom);
    this.frames.changed();
  }
}

/**
 * The keys that go on to the editor's own handlers while the page's selection has an end in a
 * frozen frame's copied rows or its bar: an undo and a redo, which the plugin's gate answers, and
 * select-all, which moves the editor's selection over the whole document and writes nothing.
 */
const KEYS_FROM_COPIES = keydownHandler({
  "Mod-a": () => true,
  "Mod-Shift-z": () => true,
  "Mod-y": () => true,
  "Mod-z": () => true,
});

/**
 * The editor's table frames: the node views of `table` and `table_header` (a `table_cell` keeps
 * ProseMirror's own), the filter of transactions that refuses a local change to a frozen table and
 * a cell selection in one, the undo gate, and the hold of what the page's selection does while it
 * has an end in a frozen table's copied rows or its bar: the editor reads no such selection, and
 * takes none of the keys, copies, cuts, pastes, drags and moves made with it. `./lib.ts` installs
 * it with the editor's other plugins before the document is built and before the Yjs binding. In
 * local undo mode the binding's keymap follows the editor's plugins; shared undo runs through the
 * direct props instead, where `consumesSharedUndo` guards it.
 */
export function tableFramePlugin(options: TableFrameOptions) {
  return $prose(() => {
    const frames = new TableFrames(options);
    /** Refuses `event`, which would act at the editor's own selection, while the page's
     *  selection has an end in a frozen frame outside its rows (`outsideRows`). */
    const heldOutside = (view: EditorView, event: Event): boolean => {
      if (!frames.outsideRows(view)) return false;
      event.preventDefault();
      return true;
    };
    return new Plugin<Since | null>({
      key: tableFrameKey,
      state: {
        init: () => null,
        apply: (tr, previous, oldState) => frames.since(tr, previous, oldState),
      },
      filterTransaction: (tr, state) => frames.accepts(tr, state),
      props: {
        nodeViews: frames.nodeViews,
        // A page selection with an end in a frozen frame's copied rows or its bar, whose common
        // container lies above the frame (the words before the table), reaches no table view's
        // `ignoreMutation`. ProseMirror would map that end into the table's hidden rows and draw
        // its selection there over the reader's range; read as the editor's own selection, it is
        // no change, nothing is dispatched, and the page's range is kept (`keepPageSelection`). A
        // selection of another document - a DOM change's or a drop's new one - is ProseMirror's
        // to make.
        createSelectionBetween: (view, $anchor): Selection | null => {
          if ($anchor.doc !== view.state.doc || !frames.outsideRows(view)) return null;
          keepPageSelection(view);
          return view.state.selection;
        },
        // In local undo mode, ahead of the collab keymap's fallback to Yjs's undo manager when
        // prosemirror-history declines. An undo prosemirror-history takes goes through the filter.
        handleKeyDown: keydownHandler({
          "Mod-Shift-z": (state) => frames.consumesHistory(state, true),
          "Mod-y": (state) => frames.consumesHistory(state, true),
          "Mod-z": (state) => frames.consumesHistory(state, false),
        }),
        handleDOMEvents: {
          // A press in the editor's text, where a drag is the browser's selection: a press on a
          // frame's copied rows, its bar or a header's controls is the host's (the views'
          // `stopEvent`), and reaches no handler here.
          mousedown: (_view, event) => {
            frames.drag = event.button === 0 ? "pressed" : "none";
            return false;
          },
          // A key pressed while the page's selection has an end in a frozen frame's copied rows or
          // its bar reaches none of the editor's key handlers, which run only after every plugin's
          // `keydown` declines: a keymap command (Enter, Backspace, a block shortcut) and the
          // keypress handler's insert would act at the editor's own selection, which is not the
          // one the reader sees. The key's default stays the browser's: an arrow or Tab moves the
          // caret or the focus, Mod-c and Mod-x copy and cut through the page's copy handler, and
          // what it would write is held as input below.
          keydown: (view, event) => frames.outsideRows(view) && !KEYS_FROM_COPIES(view, event),
          keypress: (view) => frames.outsideRows(view),
          // ProseMirror's own copy and cut write the editor's selection, and the cut deletes it.
          // With the page's selection's end outside the rows, the copy is the page's: its copy
          // handler for framed tables writes the rows that show, and else the browser copies the
          // range the reader sees; a cut deletes nothing, since what the browser would delete is
          // held as input below. A paste would write over the editor's selection, and writes
          // nothing.
          copy: (view) => frames.outsideRows(view),
          cut: (view) => frames.outsideRows(view),
          paste: heldOutside,
          // A press inside the range the reader drew, dragged on, starts a drag on the words where
          // the press was, which no table view's `stopEvent` sees. ProseMirror's own `dragstart`
          // would write the editor's selection as the drag's data, and the browser's own its
          // range, the hidden rows with it: no drag starts.
          dragstart: heldOutside,
          // ProseMirror writes a drop at the drop point. A drop of a drag begun in the editor
          // (`view.dragging`) moves unless the drop asks for a copy (its copy modifier), and a move
          // also deletes the editor's selection, or the node it dragged. While the page's selection
          // has an end outside a frozen frame's rows, the editor's selection is not the one the
          // reader sees: such a drop, a move or a copy, writes nothing then. A drop from outside
          // the editor writes at the drop point alone, where the filter refuses it in a frozen
          // table.
          drop: (view, event) => view.dragging !== null && heldOutside(view, event),
          // An undo or a redo is held only where it would reach Yjs's undo manager; any other
          // input the browser would write is held while it would land in a frozen table.
          beforeinput: (view, event) => {
            const redo = event.inputType === "historyRedo";
            const held =
              redo || event.inputType === "historyUndo"
                ? frames.consumesHistory(view.state, redo)
                : frames.holdsInput(view);
            if (!held) return false;
            event.preventDefault();
            return true;
          },
        },
      },
      view: (view) => {
        frames.bind(view);
        frames.report();
        // On the document, since a drag goes on past the editor, and in the capture phase, so no
        // handler of the page's that stops a move or a release keeps it from the drag.
        const document = view.dom.ownerDocument;
        const dragOver = (event: MouseEvent) => frames.dragOver(event);
        const released = (event: MouseEvent) => {
          frames.dragOver(event);
          frames.drag = "none";
        };
        document.addEventListener("mousemove", dragOver, true);
        document.addEventListener("mouseup", released, true);
        return {
          destroy: () => {
            document.removeEventListener("mousemove", dragOver, true);
            document.removeEventListener("mouseup", released, true);
          },
          update: () => frames.report(),
        };
      },
    });
  });
}

/**
 * The node views of `table` and `table_header`, bound to the tables of the editor `view` is the
 * view of, for a host that composes its own direct `nodeViews` map: a direct map outranks a
 * plugin's for each type it names. `view` must belong to an editor made with `tableFrame`.
 */
export function tableFrameNodeViews(view: EditorView): TableFrameNodeViews {
  const frames = registries.get(view);
  if (frames === undefined) {
    throw new Error("tableFrameNodeViews: this editor was not created with the tableFrame option");
  }
  return frames.nodeViews;
}

/**
 * Whether the page's selection has an end in a frozen table's copied rows or its bar, where the
 * editor reads none of it (`outsideRows`): the editor's own selection then stays where it was, and
 * is not the one the reader sees. A command that acts on the editor's selection does nothing while
 * this holds, and the selection bar (`./dispatch-action-bar.ts`) hides and marks nothing. False
 * for an editor made without `tableFrame`.
 */
export function selectionIsElsewhere(view: EditorView): boolean {
  return registries.get(view)?.outsideRows(view) ?? false;
}

/**
 * Whether `table`, the `<table>` element of one of `view`'s table views, is frozen now: the host
 * set it active (`setActive(true)`, a sort, a search or a filter), so the filter refuses each local
 * change to it. False for an editor made without `tableFrame`.
 */
export function tableIsFrozen(view: EditorView, table: HTMLTableElement): boolean {
  const frames = registries.get(view);
  if (frames === undefined) return false;
  for (const frozen of frames.frozen) {
    if (frozen.table === table) return true;
  }
  return false;
}

/**
 * Each table `view`'s table views draw now, as its host holds it (`EditorTableFrame`), in the
 * order the views mounted; none for an editor made without `tableFrame`. `./table-menu.ts` sets
 * each frame's left margin, which the table view reads none of (`ignoreMutation`).
 */
export function editorTableFrames(view: EditorView): EditorTableFrame[] {
  const frames = registries.get(view);
  return frames === undefined ? [] : Array.from(frames.mounted, (table) => table.frame);
}

/**
 * Has `hear` called at each freeze and thaw of one of `view`'s tables (`setActive`), which
 * dispatches no transaction and so updates no plugin view: `./table-menu.ts`'s open menu draws
 * what its table takes now. An editor has one hearer; the answer takes it off.
 */
export function hearFreezes(view: EditorView, hear: () => void): () => void {
  freezeHearers.set(view, hear);
  return () => {
    if (freezeHearers.get(view) === hear) freezeHearers.delete(view);
  };
}

/** The chords of an undo and a redo, which `consumesSharedUndo` reads. */
const HISTORY_KEYS = keydownHandler({
  "Mod-Shift-z": () => true,
  "Mod-y": () => true,
  "Mod-z": () => true,
});

/**
 * Consumes `event` where it is an undo or a redo - `Mod-z`, `Mod-Shift-z` or `Mod-y` pressed, or
 * a `historyUndo` or `historyRedo` input - while the editor holds a frozen table, and answers
 * whether it did. `./lib.ts` asks it right before its shared undo (`./shared-undo.ts`), which runs
 * in the view's direct props, ahead of this plugin's gate, and undoes through Yjs's undo manager:
 * that writes the shared document before any filter can read it, and its change reaches the
 * editor as y-prosemirror's own transaction, which the filter passes. Which change an undo would
 * take back is Yjs's to know, so while a table is frozen every undo and redo is consumed. False
 * for an editor made without `tableFrame` and while no table is frozen, where the shared undo runs
 * as it does without a frame.
 */
export function consumesSharedUndo(view: EditorView, event: KeyboardEvent | InputEvent): boolean {
  if ((registries.get(view)?.frozen.size ?? 0) === 0) return false;
  const history =
    "inputType" in event
      ? event.inputType === "historyUndo" || event.inputType === "historyRedo"
      : HISTORY_KEYS(view, event);
  if (!history) return false;
  event.preventDefault();
  return true;
}

/** Marks `tr` as a host's whole load (`setMarkdown`, `setDocumentJSON`): a frozen table's filter
 *  passes it. No paste parser or command marks its transaction so. */
export function asHostLoad(tr: Transaction): Transaction {
  return tr.setMeta(HOST_LOAD, true);
}

/**
 * Runs `run`, marking each transaction it dispatches on `view` as a host load (`asHostLoad`), for
 * a write of the host's that dispatches its own transaction: the server's mark projection
 * (`applyRemoteMarks`). A transaction a plugin dispatches from inside that dispatch is its own,
 * and is not marked.
 */
export function dispatchingHostLoads(view: EditorView, run: () => void): void {
  const dispatch = view.dispatch;
  let dispatching = false;
  view.dispatch = (tr) => {
    if (dispatching) {
      dispatch(tr);
      return;
    }
    dispatching = true;
    try {
      dispatch(asHostLoad(tr));
    } finally {
      dispatching = false;
    }
  };
  try {
    run();
  } finally {
    view.dispatch = dispatch;
  }
}

/**
 * The top of `element` on the screen - the top of its table's frame where a frozen table hides
 * it, since a hidden row has no box and so no top of its own (it has no client rects) - for the
 * margin's offsets of the marks (`./lib.ts`'s `markOffsets`, which asks only while the editor
 * holds a frozen frame). Once the table is not frozen, the element's own top again.
 */
export function shownTop(element: HTMLElement): number {
  const frame = element.closest(FROZEN_FRAME);
  if (frame !== null && element.getClientRects().length === 0) {
    return frame.getBoundingClientRect().top;
  }
  return element.getBoundingClientRect().top;
}
