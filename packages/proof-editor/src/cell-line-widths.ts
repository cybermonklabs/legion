import { TABLE_FRAME_MARKS } from "./table-frame-dom";
import { TABLE_PAGE_SIZE } from "./table-rows";

const CELL_LINE = "--proof-cell-line";
const COLUMN_LINE = "--proof-column-line";
const COLUMN_LINE_ATTR = "data-proof-column-line";

export const CELL_LINE_CLASS = "proof-cell-line";

const COPY_CLASS = "proof-cell-line-copy";

const SVG_NAMESPACE = "http://www.w3.org/2000/svg";
const HIDDEN_CELLS_PER_FRAME = 64;

type CellLineHost = "body" | "editor";

interface CellLines {
  readonly root: HTMLElement;
  readonly host: CellLineHost;
  live: boolean;
  composing: boolean;
  readonly tables: Set<HTMLTableElement>;
  readonly pending: WeakSet<HTMLTableElement>;
  readonly fonts: WeakMap<HTMLTableElement, string>;
}

interface ColumnHint {
  readonly body: number;
  readonly header: number | undefined;
}

const marks = TABLE_FRAME_MARKS;

const roots = new Set<CellLines>();
const readerOf = new WeakMap<Element, CellLines>();
const made = new WeakSet<Node>();
const widths = new WeakMap<HTMLTableCellElement, number>();
const paged = new WeakSet<HTMLTableElement>();
const columnHints = new Set<HTMLTableElement>();
const completedColumnHints = new WeakMap<HTMLTableElement, readonly ColumnHint[]>();
const heldColumnHints = new WeakSet<HTMLTableElement>();
let waiting = new Map<HTMLTableCellElement, CellLines>();
let deferred = new Map<HTMLTableCellElement, CellLines>();
let wholes = new Set<HTMLTableElement>();
let frame: number | undefined;
let sizes: ResizeObserver | undefined;

function cellLineBox(document: Document): HTMLElement {
  const box = document.createElement("span");
  box.className = CELL_LINE_CLASS;
  box.setAttribute("aria-hidden", "true");
  return box;
}

export function editorCellLineBox(document: Document): HTMLElement {
  const box = cellLineBox(document);
  const line = document.createElementNS(SVG_NAMESPACE, "svg");
  line.setAttribute("width", "0");
  line.setAttribute("height", "0");
  box.append(line);
  return box;
}

function cellContent(cell: HTMLTableCellElement): Element {
  return cell.querySelector(`:scope > [${marks.header}] > [${marks.headerText}]`) ?? cell;
}

function editorBox(content: Element): HTMLElement | undefined {
  const last = content.lastElementChild;
  return last instanceof HTMLElement && last.classList.contains(CELL_LINE_CLASS) ? last : undefined;
}

function reads(lines: CellLines, cell: HTMLTableCellElement): boolean {
  return (
    lines.host === "body" ||
    cell.parentElement?.parentElement?.hasAttribute(marks.projected) === true ||
    editorBox(cellContent(cell)) !== undefined
  );
}

function fontOf(table: HTMLTableElement): string {
  const style = getComputedStyle(table);
  return [
    style.fontFamily,
    style.fontSize,
    style.fontStyle,
    style.fontWeight,
    style.fontStretch,
    style.letterSpacing,
    style.wordSpacing,
  ].join("|");
}

function canRead(cells: ReadonlyMap<HTMLTableCellElement, CellLines>): boolean {
  for (const lines of cells.values()) if (!lines.composing) return true;
  return false;
}

function schedule(): void {
  if (
    frame !== undefined ||
    (waiting.size === 0 && wholes.size === 0 && columnHints.size === 0 && !canRead(deferred))
  )
    return;
  frame = requestAnimationFrame(readWaitingCells);
}

function firstHiddenRow(table: HTMLTableElement): number {
  const scroll = table.parentElement;
  const frame = scroll?.parentElement;
  if (!scroll?.hasAttribute(marks.scroll) || !frame?.hasAttribute(marks.frame)) return Infinity;
  if (frame.hasAttribute(marks.active)) return 1;
  if (frame.hasAttribute(marks.firstPage)) return TABLE_PAGE_SIZE + 1;
  return Infinity;
}

function queueCell(lines: CellLines, cell: HTMLTableCellElement, isHidden: boolean): void {
  if (isHidden) {
    waiting.delete(cell);
    deferred.set(cell, lines);
  } else {
    deferred.delete(cell);
    waiting.set(cell, lines);
  }
}

