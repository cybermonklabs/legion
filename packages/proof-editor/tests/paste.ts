import { type Node as ProseMirrorNode, type ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection, cellAround } from "@milkdown/kit/prose/tables";
import { dropPoint } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as proseView from "@milkdown/kit/prose/view";
import * as Y from "yjs";

/** prosemirror-view's own clipboard parser. It is marked `@internal`, so the type re-export
 *  `@milkdown/kit/prose/view` builds omits it, while the runtime export is there: prosemirror-view
 *  defines `__parseFromClipboard` as its `parseFromClipboard` and names it in the module's export
 *  list. The cast names the signature `doPaste` calls it with,
 *  `parseFromClipboard(view, text, html, preferPlain, view.state.selection.$from)`. */
const parseFromClipboard = (
  proseView as unknown as {
    __parseFromClipboard: (
      view: EditorView,
      text: string,
      html: string | null,
      plainText: boolean,
      context: ResolvedPos
    ) => Slice | null;
  }
).__parseFromClipboard;

/** A clipboard holding both of the types a browser copy writes. Either may be empty: a paste from
 *  a plain-text editor carries no `text/html`, and one from a spreadsheet carries both. */
export interface Clipboard {
  html?: string;
  text?: string;
}

/** The clipboard event a paste delivers. A clipboard without `text/html` is what a plain-text
 *  paste carries, so the markdown is parsed. */
function clipboardEvent({ html = "", text = "" }: Clipboard): ClipboardEvent {
  return {
    clipboardData: {
      getData: (type: string) => (type === "text/html" ? html : type === "text/plain" ? text : ""),
    },
  } as unknown as ClipboardEvent;
}

/**
 * What a browser paste reaches: `view.someProp("handlePaste", ...)` is what prosemirror-view's
 * `doPaste` calls, and happy-dom does not deliver a synthetic paste event to ProseMirror's own
 * listener, so this calls it directly, exercising the real clipboard plugin's `handlePaste`
 * unmodified (see clipboard-paste-recovery.test.ts). A paste whose DOM round trip reaches an
 * `instanceof HTMLElement` check needs `withHTMLElementGlobal` around it.
 */
export function pastePlainText(view: EditorView, text: string): void {
  view.someProp("handlePaste", (handlePaste) =>
    handlePaste(view, clipboardEvent({ text }), undefined as never)
  );
}

/**
 * A whole browser paste, with its slice: `doPaste` parses the clipboard into a slice before it
 * offers it to `handlePaste` (prosemirror-view 1.42.3, `doPaste`:
 * `parseFromClipboard(view, text, html, preferPlain, view.state.selection.$from)`, then
 * `handlePaste(view, event, slice || Slice.empty)`), and this builds the same slice through the
 * module's own exported `__parseFromClipboard`.
 *
 * `pastePlainText` passes no slice at all, which is enough for a paste the editor parses out of
 * `text/plain` and nothing else. The paste handlers are `clipboardPastePlugin`
 * (src/clipboard-paste.ts) and, after it, Milkdown's unpatched clipboard plugin, and every other
 * case needs the slice: the first reads it for the cells a copy of a table carries
 * (`htmlLineCells(slice, schema)`, `__pastedCells(slice)`), and a plain-text paste onto selected
 * cells reaches `__pastedCells(slice)` too.
 */
export function pasteClipboard(view: EditorView, clipboard: Clipboard): void {
  const text = clipboard.text ?? "";
  const html = clipboard.html ?? "";
  const event = clipboardEvent(clipboard);
  const slice =
    parseFromClipboard(view, text, html === "" ? null : html, false, view.state.selection.$from) ??
    Slice.empty;
  view.someProp("handlePaste", (handlePaste) => handlePaste(view, event, slice));
}

/**
 * What a browser paste of `html` (with `text` as its plain-text flavour) does, as
 * prosemirror-view's `doPaste` does it: the view parses the HTML with the schema's DOM parser,
 * offers the slice to every `handlePaste` (the clipboard plugin's takes it), and inserts the slice
 * itself when none does. `pasteClipboard` stops at the offer; a schema that refuses a pasted node
 * is seen only once the view inserts what no handler took.
 */
export function pasteHtml(view: EditorView, html: string, text = ""): void {
  const event = clipboardEvent({ html, text });
  const slice = parseFromClipboard(view, text, html, false, view.state.selection.$from);
  if (
    view.someProp("handlePaste", (handlePaste) => handlePaste(view, event, slice ?? Slice.empty))
  ) {
    return;
  }
  if (slice) view.dispatch(view.state.tr.replaceSelection(slice));
}

