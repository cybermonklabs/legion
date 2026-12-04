/**
 * The frame of each GFM table the editor draws (INFRA-1722), legion's own.
 *
 * Two node views draw a table inside the frame's DOM that Dispatch's painted posts share
 * (`packages/dispatch/web/src/components/markdown-table-dom-host.ts` builds the same shape): the
 * line above the table, the box that scrolls, a `<colgroup>`, the body that holds ProseMirror's
 * rows, a second body for the rows a host projects, and in each header cell a slot for its
 * controls and one for the edge that resizes its column. This module imports nothing of the web
 * app: the host draws its controls into those places (`EditorTableFrame`), and none of them is
 * part of the document, so none of what the host does there reaches the document or Yjs.
 *
 * While a host has frozen a table (`setActive(true)`, a sort, a search or a filter), a filter of
 * transactions refuses each local change to it, and an undo or a redo that would fall through to
 * y-prosemirror's undo manager - which writes the shared document before ProseMirror hears of it
 * - is consumed before it runs.
 */

import { redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import { keydownHandler } from "@milkdown/kit/prose/keymap";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { DOMSerializer } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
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
}

/** The frame's attribute that says the table is frozen, which the host's sheet reads to hide the
 *  body rows that take edits. */
const ACTIVE_ATTR = "data-markdown-table-active";

/** A frame whose table is frozen, and so whose body rows are hidden. */
const FROZEN_FRAME = `[data-markdown-table-frame][${ACTIVE_ATTR}="true"]`;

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

/** An element of `document`, with its class and attributes. */
function element<K extends keyof HTMLElementTagNameMap>(
  document: Document,
  tag: K,
  className: string,
  attributes: Readonly<Record<string, string>>
): HTMLElementTagNameMap[K] {
  const made = document.createElement(tag);
  if (className !== "") made.className = className;
  for (const [name, value] of Object.entries(attributes)) made.setAttribute(name, value);
  return made;
}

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
   * The filter: refuses `tr`, applied to `state`, when it changes a frozen table. A transaction
   * that changes no document passes, and so do the ones that are not the reader's: y-prosemirror's
   * own, which Yjs already holds and which must never be refused, and a host's whole load or mark
   * projection (`asHostLoad`). Each frozen table is read where its view stands, mapped through the
   * transactions applied since the view's document: an appended transaction is filtered as any
   * other. A whole document drawn again (a sync, a load) maps the table as deleted, so the round's
   * appended normalization of that accepted change is not held against the table it replaced.
   */
  accepts(tr: Transaction, state: EditorState): boolean {
    if (!tr.docChanged || this.frozen.size === 0) return true;
    // y-prosemirror's sync (a peer's edit, the binding's render, the progressive build's batches)
    // is already in Yjs and must never be refused; host whole loads carry HOST_LOAD.
    const sync = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
    if (sync?.isChangeOrigin === true || tr.getMeta(HOST_LOAD) === true) return true;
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
      if (changesTable(tr, state.doc, pos)) return false;
    }
    return true;
  }
}

/** Each editor's tables, by its view, for `tableFrameNodeViews`. */
const registries = new WeakMap<EditorView, TableFrames>();