function waitForTable(lines: CellLines, table: HTMLTableElement): void {
  const firstHidden = firstHiddenRow(table);
  const source = table.tBodies[0];
  let sourceIndex = 0;
  let queued = false;
  for (const row of table.rows) {
    const inSource = row.parentElement === source;
    const isHidden = inSource && sourceIndex >= firstHidden;
    if (inSource) sourceIndex++;
    for (const cell of row.cells) {
      if (!isHidden && !reads(lines, cell)) continue;
      queueCell(lines, cell, isHidden);
      queued = true;
    }
  }
  if (!queued) return;
  if (
    firstHidden < Infinity ||
    (source?.hasAttribute(marks.content) && sourceIndex > TABLE_PAGE_SIZE + 1)
  ) {
    paged.add(table);
  }
  if (paged.has(table)) columnHints.add(table);
  if (!lines.tables.has(table)) {
    lines.tables.add(table);
    readerOf.set(table, lines);
    sizes?.observe(table);
  }
  wholes.add(table);
}

function waitForCell(lines: CellLines, cell: HTMLTableCellElement): void {
  const table = cell.closest("table");
  if (table === null || !lines.root.contains(table) || !reads(lines, cell)) return;
  if (!lines.tables.has(table)) {
    waitForTable(lines, table);
    return;
  }
  const row = cell.closest<HTMLTableRowElement>("tr");
  const isHidden =
    row !== null &&
    row.sectionRowIndex >= firstHiddenRow(table) &&
    row.parentElement?.hasAttribute(marks.content) === true;
  queueCell(lines, cell, isHidden);
  if (paged.has(table)) columnHints.add(table);
}

function inBox(node: Node): boolean {
  const element = node instanceof Element ? node : node.parentElement;
  return element?.closest(`.${CELL_LINE_CLASS}`) != null;
}

function changed(lines: CellLines, records: readonly MutationRecord[]): void {
  if (!lines.live) return;
  for (const record of records) {
    if (inBox(record.target)) continue;
    if (
      record.type === "childList" &&
      [...record.addedNodes, ...record.removedNodes].every((node) => made.has(node))
    ) {
      continue;
    }
    const element = record.target instanceof Element ? record.target : record.target.parentElement;
    if (element?.closest(`[${marks.headerControls}], [${marks.colgroup}]`)) continue;
    const cell = element?.closest<HTMLTableCellElement>("td, th");
    if (cell != null && lines.root.contains(cell)) {
      waitForCell(lines, cell);
    } else {
      const table = element?.closest("table");
      if (table != null && lines.root.contains(table)) waitForTable(lines, table);
    }
    for (const node of record.addedNodes) {
      if (!(node instanceof Element)) continue;
      if (node instanceof HTMLTableElement) waitForTable(lines, node);
      for (const table of node.querySelectorAll("table")) waitForTable(lines, table);
    }
    for (const node of record.removedNodes) {
      if (node instanceof Element && !made.has(node)) forgetRemoved(lines, node);
    }
  }
  schedule();
}

function forgetRemoved(lines: CellLines, removed: Element): void {
  for (const table of [...lines.tables]) {
    if (!removed.contains(table) || lines.root.contains(table)) continue;
    wholes.delete(table);
    for (const cell of waiting.keys()) {
      if (table.contains(cell)) waiting.delete(cell);
    }
    for (const cell of deferred.keys()) {
      if (table.contains(cell)) deferred.delete(cell);
    }
    forget(lines, table);
  }
}

function resized(entries: readonly ResizeObserverEntry[]): void {
  for (const { target } of entries) {
    const lines = readerOf.get(target);
    if (lines === undefined || !lines.live || !(target instanceof HTMLTableElement)) continue;
    if (!target.isConnected) {
      waitForPage(lines, target);
    } else if (lines.pending.has(target) || lines.fonts.get(target) !== fontOf(target)) {
      waitForTable(lines, target);
    }
  }
  schedule();
}

function fontsLoaded(): void {
  for (const lines of roots) {
    for (const table of lines.tables) waitForTable(lines, table);
  }
  schedule();
}

function forget(lines: CellLines, table: HTMLTableElement): void {
  sizes?.unobserve(table);
  readerOf.delete(table);
  lines.tables.delete(table);
  columnHints.delete(table);
}

function waitForPage(lines: CellLines, table: HTMLTableElement): void {
  if (lines.root.contains(table)) lines.pending.add(table);
  else forget(lines, table);
}

interface CellRead {
  readonly cell: HTMLTableCellElement;
  readonly source: HTMLTableElement | undefined;
  readonly temporary: boolean;
  readonly box: HTMLElement;
  readonly copies: readonly HTMLElement[];
}