/** `@milkdown/preset-gfm`'s `table_header_row.parseDOM` and `@milkdown/preset-commonmark`'s
 *  heading `parseDOM` check `dom instanceof HTMLElement` at runtime (a plain paste's DOM
 *  round-trip parses a table's or a heading's own serialized DOM back into a slice), and
 *  prosemirror-view's `readHTML` walks `document.styleSheets` for `CSSStyleRule`s when it reads a
 *  spreadsheet's clipboard HTML - while `withDomWindow` exposes only `document` and `window` from
 *  happy-dom's window onto `globalThis`. So such a paste throws `HTMLElement is not defined`, or
 *  `CSSStyleRule is not defined`, without the name it needs installed here. Scoped to the one call
 *  that needs it, restored after, the same save/restore shape `withDomWindow` itself uses. */
export function withDomGlobals<T>(names: readonly string[], run: () => T): T {
  const restore = installDomGlobals(names);
  try {
    return run();
  } finally {
    restore();
  }
}

/** Installs `names` from the window onto `globalThis`, answering what puts back exactly what was
 *  there before. */
function installDomGlobals(names: readonly string[]): () => void {
  const scope = globalThis as unknown as Record<string, unknown> & {
    window: Record<string, unknown>;
  };
  const previous = names.map((name) => [name, name in scope, scope[name]] as const);
  for (const name of names) scope[name] = scope.window[name];
  return () => {
    for (const [name, had, value] of previous) {
      if (had) scope[name] = value;
      else delete scope[name];
    }
  };
}

/** The names a copy and a paste of a table reach (`withDomGlobals`): `HTMLElement` for the DOM
 *  round trip of a table or a heading, and `CSSStyleRule` for prosemirror-view's walk of
 *  `document.styleSheets` as it reads clipboard HTML, a spreadsheet's included. */
export const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

export function withHTMLElementGlobal<T>(run: () => T): T {
  return withDomGlobals(["HTMLElement"], run);
}

/** `withHTMLElementGlobal` for a paste whose parse comes in a later task - a paste put off past a
 *  composition, or one captured through a hidden element - which keeps `HTMLElement` installed
 *  until the promise `run` answers settles. */
export async function withHTMLElementGlobalUntil<T>(run: () => Promise<T>): Promise<T> {
  const restore = installDomGlobals(["HTMLElement"]);
  try {
    return await run();
  } finally {
    restore();
  }
}

/** A paste event of the happy-dom window whose clipboard holds `clipboard`'s formats, each where
 *  it has one. */
export function clipboardPasteEvent({ html, text }: Clipboard): ClipboardEvent {
  const clipboardData = new window.DataTransfer();
  if (html !== undefined && html !== "") clipboardData.setData("text/html", html);
  if (text !== undefined) clipboardData.setData("text/plain", text);
  return new window.ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData });
}

/**
 * A reader's paste of `clipboard`, as the paste event reaches the editor: dispatched through
 * `view.dispatchEvent`, so the plugins' `handleDOMEvents.paste` and then prosemirror-view's own
 * paste run, which parses the clipboard, offers the slice to every `handlePaste`, and dispatches
 * it with `uiEvent` `paste` where none takes it. happy-dom delivers no synthetic paste to
 * ProseMirror's own listener, so the event goes through the view.
 */
export function pasteEvent(view: EditorView, clipboard: Clipboard): ClipboardEvent {
  const event = clipboardPasteEvent(clipboard);
  view.dispatchEvent(event);
  return event;
}

/**
 * A paste of `clipboard`'s two formats that prefers its plain text, as Shift+Ctrl+V pastes once
 * the row has set `view.input.shiftKey`: the event is offered to the `handleDOMEvents.paste`
 * props first, as prosemirror-view's listener offers it, and where none takes it the slice is
 * built as `doPaste` builds it with the preference set and offered to the `handlePaste` props,
 * then inserted where none takes it.
 */
export function pastePreferringText(view: EditorView, clipboard: Clipboard): void {
  const event = clipboardPasteEvent(clipboard);
  const taken = view.someProp("handleDOMEvents", (handlers) => {
    const paste = handlers.paste;
    return paste ? paste(view, event) || event.defaultPrevented : false;
  });
  if (taken) return;
  const text = clipboard.text ?? "";
  const html = clipboard.html ?? "";
  const slice = parseFromClipboard(
    view,
    text,
    html === "" ? null : html,
    true,
    view.state.selection.$from
  );
  if (view.someProp("handlePaste", (handlePaste) => handlePaste(view, event, slice ?? Slice.empty)))
    return;
  if (slice) {
    view.dispatch(
      view.state.tr.replaceSelection(slice).setMeta("paste", true).setMeta("uiEvent", "paste")
    );
  }
}

