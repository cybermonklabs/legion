import { createButton } from "@legion/design/dom";
import { DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, Selection, type Transaction } from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  RemoveMarkStep,
  RemoveNodeMarkStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import type { EditorView, NodeView, ViewMutationRecord } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { insertHostOf, insertMenusOf } from "./file-insertion";
import { domObserverOf } from "./progressive-build";
import { resizeObserverOf } from "./scroller-names";
import { isADocumentLoad } from "./table-editing";
import {
  type ChangedRanges,
  fromPeer,
  keepPageSelection,
  protectionKey,
  type TableFramesState,
  TableProtection,
} from "./table-frame-protection";
import { FIRST_PAGE_ATTR, REVEAL_ROWS_EVENT, TABLE_PAGE_SIZE } from "./table-rows";
import { type AnchoredBlock, portalSlot } from "./typed-block-views";

export interface TableFrameHeader {
  readonly cell: HTMLTableCellElement;
  readonly sort: HTMLButtonElement;
  readonly filters: HTMLElement;
}

export interface EditorTableFrame {
  readonly key: number;
  readonly frame: HTMLElement;
  readonly table: HTMLTableElement;
  readonly contentDOM: HTMLTableSectionElement;
  readonly projected: HTMLTableSectionElement;
  readonly bar: HTMLElement;
  readonly resting: HTMLElement;
  readonly search: HTMLButtonElement;
  readonly scrollBox: HTMLElement;
  readonly headers: readonly TableFrameHeader[];
  readonly node: ProseMirrorNode;
  readonly editable: boolean;
  readonly index: number;
  readonly pageSize: number;
  readonly pager: HTMLElement;
  showRows(rows: DocumentFragment | null): void;
  readPaging(): void;
}

export type TableFramePress =
  | { readonly kind: "all-rows" }
  | { readonly kind: "search" }
  | { readonly kind: "sort"; readonly column: number };

export interface TableFrameOptions {
  readonly allRows: (frame: EditorTableFrame) => boolean;
  readonly onChange: (frames: readonly EditorTableFrame[]) => void;
  readonly onPress: (frame: EditorTableFrame, press: TableFramePress) => void;
  readonly anchor?: AnchoredBlock;
  readonly menus?: boolean;
}

const HEADER_TEXT = "data-markdown-table-header-text";
const SORT = "data-markdown-table-sort";
const MENU_GUTTER = 44 + 4;
const NO_CHANGES: ChangedRanges = [];

function keepTableMenuRoom(frame: HTMLElement, enabled: boolean): void {
  const win = frame.ownerDocument.defaultView;
  if (win === null || !win.matchMedia("(width < 48rem) and (any-pointer: coarse)").matches) return;
  const { left, right, width } = frame.getBoundingClientRect();
  if (width === 0) return;
  let edge = 0;
  let farEdge = frame.ownerDocument.documentElement.clientWidth;
  for (let box = frame.parentElement; box !== null; box = box.parentElement) {
    const { overflowX } = win.getComputedStyle(box);
    if (!overflowX || overflowX === "visible") continue;
    const bounds = box.getBoundingClientRect();
    edge = Math.max(edge, bounds.left + box.clientLeft);
    farEdge = Math.min(farEdge, bounds.left + box.clientLeft + box.clientWidth);
  }
  const style = win.getComputedStyle(frame);
  const atLeft = Number.parseFloat(style.marginLeft) || 0;
  const atRight = Number.parseFloat(style.marginRight) || 0;
  const inset = enabled ? Math.max(0, MENU_GUTTER - (left - atLeft - edge)) : 0;
  const outset = Math.min(inset, Math.max(0, farEdge - (right + atRight)));
  for (const [name, pixels] of [
    ["--proof-table-menu-inset", inset],
    ["--proof-table-menu-outset", outset],
  ] as const) {
    const next = pixels === 0 ? "" : `${pixels}px`;
    if (frame.style.getPropertyValue(name) !== next) frame.style.setProperty(name, next);
  }
}