function measureOutsideTable(table: HTMLTableElement): HTMLTableRowElement {
  const doc = table.ownerDocument;
  const holder = doc.createElement("div");
  holder.className = "proof-cell-line-measurement";
  holder.setAttribute("aria-hidden", "true");
  holder.contentEditable = "false";
  const sample = doc.createElement("table");
  const body = doc.createElement("tbody");
  const row = doc.createElement("tr");
  body.append(row);
  sample.append(body);
  holder.append(sample);
  made.add(holder);
  table.after(holder);
  return row;
}

function setColumnHint(cell: HTMLTableCellElement, width: number): void {
  cell.toggleAttribute(COLUMN_LINE_ATTR, width > 0);
  const length = width > 0 ? `${width}px` : "";
  if (cell.style.getPropertyValue(COLUMN_LINE) !== length) {
    cell.style.setProperty(COLUMN_LINE, length);
  }
}

function setCellLine(cell: HTMLTableCellElement, length: string): void {
  if (cell.style.getPropertyValue(CELL_LINE) !== length) {
    cell.style.setProperty(CELL_LINE, length);
  }
}

export function carryColumnHints(previous: HTMLTableElement, table: HTMLTableElement): void {
  const hints = completedColumnHints.get(previous);
  const cells = table.rows[0]?.cells;
  if (hints === undefined || cells?.length !== hints.length || completedColumnHints.has(table))
    return;
  for (const [column, { body, header }] of hints.entries()) {
    const cell = cells[column];
    setColumnHint(cell, body);
    if (header !== undefined) setCellLine(cell, `${header}px`);
  }
  completedColumnHints.set(table, hints);
  heldColumnHints.add(table);
}

export function releaseColumnHints(table: HTMLTableElement): void {
  if (heldColumnHints.delete(table) && columnHints.has(table)) schedule();
}

function writeColumnHints(table: HTMLTableElement): void {
  const source = table.tBodies[0];
  const header = table.rows[0];
  if (source === undefined || header === undefined) return;
  const widest = Array.from(header.cells, () => 0);
  for (const row of table.rows) {
    if (row === header || row.parentElement !== source) continue;
    for (const [column, cell] of Array.from(row.cells).entries()) {
      widest[column] = Math.max(widest[column] ?? 0, widths.get(cell) ?? 0);
    }
  }
  for (const [column, cell] of Array.from(header.cells).entries()) {
    setColumnHint(cell, widest[column] ?? 0);
  }
  if (readerOf.get(table)?.host === "body") {
    completedColumnHints.set(
      table,
      Array.from(header.cells, (cell, column) => ({
        body: widest[column] ?? 0,
        header: widths.get(cell),
      }))
    );
  }
}