/** How many pointers `pointerBelow` has given, so no two drops in one view share a point. */
let pointers = 0;

/**
 * A pointer just below the block that starts at `pos`, over a layout of `view`'s blocks that
 * happy-dom does not make: the editor's drop indicator (`prosemirror-drop-indicator`, which
 * `@milkdown/plugin-cursor` installs) takes every drop at the block edge nearest the pointer, by
 * each block's `getBoundingClientRect`. Each block, nested ones included, gets a row of its own in
 * document order, every top and bottom on a line of its own, so the nearest edge to the pointer
 * is the end of that block. The indicator keeps its last answer for the same point, so each
 * pointer is a column of its own.
 */
export function pointerBelow(view: EditorView, pos: number): { clientX: number; clientY: number } {
  let row = 0;
  let below: number | undefined;
  const rectAt = (top: number, height: number, x: number) => ({
    bottom: top + height,
    height,
    left: x,
    right: x,
    toJSON: () => ({}),
    top,
    width: 0,
    x,
    y: top,
  });
  view.state.doc.descendants((node, at) => {
    if (!node.isBlock) return false;
    const rect = rectAt(100 + row * 20, 10, 0);
    row += 1;
    const dom = view.nodeDOM(at);
    if (dom)
      Object.defineProperty(dom, "getBoundingClientRect", {
        configurable: true,
        value: () => rect,
      });
    if (at === pos) below = rect.bottom;
    return !node.isTextblock;
  });
  if (below === undefined) throw new Error(`no block starts at ${pos}`);
  pointers += 1;
  const editor = rectAt(0, 100 + row * 20, pointers);
  Object.defineProperty(view.dom, "getBoundingClientRect", {
    configurable: true,
    value: () => editor,
  });
  return { clientX: pointers, clientY: below };
}

/**
 * A drag of the editor's selection, replayed as prosemirror-view's own `dragstart` and
 * `handleDrop` run it, since happy-dom delivers no drag event to ProseMirror's listeners:
 * `view.dragging` holds the selection's slice and whether the drag moves it, from the drag's
 * start; `during`, where given, runs then, as a change that lands while the reader drags; then the
 * slice goes through the view's `transformPasted` props and is offered to its `handleDrop` props.
 * The drop's pointer is just below the block that starts at `landing().after` (`pointerBelow`),
 * where the editor's drop indicator puts the slice, at that block's end; the view's `posAtCoords`
 * answers `landing().pointer`, the text under the pointer, or else that block's end. Where no
 * prop takes the drop, the transaction prosemirror-view's own `handleDrop` builds - the moved
 * selection deleted, the slice put at the drop point - is dispatched with `uiEvent` `drop`.
 * `view.dragging` is cleared after, as the drop handler clears it.
 */
export function replayDrag(
  view: EditorView,
  move: boolean,
  landing: () => { after: number; pointer?: number },
  during?: () => void
): void {
  const dragged = view.state.selection.content();
  view.dragging = { slice: dragged, move };
  try {
    during?.();
    const { after, pointer } = landing();
    const block = view.state.doc.nodeAt(after);
    if (block === null) throw new Error(`no block starts at ${after}`);
    const to = pointer ?? after + block.nodeSize;
    const { clientX, clientY } = pointerBelow(view, after);
    view.posAtCoords = () => ({ inside: -1, pos: to });
    let slice = dragged;
    view.someProp("transformPasted", (transform) => {
      slice = transform(slice, view, false);
    });
    const event = new window.DragEvent("drop", { cancelable: true });
    Object.defineProperties(event, { clientX: { value: clientX }, clientY: { value: clientY } });
    if (view.someProp("handleDrop", (handleDrop) => handleDrop(view, event, slice, move))) return;
    const insertAt = dropPoint(view.state.doc, to, slice) ?? to;
    const tr = view.state.tr;
    if (move) tr.deleteSelection();
    const pos = tr.mapping.map(insertAt);
    const single = slice.openStart === 0 && slice.openEnd === 0 && slice.content.childCount === 1;
    if (single && slice.content.firstChild) tr.replaceRangeWith(pos, pos, slice.content.firstChild);
    else tr.replaceRange(pos, pos, slice);
    view.dispatch(tr.setMeta("uiEvent", "drop"));
  } finally {
    view.dragging = null;
  }
}

/** The clipboard the editor's copy of its selection writes, through the view's own
 *  serialization, as prosemirror-view's copy handler writes it. */