/**
 * A table's view: `dom` is the frame, `contentDOM` the body that holds ProseMirror's rows - its
 * header row and its body rows, in document order, which this view never edits, moves or hides.
 * Everything else is the host's: the bar, the scroll box, the `<colgroup>`, the projected body,
 * an attribute or a style on the frame, the box or the table. ProseMirror reads none of it
 * (`ignoreMutation`), and no event in it reaches the editor's keymaps or input handlers
 * (`stopEvent`).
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
    this.table.classList.add("dispatch-markdown-table");
    const hole = spec.contentDOM;
    this.contentDOM =
      hole !== undefined && hole !== this.table && hole.localName === "tbody"
        ? (hole as HTMLTableSectionElement)
        : document.createElement("tbody");
    this.contentDOM.setAttribute("data-markdown-table-content", "");
    this.colgroup = element(document, "colgroup", "", { "data-markdown-table-colgroup": "" });
    this.projected = element(document, "tbody", "dispatch-table-projected", {
      contenteditable: "false",
      "data-markdown-table-projected": "",
    });
    this.projected.hidden = true;
    this.table.replaceChildren(this.colgroup, this.contentDOM, this.projected);
    this.scrollBox = element(document, "div", "dispatch-table-scroll", {
      "data-markdown-table-scroll": "",
    });
    this.scrollBox.append(this.table);
    this.bar = element(document, "div", "dispatch-table-bar not-prose", {
      contenteditable: "false",
      "data-markdown-table-bar": "",
    });
    this.dom = element(document, "div", "dispatch-table-frame", {
      [ACTIVE_ATTR]: "false",
      "data-markdown-table-frame": "",
    });
    this.dom.append(this.bar, this.scrollBox);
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
    if (active) this.frames.frozen.add(this);
    else this.frames.frozen.delete(this);
    this.dom.setAttribute(ACTIVE_ATTR, String(active));
    // Tailwind's preflight holds `[hidden]` at `display: none`, over the sheet's rule for an
    // active frame's projected body.
    this.projected.hidden = !active;
  }

  /** The same view, and so the same slots and the host's portals in them, for every table node:
   *  a peer's edit of its cells or rows. Another node type is another view. */
  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    if (!node.sameMarkup(this.node)) {
      this.tableAttributes = redrawAttributes(this.table, node, this.tableAttributes);
      this.table.classList.add("dispatch-markdown-table");
    }
    if (!node.eq(this.node)) {
      this.revision += 1;
      this.frames.changed();
    }
    this.node = node;
    return true;
  }

  stopEvent(event: Event): boolean {
    return !inside(this.contentDOM, event.target);
  }

  /**
   * Every mutation outside the content body is the host's. A selection is read where it lies in
   * the content body or while the table is not frozen, as ProseMirror reads any; while frozen, a
   * selection whose common container lies outside the content body - inside the projected rows,
   * or spanning the header and the projected rows for a copy - is ignored so ProseMirror does not
   * map it into the hidden rows and overwrite the DOM selection.
   */
  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (inside(this.contentDOM, mutation.target)) return false;
    if (mutation.type === "selection") return this.frames.frozen.has(this);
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
    const document = view.dom.ownerDocument;
    this.node = node;
    this.dom = drawn(node, document).dom as HTMLTableCellElement;
    this.cellAttributes = this.dom.getAttributeNames();
    this.dom.setAttribute("data-markdown-table-header", "");
    this.contentDOM = element(document, "div", "dispatch-table-header-text", {
      "data-markdown-table-header-text": "",
    });
    const controls = element(document, "span", "dispatch-table-header-controls not-prose", {
      contenteditable: "false",
      "data-markdown-table-header-controls": "",
    });
    const inner = element(document, "div", "dispatch-table-header-inner", {});
    inner.append(this.contentDOM, controls);
    const resize = element(document, "span", "dispatch-table-header-resize not-prose", {
      contenteditable: "false",
      "data-markdown-table-header-resize": "",
    });
    this.dom.replaceChildren(inner, resize);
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
 * The editor's table frames: the node views of `table` and `table_header` (a `table_cell` keeps
 * ProseMirror's own), the filter of transactions that refuses a local change to a frozen table,
 * and the undo gate. `./lib.ts` installs it with the editor's other plugins, before the document
 * is built and before the Yjs binding, whose keymap comes after every plugin of the editor's.
 */
export function tableFramePlugin(options: TableFrameOptions) {
  return $prose(() => {
    const frames = new TableFrames(options);
    return new Plugin<Since | null>({
      key: tableFrameKey,
      state: {
        init: () => null,
        apply: (tr, previous, oldState) => frames.since(tr, previous, oldState),
      },
      filterTransaction: (tr, state) => frames.accepts(tr, state),
      props: {
        nodeViews: frames.nodeViews,
        // Ahead of the collab keymap, which falls back to y-prosemirror's undo manager when
        // prosemirror-history declines. An undo prosemirror-history takes goes through the filter.
        handleKeyDown: keydownHandler({
          "Mod-Shift-z": (state) => frames.consumesHistory(state, true),
          "Mod-y": (state) => frames.consumesHistory(state, true),
          "Mod-z": (state) => frames.consumesHistory(state, false),
        }),
        handleDOMEvents: {
          beforeinput: (view, event) => {
            const redo = event.inputType === "historyRedo";
            if (!redo && event.inputType !== "historyUndo") return false;
            if (!frames.consumesHistory(view.state, redo)) return false;
            event.preventDefault();
            return true;
          },
        },
      },
      view: (view) => {
        frames.bind(view);
        frames.report();
        return { update: () => frames.report() };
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
 * margin's offsets of the marks (`./lib.ts`'s `markOffsets`). Once the table is not frozen, the
 * element's own top again.
 */
export function shownTop(element: HTMLElement): number {
  const frame = element.closest(FROZEN_FRAME);
  if (frame !== null && element.getClientRects().length === 0) {
    return frame.getBoundingClientRect().top;
  }
  return element.getBoundingClientRect().top;
}