function readWaitingCells(): void {
  frame = undefined;
  const cells = waiting;
  const tables = wholes;
  waiting = new Map();
  wholes = new Set();
  const readDeferred = deferred.size > 0 && !canRead(cells);
  if (readDeferred) {
    let count = 0;
    for (const [cell, lines] of deferred) {
      if (lines.composing) continue;
      deferred.delete(cell);
      cells.set(cell, lines);
      if (++count >= HIDDEN_CELLS_PER_FRAME) break;
    }
  }
  const samples = new Map<HTMLTableElement, HTMLTableRowElement>();
  const placed: CellRead[] = [];
  for (const [cell, lines] of cells) {
    if (!lines.live || !cell.isConnected) continue;
    if (lines.composing) {
      waiting.set(cell, lines);
      continue;
    }
    const content = cellContent(cell);
    const editor = lines.host === "editor" ? editorBox(content) : undefined;
    if (editor === undefined && !reads(lines, cell)) continue;
    const box = editor ?? cellLineBox(cell.ownerDocument);
    const copies: HTMLElement[] = [];
    for (const block of content.children) {
      if (block.classList.contains(CELL_LINE_CLASS)) continue;
      const copy = block.cloneNode(true) as HTMLElement;
      copy.classList.add(COPY_CLASS);
      copies.push(copy);
    }
    const table = readDeferred ? (cell.closest("table") ?? undefined) : undefined;
    if (table === undefined) {
      box.append(...copies);
      if (editor === undefined) {
        made.add(box);
        cell.append(box);
      }
    } else {
      let row = samples.get(table);
      if (row === undefined) {
        row = measureOutsideTable(table);
        samples.set(table, row);
      }
      const sample = cellLineBox(cell.ownerDocument);
      sample.append(...copies);
      const sampleCell = cell.ownerDocument.createElement("td");
      sampleCell.append(sample);
      row.append(sampleCell);
    }
    placed.push({ box, cell, copies, source: table, temporary: editor === undefined });
  }
  const drawnSources = new Map(
    [...samples.keys()].map((table) => [table, table.getBoundingClientRect().width > 0])
  );
  const read = placed.map((placing) => {
    const widths = placing.copies.map(
      (copy) => Number.parseFloat(getComputedStyle(copy).width) || 0
    );
    const drawn =
      placing.source === undefined
        ? placing.cell.getBoundingClientRect().width > 0
        : drawnSources.get(placing.source) === true;
    return { ...placing, drawn, width: Math.max(0, ...widths) };
  });
  for (const row of samples.values()) row.closest(".proof-cell-line-measurement")?.remove();
  const undrawn = new Set<HTMLTableElement>();
  for (const { box, cell, copies, drawn, source, temporary, width } of read) {
    for (const copy of copies) copy.remove();
    if (temporary) box.remove();
    if (!drawn) {
      const table = cell.closest("table");
      if (table !== null) undrawn.add(table);
      continue;
    }
    const rounded = Math.ceil(width * 64) / 64;
    widths.set(cell, rounded);
    const header = source?.rows[0]?.cells[cell.cellIndex];
    if (header !== undefined) {
      const hinted = Number.parseFloat(header.style.getPropertyValue(COLUMN_LINE)) || 0;
      if (rounded > hinted) setColumnHint(header, rounded);
    }
    const length = `${rounded}px`;
    if (temporary) {
      setCellLine(cell, length);
    } else {
      const line = box.firstElementChild;
      if (line !== null && line.getAttribute("width") !== length) {
        line.setAttribute("width", length);
      }
    }
  }
  for (const table of undrawn) readerOf.get(table)?.pending.add(table);
  for (const table of tables) {
    const lines = readerOf.get(table);
    if (lines === undefined || !lines.live || undrawn.has(table)) continue;
    if (lines.composing) {
      wholes.add(table);
      continue;
    }
    if (!table.isConnected) {
      waitForPage(lines, table);
      continue;
    }
    lines.pending.delete(table);
    lines.fonts.set(table, fontOf(table));
  }
  if (deferred.size === 0) {
    for (const table of columnHints) {
      const lines = readerOf.get(table);
      if (lines?.composing || lines?.pending.has(table) || heldColumnHints.has(table)) continue;
      writeColumnHints(table);
      columnHints.delete(table);
    }
  }
  if (canRead(deferred)) schedule();
}

export function drawCellLineWidths(root: HTMLElement, host: CellLineHost = "body"): () => void {
  if (typeof requestAnimationFrame !== "function" || typeof MutationObserver !== "function") {
    return () => {};
  }
  const lines: CellLines = {
    composing: false,
    fonts: new WeakMap(),
    host,
    live: true,
    pending: new WeakSet(),
    root,
    tables: new Set(),
  };
  const compose = (event: Event): void => {
    lines.composing = event.type === "compositionstart";
    if (!lines.composing) schedule();
  };
  if (host === "editor") {
    root.addEventListener("compositionstart", compose);
    root.addEventListener("compositionend", compose);
  }
  if (roots.size === 0) {
    if (typeof ResizeObserver === "function") sizes = new ResizeObserver(resized);
    document.fonts?.addEventListener("loadingdone", fontsLoaded);
  }
  roots.add(lines);
  const observer = new MutationObserver((records) => changed(lines, records));
  observer.observe(root, { characterData: true, childList: true, subtree: true });
  for (const table of root.querySelectorAll("table")) waitForTable(lines, table);
  schedule();
  return () => {
    if (!lines.live) return;
    lines.live = false;
    observer.disconnect();
    root.removeEventListener("compositionstart", compose);
    root.removeEventListener("compositionend", compose);
    for (const [cell, reader] of waiting) {
      if (reader === lines) waiting.delete(cell);
    }
    for (const [cell, reader] of deferred) {
      if (reader === lines) deferred.delete(cell);
    }
    for (const table of [...lines.tables]) {
      wholes.delete(table);
      forget(lines, table);
    }
    roots.delete(lines);
    if (roots.size > 0) return;
    sizes?.disconnect();
    sizes = undefined;
    document.fonts?.removeEventListener("loadingdone", fontsLoaded);
    if (frame !== undefined) cancelAnimationFrame(frame);
    frame = undefined;
    waiting = new Map();
    deferred = new Map();
    wholes = new Set();
  };
}