function menusOf(view: EditorView, options: TableFrameOptions): boolean {
  return insertHostOf(view) === undefined ? options.menus === true : insertMenusOf(view);
}

let nextKey = 0;
const headers = new WeakMap<Element, TableFrameHeader>();

function appendSlot<K extends keyof HTMLElementTagNameMap>(
  parent: Element,
  tag: K,
  attribute: string
): HTMLElementTagNameMap[K] {
  const slot = parent.ownerDocument.createElement(tag);
  slot.setAttribute(attribute, "");
  parent.append(slot);
  return slot;
}

function drawn(node: ProseMirrorNode, doc: Document): HTMLElement {
  const output = node.type.spec.toDOM?.(node);
  if (output === undefined) throw new Error(`No DOM drawing for ${node.type.name}`);
  return DOMSerializer.renderSpec(doc, output).dom as HTMLElement;
}

function updateAttributes(
  target: HTMLElement,
  before: ProseMirrorNode,
  after: ProseMirrorNode
): void {
  if (before.sameMarkup(after)) return;
  const { ownerDocument } = target;
  const old = drawn(before, ownerDocument);
  const next = drawn(after, ownerDocument);
  for (const name of old.getAttributeNames())
    if (!next.hasAttribute(name)) target.removeAttribute(name);
  for (const { name, value } of next.attributes) target.setAttribute(name, value);
}

function inside(container: Element, target: EventTarget | null): boolean {
  return target instanceof Node && container.contains(target);
}

class TableHeaderView implements NodeView {
  readonly dom: HTMLTableCellElement;
  readonly contentDOM: HTMLElement;
  private readonly controls: HTMLElement;
  private readonly button: HTMLButtonElement;

  constructor(
    private node: ProseMirrorNode,
    document: Document
  ) {
    this.dom = drawn(node, document) as HTMLTableCellElement;
    this.dom.scope = "col";
    const line = appendSlot(this.dom, "div", "data-markdown-table-header");
    this.contentDOM = appendSlot(line, "div", HEADER_TEXT);
    this.controls = appendSlot(line, "span", "data-markdown-table-header-controls");
    this.controls.contentEditable = "false";
    this.controls.className = "not-prose";
    this.button = createButton(document, { icon: "chevron-down", name: "Sort", look: "ghost" });
    this.button.setAttribute(SORT, "");
    this.controls.append(this.button);
    const filters = appendSlot(this.controls, "span", "data-markdown-table-filter-slot");
    headers.set(this.dom, { cell: this.dom, filters, sort: this.button });
    this.name();
  }

  private name(): void {
    const name = this.node.textContent.trim();
    this.button.setAttribute("aria-label", name === "" ? "Sort column" : `Sort by ${name}`);
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    updateAttributes(this.dom, this.node, node);
    if (node.content !== this.node.content) {
      this.node = node;
      this.name();
    } else this.node = node;
    return true;
  }

  stopEvent(event: Event): boolean {
    return inside(this.controls, event.target);
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    return mutation.type !== "selection" && !inside(this.contentDOM, mutation.target);
  }
}

function caretAt(document: Document, event: MouseEvent): { node: Node; offset: number } | null {
  if (typeof document.caretPositionFromPoint === "function") {
    const at = document.caretPositionFromPoint(event.clientX, event.clientY);
    return at === null ? null : { node: at.offsetNode, offset: at.offset };
  }
  const at = document.caretRangeFromPoint?.(event.clientX, event.clientY);
  return at == null ? null : { node: at.startContainer, offset: at.startOffset };
}

interface LocalWork {
  readonly changed: ChangedRanges;
  readonly moved: boolean;
}

const NO_WORK: LocalWork = { changed: NO_CHANGES, moved: false };

function unmappedRange(step: Step | undefined): readonly [number, number] | undefined {
  if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) return [step.from, step.to];
  if (
    step instanceof AttrStep ||
    step instanceof AddNodeMarkStep ||
    step instanceof RemoveNodeMarkStep
  ) {
    return [step.pos, step.pos + 1];
  }
  return undefined;
}