export function serializedSelection(view: EditorView): Required<Clipboard> {
  const { dom, text } = view.serializeForClipboard(view.state.selection.content());
  return { html: dom.innerHTML, text };
}

/** A reader's cut of the editor's selection, as prosemirror-view's cut handler makes it: the
 *  selection serialized for the clipboard, then deleted by a transaction with `uiEvent` `cut`.
 *  Answers the clipboard it wrote. */
export function cutSelection(view: EditorView): Required<Clipboard> {
  const clipboard = serializedSelection(view);
  view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
  return clipboard;
}

/** Puts the caret at document position `pos`, which is what a reader's click does: a headless run
 *  has no mouse, and the clipboard plugin reads the selection to decide what a paste means. */
export function placeCaret(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

export function selectCells(view: EditorView, anchorCellPos: number, headCellPos: number): void {
  view.dispatch(
    view.state.tr.setSelection(
      CellSelection.create(view.state.doc, anchorCellPos, headCellPos) as unknown as never
    )
  );
}

/** Every cell of the first table of the document, in document order, as `{ pos, text }`: the
 *  position a `CellSelection` takes and the position its text starts at, so a test names a cell
 *  by what is in it rather than by a number it computed itself. */
export function cellPositions(view: EditorView): Array<{ pos: number; text: string }> {
  const cells: Array<{ pos: number; text: string }> = [];
  view.state.doc.descendants((node, pos) => {
    if (node.type.name === "table_cell" || node.type.name === "table_header") {
      cells.push({ pos, text: node.textContent });
      return false;
    }
    return true;
  });
  return cells;
}

/** Each cell of each table row of `doc`, in document order, as its type and text. */
export function tableRows(doc: ProseMirrorNode): string[][] {
  const rows: string[][] = [];
  doc.descendants((node) => {
    if (!node.type.name.endsWith("_row")) return true;
    rows.push(node.children.map((cell) => `${cell.type.name}:${cell.textContent}`));
    return false;
  });
  return rows;
}

/** Each table of `doc`, as the alignment each cell of each of its rows holds. */
export function cellAlignments(doc: ProseMirrorNode): unknown[][][] {
  const tables: unknown[][][] = [];
  doc.forEach((block) => {
    if (block.type.spec.tableRole !== "table") return;
    tables.push(
      block.children.map((tableRow) => tableRow.children.map((cell) => cell.attrs.alignment))
    );
  });
  return tables;
}

/** What `storedAlignments` reads for a cell whose element stores no `alignment`. */
export const NOT_STORED = "not stored";

/** The elements among `parent`'s children: a table's rows, or a row's cells. */
function elementsOf(parent: Y.XmlElement): Y.XmlElement[] {
  return parent.toArray().filter((child): child is Y.XmlElement => child instanceof Y.XmlElement);
}

/** Each table of the shared document, as the element of each cell of each of its rows. */
export function storedCells(ydoc: Y.Doc): Y.XmlElement[][][] {
  return ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .filter(
      (block): block is Y.XmlElement => block instanceof Y.XmlElement && block.nodeName === "table"
    )
    .map((table) => elementsOf(table).map(elementsOf));
}

/** Each table of the shared document, as the `alignment` each cell of each of its rows stores. */
export function storedAlignments(ydoc: Y.Doc): unknown[][][] {
  return storedCells(ydoc).map((rows) =>
    rows.map((cells) =>
      cells.map((cell) =>
        cell.hasAttribute("alignment") ? cell.getAttribute("alignment") : NOT_STORED
      )
    )
  );
}

/** A table row's cells, split on the `|`s that end a cell: one after an odd run of backslashes is
 *  the cell's own text (GFM), which is a case of tests/paste-matrix.test.ts in its own right. */
export function rowCells(row: string): string[] {
  const cells: string[] = [];
  let cell = "";
  let backslashes = 0;
  for (const character of row) {
    if (character === "|" && backslashes % 2 === 0) {
      cells.push(cell);
      cell = "";
    } else {
      cell += character;
    }
    backslashes = character === "\\" ? backslashes + 1 : 0;
  }
  cells.push(cell);
  return cells;
}

/** A line of a Markdown table: its indent, and its cells from the first `|` on. */
export const TABLE_ROW = /^(\s*)\|(.*\|)\s*$/;

const DELIMITER_CELL = /^\s*:?-+:?\s*$/;

/** Whether the row the `index`th line holds is a table's delimiter row: the row under the
 *  table's first row, every cell of it a delimiter. */
export function isDelimiterRow(
  lines: readonly string[],
  index: number,
  cells: readonly string[]
): boolean {
  return (
    index > 0 &&
    TABLE_ROW.test(lines[index - 1] ?? "") &&
    !TABLE_ROW.test(lines[index - 2] ?? "") &&
    cells.every((cell) => DELIMITER_CELL.test(cell))
  );
}

/** A delimiter cell without the padding its writer gave it: `:----------` and `:---` are the
 *  same column, aligned left. The colons stay, because they are the column's alignment. */
export function withoutDelimiterPadding(cell: string): string {
  const written = cell.trim();
  return `${written.startsWith(":") ? ":" : ""}---${written.endsWith(":") ? ":" : ""}`;
}

/** A column's alignment, as read off a delimiter row. `null` is a column aligned nowhere, which a
 *  writer spells `---` and a cell of the live editor holds as `"none"`. */
export type ColumnAlignment = "center" | "left" | "right" | null;

/** The column alignment a header cell's `alignment` gives: `null` for the live editor's `"none"`,
 *  which a writer spells `---`, and for no alignment at all; any other value as it is. */
export function columnAlignmentOf(alignment: unknown): ColumnAlignment {
  return alignment === "none" ? null : ((alignment as ColumnAlignment) ?? null);
}

/** The alignment a delimiter cell names: `---` none, `:---` left, `---:` right and `:---:`
 *  centre. The document service reads the same four, and a column goldmark reports as
 *  `AlignNone` has no alignment at all (`parseTableRow`,
 *  packages/envoy/internal/dispatch/pmdoc/parse.go), which its writer writes back as `---`
 *  (`tableAlignment`, render_table.go). */
function alignmentOf(cell: string): ColumnAlignment {
  const written = cell.trim();
  const left = written.startsWith(":");
  const right = written.endsWith(":");
  if (left && right) return "center";
  if (left) return "left";
  if (right) return "right";
  return null;
}

/** Each table of `markdown`, as the alignment its delimiter row gives each column. */
export function delimiterAlignments(markdown: string): ColumnAlignment[][] {
  const lines = markdown.split("\n");
  const tables: ColumnAlignment[][] = [];
  for (const [index, line] of lines.entries()) {
    const row = TABLE_ROW.exec(line);
    if (row === null) continue;
    const cells = rowCells(row[2] ?? "").slice(0, -1);
    if (isDelimiterRow(lines, index, cells)) tables.push(cells.map(alignmentOf));
  }
  return tables;
}

/** The position at the end of the one text node of `doc` that reads `text` whole. */
export function endOfText(doc: ProseMirrorNode, text: string): number {
  const ends: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isText && node.text === text) ends.push(pos + text.length);
    return true;
  });
  if (ends.length !== 1) {
    throw new Error(`the document holds ${ends.length} text nodes reading ${JSON.stringify(text)}`);
  }
  return ends[0];
}

