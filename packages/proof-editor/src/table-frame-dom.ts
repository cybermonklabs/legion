import { createButton } from "@legion/design/dom";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { activateOnTouch } from "./quote-selection";
import { FIRST_PAGE_ATTR } from "./table-rows";

export const TABLE_FRAME_MARKS = Object.freeze({
  frame: "data-markdown-table-frame",
  bar: "data-markdown-table-bar",
  resting: "data-markdown-table-resting",
  count: "data-markdown-table-count",
  scroll: "data-markdown-table-scroll",
  content: "data-markdown-table-content",
  projected: "data-markdown-table-projected",
  header: "data-markdown-table-header",
  headerText: "data-markdown-table-header-text",
  headerControls: "data-markdown-table-header-controls",
  sort: "data-markdown-table-sort",
  filterSlot: "data-markdown-table-filter-slot",
  pager: "data-markdown-table-pager",
  active: "data-markdown-table-active",
  firstPage: FIRST_PAGE_ATTR,
  colgroup: "data-markdown-table-colgroup",
  resize: "data-markdown-table-resize",
  resized: "data-markdown-table-resized",
  row: "data-markdown-table-row",
  node: "data-markdown-table-node",
  columns: "data-markdown-table-columns",
  columnsButton: "data-markdown-table-columns-button",
});

export interface TableFrameHeader {
  readonly cell: HTMLTableCellElement;
  readonly sort: HTMLButtonElement;
  readonly filters: HTMLElement;
  readonly resize: HTMLElement;
}

export interface TableFrameHost {
  readonly key: number;
  readonly revision: number;
  readonly frame: HTMLElement;
  readonly table: HTMLTableElement;
  readonly colgroup: HTMLTableColElement;
  readonly contentDOM: HTMLTableSectionElement;
  readonly projected: HTMLTableSectionElement;
  readonly bar: HTMLElement;
  readonly resting: HTMLElement;
  readonly columns: HTMLElement;
  readonly columnsButton: HTMLButtonElement;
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
  setWidths(widths: readonly number[] | null): void;
  measureColumns(): readonly number[];
}

export type TableFramePress =
  | { readonly kind: "all-rows" }
  | { readonly kind: "columns" }
  | { readonly kind: "resize"; readonly column: number; readonly event: PointerEvent }
  | { readonly kind: "search" }
  | { readonly kind: "sort"; readonly column: number };

export function tableResizePress(
  host: TableFrameHost,
  event: PointerEvent
): TableFramePress | undefined {
  const target = event.target;
  if (!(target instanceof Element) || !target.hasAttribute(TABLE_FRAME_MARKS.resize)) return;
  const column = host.headers.findIndex(({ resize }) => resize === target);
  if (column >= 0) return { kind: "resize", column, event };
}

export function activateTableSortOnTouch(event: TouchEvent, activate: () => void): void {
  const target = event.target;
  if (!(target instanceof Element)) return;
  const button = target.closest<HTMLButtonElement>(`button[${TABLE_FRAME_MARKS.sort}]`);
  if (button?.closest("table")?.hasAttribute(TABLE_FRAME_MARKS.resized)) {
    activateOnTouch(event, button, activate);
  }
}

function appendSlot<K extends keyof HTMLElementTagNameMap>(
  parent: Element,
  tag: K,
  mark: string
): HTMLElementTagNameMap[K] {
  const slot = parent.ownerDocument.createElement(tag);
  slot.setAttribute(mark, "");
  parent.append(slot);
  return slot;
}

export function frameParts(doc: Document) {
  const marks = TABLE_FRAME_MARKS;
  const frame = doc.createElement("div");
  frame.setAttribute(marks.frame, "");
  const bar = appendSlot(frame, "div", marks.bar);
  bar.className = "not-prose";
  bar.contentEditable = "false";
  const resting = appendSlot(bar, "div", marks.resting);
  const count = appendSlot(resting, "span", marks.count);
  const columns = appendSlot(resting, "span", marks.columns);
  const columnsButton = createButton(doc, { label: "Columns", look: "secondary" });
  columnsButton.setAttribute(marks.columnsButton, "");
  columnsButton.setAttribute("aria-haspopup", "dialog");
  columnsButton.setAttribute("aria-expanded", "false");
  columns.append(columnsButton);
  const search = createButton(doc, { label: "Search and filter", look: "secondary" });
  resting.append(search);
  const scrollBox = appendSlot(frame, "div", marks.scroll);
  const pager = appendSlot(frame, "div", marks.pager);
  pager.className = "not-prose";
  pager.contentEditable = "false";
  return { frame, bar, resting, count, columns, columnsButton, search, scrollBox, pager };
}