function throughLocalWork(tr: Transaction, since: LocalWork): LocalWork {
  const changed =
    since.changed.length === 0
      ? since.changed
      : since.changed.map(
          ([from, to]) => [tr.mapping.map(from, -1), tr.mapping.map(to, 1)] as const
        );
  const root = (tr.getMeta("appendedTransaction") as Transaction | undefined) ?? tr;
  if (fromPeer(root) || isADocumentLoad(tr)) return { changed, moved: since.moved };
  if (!tr.docChanged) return { changed, moved: since.moved || tr.selectionSet };
  const added: (readonly [number, number])[] = [...changed];
  tr.mapping.maps.forEach((map, index) => {
    const after = tr.mapping.slice(index + 1);
    map.forEach((_oldStart, _oldEnd, start, end) => {
      added.push([after.map(start, -1), after.map(end, 1)]);
    });
    const range = unmappedRange(tr.steps[index]);
    if (range !== undefined) added.push([after.map(range[0], 1), after.map(range[1], -1)]);
  });
  return { changed: added, moved: true };
}

interface PageSelection {
  readonly anchorNode: Node;
  readonly anchorOffset: number;
  readonly focusNode: Node;
  readonly focusOffset: number;
}

function pageSelectionOf(view: EditorView): PageSelection | undefined {
  const page = view.dom.ownerDocument.getSelection();
  if (page === null || page.anchorNode === null || page.focusNode === null) return undefined;
  if (!view.dom.contains(page.anchorNode) || !view.dom.contains(page.focusNode)) return undefined;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = page;
  return { anchorNode, anchorOffset, focusNode, focusOffset };
}

function samePlace(left: PageSelection, right: PageSelection): boolean {
  return (
    left.anchorNode === right.anchorNode &&
    left.anchorOffset === right.anchorOffset &&
    left.focusNode === right.focusNode &&
    left.focusOffset === right.focusOffset
  );
}

function selectionCovers(view: EditorView, from: number, to: number): boolean {
  return view.state.selection.ranges.some(({ $from, $to }) => $from.pos < to && $to.pos > from);
}

class TableFrames {
  readonly protection = new TableProtection();
  readonly mounted = new Set<TableFrameView>();
  private sizes: ResizeObserver | undefined;
  private readonly measured = new WeakMap<Element, TableFrameView>();
  private readonly unplaced = new Set<TableFrameView>();
  private notify = false;
  private order: readonly TableFrameView[] | undefined;
  private announcedAnchor: HTMLElement | undefined;
  private drag: "none" | "pressed" | "selecting" = "none";
  private stalePage: PageSelection | undefined;

  constructor(
    readonly options: TableFrameOptions,
    private readonly label: string | undefined
  ) {}

  watch(frame: TableFrameView): void {
    this.mounted.add(frame);
    this.unplaced.add(frame);
    for (const target of [frame.scrollBox, frame.table]) {
      this.measured.set(target, frame);
      this.sizes?.observe(target);
    }
    this.changed();
  }

  unwatch(frame: TableFrameView): void {
    for (const target of [frame.scrollBox, frame.table]) this.sizes?.unobserve(target);
    this.mounted.delete(frame);
    this.unplaced.delete(frame);
    this.protection.frozen.delete(frame);
    this.changed();
  }

  ordered(): readonly TableFrameView[] {
    this.order ??= [...this.mounted].sort((a, b) => (a.getPos() ?? 0) - (b.getPos() ?? 0));
    return this.order;
  }

