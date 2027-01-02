import { until } from "@legion/test-fixtures/wait";
import { type Node as ProseMirrorNode, type ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection, cellAround } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as proseView from "@milkdown/kit/prose/view";
import * as Y from "yjs";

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

export interface Clipboard {
  html?: string;
  text?: string;
}

function clipboardEvent({ html = "", text = "" }: Clipboard): ClipboardEvent {
  return {
    clipboardData: {
      getData: (type: string) => (type === "text/html" ? html : type === "text/plain" ? text : ""),
    },
  } as unknown as ClipboardEvent;
}

export function pastePlainText(view: EditorView, text: string): void {
  view.someProp("handlePaste", (handlePaste) =>
    handlePaste(view, clipboardEvent({ text }), undefined as never)
  );
}

export function pasteClipboard(view: EditorView, clipboard: Clipboard): void {
  const text = clipboard.text ?? "";
  const html = clipboard.html ?? "";
  const event = clipboardEvent(clipboard);
  const slice =
    parseFromClipboard(view, text, html === "" ? null : html, false, view.state.selection.$from) ??
    Slice.empty;
  view.someProp("handlePaste", (handlePaste) => handlePaste(view, event, slice));
}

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

export function withDomGlobals<T>(names: readonly string[], run: () => T): T {
  const restore = installDomGlobals(names);
  try {
    return run();
  } finally {
    restore();
  }
}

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

export const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

export function withHTMLElementGlobal<T>(run: () => T): T {
  return withDomGlobals(["HTMLElement"], run);
}

export async function withHTMLElementGlobalUntil<T>(run: () => Promise<T>): Promise<T> {
  const restore = installDomGlobals(["HTMLElement"]);
  try {
    return await run();
  } finally {
    restore();
  }
}

export function clipboardPasteEvent(
  { html, text }: Clipboard,
  others: Readonly<Record<string, string>> = {}
): ClipboardEvent {
  const clipboardData = new window.DataTransfer();
  if (html !== undefined && html !== "") clipboardData.setData("text/html", html);
  if (text !== undefined) clipboardData.setData("text/plain", text);
  for (const [type, data] of Object.entries(others)) clipboardData.setData(type, data);
  return new window.ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData });
}

export function pasteEvent(view: EditorView, clipboard: Clipboard): ClipboardEvent {
  const event = clipboardPasteEvent(clipboard);
  view.dispatchEvent(event);
  return event;
}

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

export function inputOf(view: EditorView): {
  composing: boolean;
  lastKeyCode: number | null;
  shiftKey: boolean;
} {
  const withInput = view as unknown as {
    input: { composing: boolean; lastKeyCode: number | null; shiftKey: boolean };
  };
  return withInput.input;
}

export function offerToTheDomHandlers(view: EditorView, event: ClipboardEvent): void {
  view.someProp("handleDOMEvents", (handlers) => {
    const paste = handlers.paste;
    return paste ? paste(view, event) || event.defaultPrevented : false;
  });
}

export async function endTheComposition(view: EditorView): Promise<void> {
  const before = view.state.doc;
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await until("the paste put off for the composition lands", () => !view.state.doc.eq(before));
}

let pointers = 0;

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

export function replayDrag(
  view: EditorView,
  move: boolean,
  landing: () => { after: number; pointer?: number },
  during?: () => void,
  moveAtDrop = move
): void {
  const { slice } = view.serializeForClipboard(view.state.selection.content());
  view.dragging = { slice, move };
  try {
    during?.();
    const { after, pointer } = landing();
    const block = view.state.doc.nodeAt(after);
    if (block === null) throw new Error(`no block starts at ${after}`);
    const to = pointer ?? after + block.nodeSize;
    const { clientX, clientY } = pointerBelow(view, after);
    view.posAtCoords = () => ({ inside: -1, pos: to });
    const event = new window.DragEvent("drop", { cancelable: true });
    Object.defineProperties(event, {
      altKey: { value: !moveAtDrop },
      clientX: { value: clientX },
      clientY: { value: clientY },
      ctrlKey: { value: !moveAtDrop },
      dataTransfer: { value: new window.DataTransfer() },
    });
    view.dispatchEvent(event);
  } finally {
    view.dragging = null;
  }
}

export function serializedSelection(view: EditorView): Required<Clipboard> {
  const { dom, text } = view.serializeForClipboard(view.state.selection.content());
  return { html: dom.innerHTML, text };
}

export function cutSelection(view: EditorView): Required<Clipboard> {
  return clipboardEventOf(view, "cut");
}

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

export function tableRows(doc: ProseMirrorNode): string[][] {
  const rows: string[][] = [];
  doc.descendants((node) => {
    if (!node.type.name.endsWith("_row")) return true;
    rows.push(node.children.map((cell) => `${cell.type.name}:${cell.textContent}`));
    return false;
  });
  return rows;
}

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

export const NOT_STORED = "not stored";

function elementsOf(parent: Y.XmlElement): Y.XmlElement[] {
  return parent.toArray().filter((child): child is Y.XmlElement => child instanceof Y.XmlElement);
}

export function storedCells(ydoc: Y.Doc): Y.XmlElement[][][] {
  return ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .filter(
      (block): block is Y.XmlElement => block instanceof Y.XmlElement && block.nodeName === "table"
    )
    .map((table) => elementsOf(table).map(elementsOf));
}

export function storedAlignments(ydoc: Y.Doc): unknown[][][] {
  return storedCells(ydoc).map((rows) =>
    rows.map((cells) =>
      cells.map((cell) =>
        cell.hasAttribute("alignment") ? cell.getAttribute("alignment") : NOT_STORED
      )
    )
  );
}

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

export const TABLE_ROW = /^(\s*)\|(.*\|)\s*$/;

const DELIMITER_CELL = /^\s*:?-+:?\s*$/;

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

export function withoutDelimiterPadding(cell: string): string {
  const written = cell.trim();
  return `${written.startsWith(":") ? ":" : ""}---${written.endsWith(":") ? ":" : ""}`;
}

export type ColumnAlignment = "center" | "left" | "right" | null;

export function columnAlignmentOf(alignment: unknown): ColumnAlignment {
  return alignment === "none" ? null : ((alignment as ColumnAlignment) ?? null);
}

function alignmentOf(cell: string): ColumnAlignment {
  const written = cell.trim();
  const left = written.startsWith(":");
  const right = written.endsWith(":");
  if (left && right) return "center";
  if (left) return "left";
  if (right) return "right";
  return null;
}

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

export function cellHolding(doc: ProseMirrorNode, text: string): number {
  const $cell = cellAround(doc.resolve(endOfText(doc, text)));
  if ($cell === null) throw new Error(`"${text}" stands in no cell`);
  return $cell.pos;
}

export function copySelection(view: EditorView): Required<Clipboard> {
  return clipboardEventOf(view, "copy");
}

function clipboardEventOf(view: EditorView, type: "copy" | "cut"): Required<Clipboard> {
  const clipboardData = new window.DataTransfer();
  withDomGlobals(DOM_GLOBALS, () =>
    view.dom.dispatchEvent(
      new window.ClipboardEvent(type, { bubbles: true, cancelable: true, clipboardData })
    )
  );
  return { html: clipboardData.getData("text/html"), text: clipboardData.getData("text/plain") };
}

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
