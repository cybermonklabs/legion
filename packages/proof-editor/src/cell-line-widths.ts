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
 * width as a length, the custom property `--proof-cell-line`, which the page's rules cap: on the
 * cell itself in a body the page paints (`"body"`), and on a hidden, empty box at the end of each
 * cell in the editor (`"editor"`, drawn by `./cell-line-widths-plugin.ts`), since a host writes
 * nothing into the editor's own DOM.
 *
 * The width is read from a copy of the cell's blocks, put inside the cell's box and drawn at
 * `width: max-content`, so the copy takes every rule the words take - a header's weight, a code
 * span's face, a reference's title and its own cap - and it is taken out again in the same frame,
 * before the page draws: no copy stays in the page, its text, a document or a clipboard. A cell
 * is read again when what it draws changes, when a face loads, and when its table changes size
 * with a font of its own or is drawn for the first time, never on a selection or a scroll. Every
 * read waits for the next animation frame, which comes before that frame's paint, and reads all
 * the cells waiting on the page with one layout. While the reader composes text in the editor,
 * its cells wait for the composition's end: nothing is put in the editor's DOM meanwhile.
 */

/** The custom property that holds a cell's one-line width, in pixels. */
const CELL_LINE = "--proof-cell-line";

/** The class of the box a cell's copies are read in, which in the editor also holds the width. */
export const CELL_LINE_CLASS = "proof-cell-line";

/** The box a cell's copies are read in: no height, hidden, out of reach of a press or a
 *  selection, and the containing block of the copies, so a copy widens no scroll box while it
 *  is read. */
const BOX_STYLE: Readonly<Record<string, string>> = {
  "-webkit-user-select": "none",
  display: "block",
  height: "0",
  overflow: "hidden",
  "pointer-events": "none",
  position: "relative",
  "user-select": "none",
  visibility: "hidden",
};

/** A copy of one of a cell's blocks: its words on one line, whatever the cell's width. */
const COPY_STYLE: Readonly<Record<string, string>> = {
  left: "0",
  margin: "0",
  "max-width": "none",
  "min-width": "0",
  position: "absolute",
  top: "0",
  width: "max-content",
};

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

/** The hidden box a cell's copies are read in: the editor draws one at the end of each cell, and
 *  a body's cell gets one for the read alone. */
export function cellLineBox(document: Document): HTMLElement {
  const box = document.createElement("span");
  box.className = CELL_LINE_CLASS;
  box.setAttribute("aria-hidden", "true");
  for (const [name, value] of Object.entries(BOX_STYLE)) {
    box.style.setProperty(name, value, "important");
  }
  return box;
}

/** The editor's box at the end of `cell`, where it drew one. */
function editorBox(cell: HTMLTableCellElement): HTMLElement | undefined {
  const last = cell.lastElementChild;
  return last instanceof HTMLElement && last.classList.contains(CELL_LINE_CLASS) ? last : undefined;
}

/** Whether `lines` reads `cell`: a body reads each cell under it, the editor each cell it drew a
 *  box in, and so no cell of a body drawn inside the editor. */
function reads(lines: CellLines, cell: HTMLTableCellElement): boolean {
  return lines.host === "body" || editorBox(cell) !== undefined;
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
 *  or changed its rows. */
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
  }
  schedule();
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
  readonly lines: CellLines;
  readonly box: HTMLElement;
  readonly copies: readonly HTMLElement[];
}

/** Reads every waiting cell: which have a box, then each one's copies, in one layout, then
 *  takes the copies out and writes each width that changed. */
function readWaitingCells(): void {
  frame = undefined;
  const cells = waiting;
  const tables = wholes;
  waiting = new Map();
  wholes = new Set();
  const undrawn = new Set<HTMLTableElement>();
  const drawn: [HTMLTableCellElement, CellLines][] = [];
  for (const [cell, lines] of cells) {
    if (!lines.live || !cell.isConnected) continue;
    if (lines.composing) {
      waiting.set(cell, lines);
      continue;
    }
    // A cell with no box is hidden or skipped: nothing is put in it, and its table is read
    // again once it is drawn.
    if (cell.getBoundingClientRect().width === 0) {
      const table = cell.closest("table");
      if (table !== null) undrawn.add(table);
    } else {
      drawn.push([cell, lines]);
    }
  }
  const placed: CellRead[] = [];
  for (const [cell, lines] of drawn) {
    const box = lines.host === "body" ? cellLineBox(cell.ownerDocument) : editorBox(cell);
    if (box === undefined) continue;
    const copies: HTMLElement[] = [];
    for (const block of cell.children) {
      if (block === box || block.classList.contains(CELL_LINE_CLASS)) continue;
      const copy = block.cloneNode(true) as HTMLElement;
      for (const [name, value] of Object.entries(COPY_STYLE)) {
        copy.style.setProperty(name, value, "important");
      }
      copies.push(copy);
    }
    box.append(...copies);
    if (lines.host === "body") {
      made.add(box);
      cell.append(box);
    }
    placed.push({ box, cell, copies, lines });
  }
  // Every copy on the page is read in one layout, before any is taken out.
  const read = placed.map((placing) => {
    const widths = placing.copies.map((copy) => copy.getBoundingClientRect().width);
    return { ...placing, width: Math.max(0, ...widths) };
  });
  for (const { box, cell, copies, lines, width } of read) {
    for (const copy of copies) copy.remove();
    if (lines.host === "body") box.remove();
    // Up to the layout's own 1/64 px, never under it: a column at a cell's width fits its line.
    const length = `${Math.ceil(width * 64) / 64}px`;
    const holder = lines.host === "body" ? cell : box;
    if (holder.style.getPropertyValue(CELL_LINE) !== length) {
      holder.style.setProperty(CELL_LINE, length);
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
 * for the page's table rules, and answers the call that stops. A body (`"body"`, the default)
 * that holds no table when it is drawn is a no-op: a body that gains one is drawn again. The
 * editor (`"editor"`) is watched from its first draw, since a table can be typed into it.
 */
export function drawCellLineWidths(root: HTMLElement, host: CellLineHost = "body"): () => void {
  if (
    typeof requestAnimationFrame !== "function" ||
    typeof MutationObserver !== "function" ||
    (host === "body" && root.querySelector("table") === null)
  ) {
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
    for (const table of [...lines.tables]) forget(lines, table);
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