  changed(): void {
    this.order = undefined;
    if (this.notify) return;
    this.notify = true;
    queueMicrotask(() => {
      this.notify = false;
      const view = this.protection.view;
      if (view !== undefined && !view.isDestroyed) {
        const menus = view.editable && menusOf(view, this.options);
        for (const frame of this.unplaced) keepTableMenuRoom(frame.dom, menus);
      }
      this.unplaced.clear();
      const frames = this.ordered();
      const anchor = frames.find((frame) => frame.anchor !== undefined)?.anchor;
      if (anchor !== this.announcedAnchor && this.options.anchor !== undefined) {
        this.announcedAnchor = anchor;
        const { blockId, onHostChange } = this.options.anchor;
        onHostChange(anchor === undefined ? undefined : { blockId, slot: anchor });
      }
      this.options.onChange(frames);
    });
  }

  measure(frames: Iterable<TableFrameView>, laidOut: boolean): void {
    const view = this.protection.view;
    if (view === undefined || view.isDestroyed) return;
    const { editable } = view;
    const read = laidOut || !editable;
    const sides = Array.from(frames, (frame) => {
      const box = frame.scrollBox;
      return [frame, read && box.clientWidth > 0 && box.scrollWidth > box.clientWidth] as const;
    });
    const menus = editable && menusOf(view, this.options);
    for (const [frame, overflows] of sides) {
      const box = frame.scrollBox;
      if (editable) box.removeAttribute("tabindex");
      if (read && overflows && this.label !== undefined) {
        if (!editable) box.tabIndex = 0;
        box.setAttribute("role", "region");
        box.setAttribute("aria-label", this.label);
      } else if (read) {
        box.removeAttribute("tabindex");
        box.removeAttribute("role");
        box.removeAttribute("aria-label");
      }
      keepTableMenuRoom(frame.dom, menus);
    }
  }

  revealTouched(view: EditorView, work: LocalWork): boolean {
    if (!view.editable) return false;
    const placed = work.moved || view.hasFocus();
    let revealed = false;
    for (const frame of this.mounted) {
      if (this.protection.frozen.has(frame)) continue;
      const hidden = frame.hiddenRows();
      if (hidden === undefined) continue;
      const { from, start, to } = hidden;
      const end = start + frame.node.nodeSize;
      const selected = placed && selectionCovers(view, from, to);
      const edit = work.changed.some(([a, b]) => a <= to && b >= from && (a > start || b < end));
      if ((!selected && !edit) || !frame.revealRows()) continue;
      revealed ||= selected;
    }
    return revealed;
  }

  revealSelected(view: EditorView, frames: Iterable<TableFrameView> = this.mounted): void {
    if (!view.editable || !view.hasFocus()) return;
    for (const frame of frames) {
      if (this.protection.frozen.has(frame)) continue;
      const hidden = frame.hiddenRows();
      if (hidden !== undefined && selectionCovers(view, hidden.from, hidden.to)) frame.revealRows();
    }
  }

  leaveHiddenRows(frame: TableFrameView): void {
    queueMicrotask(() => {
      const view = this.protection.view;
      if (view === undefined || view.isDestroyed || !view.editable) return;
      const hidden = frame.hiddenRows();
      if (hidden === undefined) return;
      if (!selectionCovers(view, hidden.from, hidden.to)) return;
      const shown = Selection.near(view.state.doc.resolve(hidden.from), -1);
      view.dispatch(view.state.tr.setSelection(shown));
      this.stalePage = view.hasFocus() ? undefined : pageSelectionOf(view);
    });
  }

  drawSelectionOnReturn(view: EditorView): void {
    const stale = this.stalePage;
    this.stalePage = undefined;
    const page = view.dom.ownerDocument.getSelection();
    const now = pageSelectionOf(view);
    if (stale === undefined || page === null || now === undefined || !samePlace(stale, now)) return;
    const observer = domObserverOf(view);
    const { anchor, head } = view.state.selection;
    const start = view.domAtPos(anchor);
    const end = view.domAtPos(head);
    observer.disconnectSelection();
    page.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
    observer.setCurSelection();
    observer.connectSelection();
  }

  startSelection(event: MouseEvent): void {
    this.drag = event.button === 0 ? "pressed" : "none";
  }