export function tableParts(doc: Document, table = doc.createElement("table")) {
  const marks = TABLE_FRAME_MARKS;
  const body = Array.from(table.children).find(
    (child): child is HTMLTableSectionElement => child.localName === "tbody"
  );
  const contentDOM = body ?? appendSlot(table, "tbody", marks.content);
  if (body !== undefined) body.setAttribute(marks.content, "");
  const colgroup = doc.createElement("colgroup");
  colgroup.setAttribute(marks.colgroup, "");
  table.insertBefore(colgroup, contentDOM);
  const projected = appendSlot(table, "tbody", marks.projected);
  projected.hidden = true;
  projected.contentEditable = "false";
  return { table, colgroup, contentDOM, projected };
}

export function frameHeaderCell(cell: HTMLTableCellElement) {
  const marks = TABLE_FRAME_MARKS;
  const doc = cell.ownerDocument;
  cell.scope = "col";
  const line = doc.createElement("div");
  line.setAttribute(marks.header, "");
  const text = appendSlot(line, "div", marks.headerText);
  while (cell.firstChild !== null) text.append(cell.firstChild);
  const controls = appendSlot(line, "span", marks.headerControls);
  controls.contentEditable = "false";
  controls.className = "not-prose";
  const sort = createButton(doc, { icon: "chevron-down", name: "Sort", look: "ghost" });
  sort.setAttribute(marks.sort, "");
  controls.append(sort);
  const filters = appendSlot(controls, "span", marks.filterSlot);
  const resize = appendSlot(controls, "span", marks.resize);
  resize.setAttribute("aria-hidden", "true");
  cell.append(line);
  return { cell, text, controls, sort, filters, resize };
}

export function markScrollStop(
  scrollBox: HTMLElement,
  label: string | undefined,
  overflowing: boolean
): void {
  if (overflowing && label !== undefined) {
    scrollBox.tabIndex = 0;
    scrollBox.setAttribute("role", "region");
    scrollBox.setAttribute("aria-label", label);
  } else {
    scrollBox.removeAttribute("tabindex");
    scrollBox.removeAttribute("role");
    scrollBox.removeAttribute("aria-label");
  }
}

export function applyWidths(
  { table, colgroup }: Pick<TableFrameHost, "table" | "colgroup">,
  widths: readonly number[] | null
): void {
  const mark = TABLE_FRAME_MARKS.resized;
  if (widths === null) {
    colgroup.replaceChildren();
    table.removeAttribute(mark);
    table.style.removeProperty("width");
    if (table.getAttribute("style") === "") table.removeAttribute("style");
    return;
  }

  if (colgroup.childElementCount !== widths.length) {
    colgroup.replaceChildren(...widths.map(() => table.ownerDocument.createElement("col")));
  }
  const { children } = colgroup;
  let total = 0;
  widths.forEach((width, index) => {
    (children[index] as HTMLTableColElement).style.width = `${width}px`;
    total += width;
  });
  table.setAttribute(mark, "true");
  table.style.width = `${total}px`;
}

export function measureColumns(
  host: Pick<TableFrameHost, "table" | "colgroup" | "headers">,
  stored?: readonly (number | undefined)[]
): readonly number[] {
  const { table, colgroup, headers } = host;
  const mark = TABLE_FRAME_MARKS.resized;
  const resized = table.getAttribute(mark);
  const measure = () =>
    headers.map(({ cell }, index) => stored?.[index] ?? cell.getBoundingClientRect().width);
  if (
    resized === null ||
    (stored !== undefined && headers.every((_, index) => stored[index] !== undefined))
  ) {
    return measure();
  }

  const style = table.getAttribute("style");
  const cols = Array.from(colgroup.childNodes);
  applyWidths(host, null);
  try {
    return measure();
  } finally {
    colgroup.replaceChildren(...cols);
    table.setAttribute(mark, resized);
    if (style !== null) table.setAttribute("style", style);
  }
}
