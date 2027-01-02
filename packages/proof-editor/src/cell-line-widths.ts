const CELL_LINE = "--proof-cell-line";

export const CELL_LINE_CLASS = "proof-cell-line";

const COPY_CLASS = "proof-cell-line-copy";

const SVG_NAMESPACE = "http://www.w3.org/2000/svg";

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

const roots = new Set<CellLines>();
const readerOf = new WeakMap<Element, CellLines>();
const made = new WeakSet<Node>();
let waiting = new Map<HTMLTableCellElement, CellLines>();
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
  return (
    cell.querySelector(
      ":scope > [data-markdown-table-header] > [data-markdown-table-header-text]"
    ) ?? cell
  );
}

function editorBox(content: Element): HTMLElement | undefined {
  const last = content.lastElementChild;
  return last instanceof HTMLElement && last.classList.contains(CELL_LINE_CLASS) ? last : undefined;
}

function reads(lines: CellLines, cell: HTMLTableCellElement): boolean {
  return (
    lines.host === "body" ||
    cell.parentElement?.parentElement?.hasAttribute("data-markdown-table-projected") === true ||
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

function schedule(): void {
  if (frame !== undefined || (waiting.size === 0 && wholes.size === 0)) return;
  frame = requestAnimationFrame(readWaitingCells);
}

function waitForTable(lines: CellLines, table: HTMLTableElement): void {
  const cells = Array.from(table.rows, (row) => Array.from(row.cells))
    .flat()
    .filter((cell) => reads(lines, cell));
  if (cells.length === 0) return;
  if (!lines.tables.has(table)) {
    lines.tables.add(table);
    readerOf.set(table, lines);
    sizes?.observe(table);
  }
  wholes.add(table);
  for (const cell of cells) waiting.set(cell, lines);
}

function waitForCell(lines: CellLines, cell: HTMLTableCellElement): void {
  const table = cell.closest("table");
  if (table === null || !lines.root.contains(table) || !reads(lines, cell)) return;
  if (lines.tables.has(table)) waiting.set(cell, lines);
  else waitForTable(lines, table);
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
    if (element?.closest("[data-markdown-table-header-controls], [data-markdown-table-colgroup]"))
      continue;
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
}

function waitForPage(lines: CellLines, table: HTMLTableElement): void {
  if (lines.root.contains(table)) lines.pending.add(table);
  else forget(lines, table);
}

interface CellRead {
  readonly cell: HTMLTableCellElement;
  readonly temporary: boolean;
  readonly box: HTMLElement;
  readonly copies: readonly HTMLElement[];
}

function readWaitingCells(): void {
  frame = undefined;
  const cells = waiting;
  const tables = wholes;
  waiting = new Map();
  wholes = new Set();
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
    box.append(...copies);
    if (editor === undefined) {
      made.add(box);
      cell.append(box);
    }
    placed.push({ box, cell, copies, temporary: editor === undefined });
  }
  const read = placed.map((placing) => {
    const widths = placing.copies.map(
      (copy) => Number.parseFloat(getComputedStyle(copy).width) || 0
    );
    const drawn = placing.cell.getBoundingClientRect().width > 0;
    return { ...placing, drawn, width: Math.max(0, ...widths) };
  });
  const undrawn = new Set<HTMLTableElement>();
  for (const { box, cell, copies, drawn, temporary, width } of read) {
    for (const copy of copies) copy.remove();
    if (temporary) box.remove();
    if (!drawn) {
      const table = cell.closest("table");
      if (table !== null) undrawn.add(table);
      continue;
    }
    const length = `${Math.ceil(width * 64) / 64}px`;
    if (temporary) {
      if (cell.style.getPropertyValue(CELL_LINE) !== length) {
        cell.style.setProperty(CELL_LINE, length);
      }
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
    wholes = new Set();
  };
}