  carrySelection = (event: MouseEvent): void => {
    const release = event.type === "mouseup";
    const drag = this.drag;
    if (release || (event.buttons & 1) === 0) this.drag = "none";
    else if (drag === "pressed") this.drag = "selecting";
    if (drag !== "selecting") return;
    const view = this.protection.view;
    if (view === undefined) return;
    for (const table of this.protection.frozen) {
      if (!inside(table.projected, event.target)) continue;
      const doc = table.projected.ownerDocument;
      const point = caretAt(doc, event);
      const selection = doc.getSelection();
      if (point === null || selection?.anchorNode == null || !table.projected.contains(point.node))
        return;
      event.preventDefault();
      selection.extend(point.node, point.offset);
      if (release) keepPageSelection(view);
      return;
    }
  };

  observe(view: EditorView): () => void {
    const Observer = resizeObserverOf(view);
    this.sizes =
      Observer === undefined
        ? undefined
        : new Observer((entries) => {
            const changed = new Set<TableFrameView>();
            for (const { target } of entries) {
              const frame = this.measured.get(target);
              if (frame !== undefined) changed.add(frame);
            }
            this.measure(changed, true);
          });
    for (const frame of this.mounted) {
      this.sizes?.observe(frame.scrollBox);
      this.sizes?.observe(frame.table);
    }
    const doc = view.dom.ownerDocument;
    doc.addEventListener("mousemove", this.carrySelection, true);
    doc.addEventListener("mouseup", this.carrySelection, true);
    return () => {
      this.sizes?.disconnect();
      this.sizes = undefined;
      doc.removeEventListener("mousemove", this.carrySelection, true);
      doc.removeEventListener("mouseup", this.carrySelection, true);
    };
  }
}

class TableFrameView implements NodeView, EditorTableFrame {
  readonly key = nextKey++;
  readonly pageSize = TABLE_PAGE_SIZE;
  readonly pager: HTMLElement;
  readonly dom: HTMLElement;
  readonly bar: HTMLElement;
  readonly resting: HTMLElement;
  readonly search: HTMLButtonElement;
  readonly scrollBox: HTMLElement;
  readonly table: HTMLTableElement;
  readonly contentDOM: HTMLTableSectionElement;
  readonly projected: HTMLTableSectionElement;
  private readonly count: HTMLElement;
  private readonly doc: Document;
  anchor: HTMLElement | undefined;

  constructor(
    public node: ProseMirrorNode,
    private readonly view: EditorView,
    readonly getPos: () => number | undefined,
    private readonly frames: TableFrames
  ) {
    const doc = view.dom.ownerDocument;
    this.doc = doc;
    this.dom = doc.createElement("div");
    this.dom.addEventListener(REVEAL_ROWS_EVENT, () => this.revealRows());
    this.dom.setAttribute("data-markdown-table-frame", "");
    this.bar = appendSlot(this.dom, "div", "data-markdown-table-bar");
    this.bar.className = "not-prose";
    this.bar.contentEditable = "false";
    this.resting = appendSlot(this.bar, "div", "data-markdown-table-resting");
    this.count = appendSlot(this.resting, "span", "data-markdown-table-count");
    this.search = createButton(doc, { label: "Search and filter", look: "secondary" });
    this.resting.append(this.search);
    this.scrollBox = appendSlot(this.dom, "div", "data-markdown-table-scroll");
    this.table = drawn(node, doc) as HTMLTableElement;
    this.scrollBox.append(this.table);
    this.table.replaceChildren();
    this.contentDOM = appendSlot(this.table, "tbody", "data-markdown-table-content");
    this.projected = appendSlot(this.table, "tbody", "data-markdown-table-projected");
    this.projected.hidden = true;
    this.projected.contentEditable = "false";
    this.pager = appendSlot(this.dom, "div", "data-markdown-table-pager");
    this.pager.className = "not-prose";
    this.pager.contentEditable = "false";
    this.dom.addEventListener("click", this.pressed);
    this.dom.addEventListener(
      "mousedown",
      (event) => {
        if (event.button !== 0 || event.shiftKey || this.projected.hidden) return;
        if (!inside(this.projected, event.target) && !inside(this.bar, event.target)) return;
        const selection = doc.getSelection();
        if (selection !== null && !selection.isCollapsed) selection.collapse(this.projected, 0);
      },
      true
    );
    this.countRows();
    this.syncAnchor();
    frames.watch(this);
    this.page();
  }

