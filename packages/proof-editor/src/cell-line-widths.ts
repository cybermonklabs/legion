/**
 * A table cell's one-line width: the width its words take on one line, read off the cell as the
 * page draws it. The page's table rules (Dispatch's `web/src/styles.css`) make it its column's
 * narrowest width, up to 24em: a column is never narrower than the widest one-line width of its
 * cells up to that cap, is as wide as its widest one-line width where the frame has room, and a
 * column whose words wrap takes the room above the narrowest widths. Automatic table layout does
 * the rest once each column's narrowest width is that one, so the only length it needs from here
 * is each cell's one-line width.
 *
 * CSS has no width that is "the one-line width, up to 24em" and leaves the column free to grow
 * past it in Chromium, WebKit and Firefox alike: a box at `width: max-content; max-width: 24em`
 * gives the column that narrowest width, and caps it there too. So each cell carries its one-line
 * width as a length, which the page's rules cap. In a body the page paints (`"body"`) it is the
 * custom property `--proof-cell-line` on the cell itself. In the editor's authored cells it is the
 * `width` attribute of an empty `<svg>` in a hidden box at the end of each cell, drawn by
 * `./cell-line-widths-plugin.ts`: authored editor nodes carry no style attributes, which a browser
 * extension that recolours pages rewrites. Projected rows have no editor widgets and lie outside
 * its editable content, so their cells use the body's custom property even under an editor's
 * watch.
 *
 * The width is read from a copy of the cell's blocks, put inside a hidden box in the cell and
 * drawn at `width: max-content`, so the copy takes every rule the words take - a header's weight,
 * a code span's face, a reference's title and its own cap - and it is taken out again in the
 * same frame, before the page draws: no copy stays in the page, its text, a document or a
 * clipboard. The look of the box and of a copy is the page's (`.proof-cell-line`,
 * `.proof-cell-line-copy`), so neither carries a style attribute. A cell is read again when what
 * it draws changes, when a face loads, and when its table changes size with a font of its own or
 * is drawn for the first time, never on a selection or a scroll. Every read waits for the next
 * animation frame, which comes before that frame's paint, and reads every waiting cell and its
 * copies in one layout. While the reader composes text in the editor, its cells wait for the
 * composition's end: nothing is put in the editor's DOM meanwhile.
 */

import { SHARED_FRAME_MARKS } from "./table-frame-shared-marks";

/** The custom property a body's cell holds its one-line width in, in pixels. */
const CELL_LINE = "--proof-cell-line";

/** The class of the hidden box a cell's copies are read in, which the editor draws at the end of
 *  each of its cells. */
export const CELL_LINE_CLASS = "proof-cell-line";

/** The class of a copy of a cell's block while it is read. */
const COPY_CLASS = "proof-cell-line-copy";

const SVG_NAMESPACE = "http://www.w3.org/2000/svg";

/** Where cells keep their one-line widths: in the cell of a body, in the editor's box. */
type CellLineHost = "body" | "editor";

/** One root whose tables' cells keep their one-line widths. */
interface CellLines {
  readonly root: HTMLElement;
  readonly host: CellLineHost;
  live: boolean;
  /** Whether the reader is composing text in the editor, which holds its cells' reads. */
  composing: boolean;
  /** The tables of `root` read so far, each observed for its size. */
  readonly tables: Set<HTMLTableElement>;
  /** Tables holding a cell that had no box when it was read, read again once it has one. */
  readonly pending: WeakSet<HTMLTableElement>;
  /** The font each table was last read whole in: a change of it is read again. */
  readonly fonts: WeakMap<HTMLTableElement, string>;
}

/** Every root drawing cell widths now. */
const roots = new Set<CellLines>();
/** The root that reads each table. */
const readerOf = new WeakMap<Element, CellLines>();
/** The boxes made for a body's read, whose coming and going is no change of what a cell draws. */
const made = new WeakSet<Node>();
/** Cells waiting to be read, and tables waiting to be read whole. */
let waiting = new Map<HTMLTableCellElement, CellLines>();
let wholes = new Set<HTMLTableElement>();
let frame: number | undefined;
let sizes: ResizeObserver | undefined;

/** The hidden box a cell's copies are read in, which a body's cell gets for the read alone. */
function cellLineBox(document: Document): HTMLElement {
  const box = document.createElement("span");
  box.className = CELL_LINE_CLASS;
  box.setAttribute("aria-hidden", "true");
  return box;
}

/** The box the editor draws at the end of each cell: the hidden box, holding an empty `<svg>`
 *  whose `width` attribute is the cell's one-line width, none until the cell is read, and which
 *  the page's rules cap at 24em. A presentation attribute holds it, being no style attribute. */
export function editorCellLineBox(document: Document): HTMLElement {
  const box = cellLineBox(document);
  const line = document.createElementNS(SVG_NAMESPACE, "svg");
  line.setAttribute("width", "0");
  line.setAttribute("height", "0");
  box.append(line);
  return box;
}

/** A framed header's controls are not authored blocks and must never enter the width copies. */
function cellContent(cell: HTMLTableCellElement): Element {
  const text = cell.firstElementChild?.firstElementChild;
  return text?.hasAttribute(SHARED_FRAME_MARKS.headerText) ? text : cell;
}