/** The position of the cell that holds the text `text`. */
export function cellHolding(doc: ProseMirrorNode, text: string): number {
  const $cell = cellAround(doc.resolve(endOfText(doc, text)));
  if ($cell === null) throw new Error(`"${text}" stands in no cell`);
  return $cell.pos;
}

/** The clipboard a reader's copy of the editor's selection writes: a real `copy` event on the
 *  editor's own DOM, which prosemirror-view's copy handler answers by writing its clipboard
 *  serialization - for selected cells, the table HTML carrying `data-pm-slice` - into the event's
 *  `DataTransfer`. */
export function copySelection(view: EditorView): Required<Clipboard> {
  const clipboardData = new window.DataTransfer();
  withDomGlobals(DOM_GLOBALS, () =>
    view.dom.dispatchEvent(
      new window.ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData })
    )
  );
  return { html: clipboardData.getData("text/html"), text: clipboardData.getData("text/plain") };
}

/** Dispatches a drag event of `type` carrying `dataTransfer` to `view`'s own handlers, with the
 *  pointer `clientY` pixels down. happy-dom lays nothing out, so the view's `posAtCoords`, which
 *  the handlers and the editor's own drop guards read the pointer's position with, answers `at`
 *  from now on; and happy-dom's `DragEvent` carries neither a drag's payload nor its coordinates,
 *  which are set on the event. */
export function drag(
  view: EditorView,
  type: "dragstart" | "drop",
  dataTransfer: DataTransfer,
  at: { inside: number; pos: number },
  clientY = 0
): DragEvent {
  view.posAtCoords = () => ({ ...at });
  const event = new window.DragEvent(type, { cancelable: true });
  Object.defineProperties(event, {
    clientX: { value: 0 },
    clientY: { value: clientY },
    dataTransfer: { value: dataTransfer },
  });
  view.dispatchEvent(event);
  return event;
}