  get frame(): HTMLElement {
    return this.dom;
  }

  get editable(): boolean {
    return this.view.editable;
  }

  get index(): number {
    return this.frames.ordered().indexOf(this);
  }

  readPaging(): void {
    if (this.page()) this.frames.leaveHiddenRows(this);
  }

  private page(): boolean {
    const paged = this.node.childCount > this.pageSize + 1 && !this.frames.options.allRows(this);
    const began = paged && !this.dom.hasAttribute(FIRST_PAGE_ATTR);
    this.dom.toggleAttribute(FIRST_PAGE_ATTR, paged);
    return began;
  }

  hiddenRows(): { readonly from: number; readonly start: number; readonly to: number } | undefined {
    if (!this.dom.hasAttribute(FIRST_PAGE_ATTR)) return undefined;
    const start = this.getPos();
    if (start === undefined) return undefined;
    let from = start + 1;
    for (let index = 0; index <= this.pageSize; index += 1) from += this.node.child(index).nodeSize;
    return { from, start, to: start + this.node.nodeSize - 1 };
  }

  revealRows(): boolean {
    this.frames.options.onPress(this, { kind: "all-rows" });
    this.page();
    return !this.dom.hasAttribute(FIRST_PAGE_ATTR);
  }

  get headers(): readonly TableFrameHeader[] {
    return Array.from(this.contentDOM.firstElementChild?.children ?? []).flatMap(
      (cell) => headers.get(cell) ?? []
    );
  }

  private countRows(): void {
    const count = Math.max(0, this.node.childCount - 1);
    this.count.textContent = `${count} ${count === 1 ? "row" : "rows"}`;
  }

  private syncAnchor(): void {
    const id = this.frames.options.anchor?.blockId;
    if (id === undefined) return;
    let found = id === blockIdOf(this.node);
    if (!found)
      this.node.descendants((child) => {
        found ||= id === blockIdOf(child);
        return !found && !child.isTextblock;
      });
    if (found && this.anchor === undefined) {
      const anchor = portalSlot(this.doc, "dispatchThreadSlot", id);
      anchor.dataset.quoteSkip = "";
      this.dom.dataset.dispatchThreadAnchor = id;
      this.dom.append(anchor);
      this.anchor = anchor;
    } else if (!found && this.anchor !== undefined) {
      this.anchor.remove();
      this.anchor = undefined;
      delete this.dom.dataset.dispatchThreadAnchor;
    }
  }

  private pressed = (event: MouseEvent): void => {
    if (event.target === this.search) {
      this.frames.options.onPress(this, { kind: "search" });
      return;
    }
    const target = event.target;
    if (!(target instanceof Element)) return;
    const button = target.closest(`[${SORT}]`);
    if (button === null) return;
    const cell = button.closest<HTMLTableCellElement>("th");
    const row = this.contentDOM.firstElementChild;
    if (cell !== null && row !== null && cell.parentElement === row) {
      const column = Array.from(row.children).indexOf(cell);
      this.frames.options.onPress(this, { kind: "sort", column });
    }
  };

  showRows(rows: DocumentFragment | null): void {
    if (!this.frames.mounted.has(this)) return;
    const active = rows !== null;
    const wasActive = this.frames.protection.frozen.has(this);
    if (rows === null) {
      this.frames.protection.frozen.delete(this);
      this.projected.replaceChildren();
    } else {
      this.frames.protection.frozen.add(this);
      this.projected.replaceChildren(rows);
    }
    this.projected.hidden = !active;
    this.dom.toggleAttribute("data-markdown-table-active", active);
    if (wasActive !== active) this.view.dom.dispatchEvent(new Event("proof-table-view-change"));
    if (wasActive && !active) this.frames.revealSelected(this.view, [this]);
  }