/** The editor's box at the end of a cell's authored content, where it drew one. */
function editorBox(content: Element): HTMLElement | undefined {
  const last = content.lastElementChild;
  return last instanceof HTMLElement && last.classList.contains(CELL_LINE_CLASS) ? last : undefined;
}

/** Projected rows have no editor widgets; other undecorated cells inside an editor belong to
 *  bodies with their own watches and must not be measured as editable content. */
function reads(lines: CellLines, cell: HTMLTableCellElement): boolean {
  return (
    lines.host === "body" ||
    editorBox(cellContent(cell)) !== undefined ||
    cell.closest(`tbody[${SHARED_FRAME_MARKS.projected}]`) !== null
  );
}

/** What a table's words are drawn in, read where a change of it can change a one-line width
 *  with no change of what the cells hold: a face, a size a media query sets. */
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

/** Puts every cell of `table` that `lines` reads in the next read, and the table among those
 *  read whole. */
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

/** Whether `node` is in a cell's box: a copy being read, or the editor's box itself. */
function inBox(node: Node): boolean {
  const element = node instanceof Element ? node : node.parentElement;
  return element?.closest(`.${CELL_LINE_CLASS}`) != null;
}

/** Puts in the next read each cell whose drawing `records` changed, and each table that came
 *  or changed its rows, and stops reading each table they took out of the root. */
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

/** Stops reading each table of `lines` that `removed` is or holds and that has left the root; a
 *  table that only moved inside the root is read on. A table taken out while it has no size, as
 *  in a document kept drawn while hidden, gets no notice of its size, so `resized` never sees it
 *  go. */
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

/** A table that changed size is read again where it held a cell with no box, or where its font
 *  changed; a change of the frame alone changes no one-line width. */
function resized(entries: readonly ResizeObserverEntry[]): void {
  for (const { target } of entries) {
    const lines = readerOf.get(target);
    if (lines === undefined || !lines.live || !(target instanceof HTMLTableElement)) continue;
    if (!target.isConnected) {
      forget(lines, target);
    } else if (lines.pending.has(target) || lines.fonts.get(target) !== fontOf(target)) {
      waitForTable(lines, target);
    }
  }
  schedule();
}

/** A face that loaded can change every one-line width on the page. */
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

interface CellRead {
  readonly cell: HTMLTableCellElement;
  readonly host: CellLineHost;
  readonly box: HTMLElement;
  readonly copies: readonly HTMLElement[];
}

/** Reads every waiting cell: puts its copies in, reads every cell and copy in one layout, then
 *  takes the copies out and writes each width that changed. */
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
    if (
      editor === undefined &&
      lines.host === "editor" &&
      cell.closest(`tbody[${SHARED_FRAME_MARKS.projected}]`) === null
    ) {
      continue;
    }
    const host = editor === undefined ? "body" : "editor";
    const box = editor ?? cellLineBox(cell.ownerDocument);
    const copies: HTMLElement[] = [];
    for (const block of content.children) {
      if (block.classList.contains(CELL_LINE_CLASS)) continue;
      const copy = block.cloneNode(true) as HTMLElement;
      copy.classList.add(COPY_CLASS);
      copies.push(copy);
    }
    box.append(...copies);
    if (host === "body") {
      made.add(box);
      content.append(box);
    }
    placed.push({ box, cell, copies, host });
  }
  // One layout for every cell and copy on the page, read before any copy is taken out. A copy's
  // used width, not its box on screen, so a transform on an ancestor (an opening dialog's scale)
  // changes no width.
  const read = placed.map((placing) => {
    const widths = placing.copies.map(
      (copy) => Number.parseFloat(getComputedStyle(copy).width) || 0
    );
    const drawn = placing.cell.getBoundingClientRect().width > 0;
    return { ...placing, drawn, width: Math.max(0, ...widths) };
  });
  const undrawn = new Set<HTMLTableElement>();
  for (const { box, cell, copies, drawn, host, width } of read) {
    for (const copy of copies) copy.remove();
    if (host === "body") box.remove();
    // A cell with no box is hidden or skipped: nothing is written, and its table is read again
    // once it is drawn.
    if (!drawn) {
      const table = cell.closest("table");
      if (table !== null) undrawn.add(table);
      continue;
    }
    // Up to the layout's own 1/64 px, never under it: a column at a cell's width fits its line.
    const length = `${Math.ceil(width * 64) / 64}px`;
    if (host === "body") {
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
      forget(lines, table);
      continue;
    }
    lines.pending.delete(table);
    lines.fonts.set(table, fontOf(table));
  }
}

/**
 * Keeps the one-line width of each table cell under `root` on the page while `root` is drawn,
 * for the page's table rules, and answers the call that stops. Its observer reads each cell a
 * change of `root` reaches and each table it adds, so one call serves every paint of a body
 * (`"body"`, the default), and the editor (`"editor"`) from its first draw.
 */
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
  // A composition's end reads the cells that waited for it.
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
    // Nothing of this root waits for a read once it stops, whoever else still draws.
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