  update(node: ProseMirrorNode): boolean {
    if (node.type !== this.node.type) return false;
    const before = this.node;
    this.node = node;
    updateAttributes(this.table, before, node);
    if (node !== before) {
      if (node.childCount !== before.childCount) {
        this.countRows();
        this.page();
      }
      this.syncAnchor();
      this.frames.changed();
    }
    return true;
  }

  stopEvent(event: Event): boolean {
    if (
      (event.type === "dragstart" || event.type === "drop" || event.type === "paste") &&
      inside(this.projected, event.target)
    ) {
      event.preventDefault();
    }
    return !inside(this.contentDOM, event.target);
  }

  ignoreMutation(mutation: ViewMutationRecord): boolean {
    if (inside(this.contentDOM, mutation.target)) return false;
    if (mutation.type !== "selection") return true;
    if (this.projected.hidden) return false;
    keepPageSelection(this.view);
    return true;
  }

  destroy(): void {
    this.frames.unwatch(this);
  }
}

function prevent(event: Event): true {
  event.preventDefault();
  return true;
}

export function tableFramesPlugin(options: TableFrameOptions, label: string | undefined) {
  return $prose(() => {
    const frames = new TableFrames(options, label);
    const { protection } = frames;
    let seen: TableFramesState | undefined;
    return new Plugin<TableFramesState>({
      key: protectionKey,
      state: {
        init: () => ({ ...NO_WORK, protection: null }),
        apply: (tr, prior, state) => ({
          ...throughLocalWork(tr, prior === seen ? NO_WORK : prior),
          protection: protection.through(tr, prior.protection, state),
        }),
      },
      filterTransaction: (tr, state) => isADocumentLoad(tr) || protection.accepts(tr, state),
      props: {
        nodeViews: {
          table: (node, view, getPos) => new TableFrameView(node, view, getPos, frames),
          table_header: (node, view) => new TableHeaderView(node, view.dom.ownerDocument),
        },
        createSelectionBetween(view, $anchor) {
          if ($anchor.doc !== view.state.doc || !protection.selectionInProjection()) return null;
          keepPageSelection(view);
          return view.state.selection;
        },
        handleDOMEvents: {
          focus(view) {
            frames.drawSelectionOnReturn(view);
            frames.revealSelected(view);
            return false;
          },
          mousedown(_view, event) {
            frames.startSelection(event);
            return false;
          },
          beforeinput: (_view, event) => protection.selectionTouchesTable() && prevent(event),
          copy: () => protection.selectionInProjection(),
          cut: (_view, event) => protection.selectionTouchesTable() && prevent(event),
          dragstart: (_view, event) => protection.selectionTouchesTable() && prevent(event),
          drop: (view, event) =>
            view.dragging !== null && protection.selectionTouchesTable() && prevent(event),
          paste: (_view, event) => protection.selectionTouchesTable() && prevent(event),
          keydown: (_view, event) => {
            protection.holdKey();
            return protection.selectionInProjection() && !(event.metaKey || event.ctrlKey);
          },
        },
      },
      view(view) {
        protection.bind(view);
        const off = frames.observe(view);
        let editable = view.editable;
        let menus = menusOf(view, options);
        frames.measure(frames.mounted, false);
        return {
          destroy: off,
          update() {
            const current = protectionKey.getState(view.state);
            const work = current === undefined || current === seen ? NO_WORK : current;
            seen = current;
            if (frames.revealTouched(view, work) && view.hasFocus()) {
              queueMicrotask(() => {
                if (!view.isDestroyed) view.dispatch(view.state.tr.scrollIntoView());
              });
            }
            if (editable === view.editable && menus === menusOf(view, options)) return;
            editable = view.editable;
            menus = menusOf(view, options);
            frames.measure(frames.mounted, false);
            frames.changed();
          },
        };
      },
    });
  });
}
