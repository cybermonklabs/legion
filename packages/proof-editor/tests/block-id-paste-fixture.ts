// The browser editor's rule for a block id a paste or a drop brings:
// a cut and the next paste or drop in the same editor is a move, which keeps a block's id where
// the paste's clipboard names that cut and no block holds the id at the paste; any other paste of
// HTML - a copy, another document's block, a later paste of the same cut - gives each block a new
// id; a paste of plain text keeps an id its Markdown writes unless a block of the document held it
// before the paste; and the next paste or drop of any kind spends the cut, an undo or a redo
// spending nothing. Every row runs the real editor (`withMarksEditor`) with the document service's
// block schema, and asserts the blocks a paste made before it reads an id.
import { until } from "@legion/test-fixtures/wait";
import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  endOfText,
  placeCaret,
  pointerBelow,
  withHTMLElementGlobal,
} from "./paste";

export const BY = "alice";
export const DOCUMENT = "Alpha.\n\nBeta gamma.\n\nDelta.\n\nEnd.\n";
export const CALLOUT = ':::callout{#k kind="note" title="T"}\nMine.\n:::\n';
export const DIRECTIVE = ':::callout{#k9 kind="note" title="T"}\nShifted.\n:::\n';
export const ASK = "Intro\n\n:::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::\n";
export const TASK = ":::plan_task{#t1}\nBuild it.\n:::\n";

export function withEditor(markdown: string, run: (editor: MarksEditor) => void | Promise<void>) {
  return withMarksEditor(markdown, run, { blockSchema: serverBlockSchema });
}

/** Every block of `doc` at any depth that carries a block id, with its type, text and id. */
export function everyBlock(doc: ProseMirrorNode): { id: string; text: string; type: string }[] {
  const found: { id: string; text: string; type: string }[] = [];
  doc.descendants((node) => {
    if (node.isBlock && typeof node.attrs.blockId === "string") {
      found.push({ id: node.attrs.blockId, text: node.textContent, type: node.type.name });
    }
    return true;
  });
  return found;
}

/** The top-level block of `doc` whose text is `text`: the one, or the `nth` of several. */
export function blockOf(
  doc: ProseMirrorNode,
  text: string,
  nth = 0
): { node: ProseMirrorNode; pos: number } {
  const found: { node: ProseMirrorNode; pos: number }[] = [];
  doc.forEach((node, pos) => {
    if (node.textContent === text) found.push({ node, pos });
  });
  const block = found[nth];
  if (block === undefined)
    throw new Error(`no top-level block ${nth} reads ${JSON.stringify(text)}`);
  return block;
}

export function idOf(doc: ProseMirrorNode, text: string, nth = 0): string {
  const id = blockOf(doc, text, nth).node.attrs.blockId;
  if (typeof id !== "string" || id === "")
    throw new Error(`the block ${JSON.stringify(text)} holds no id`);
  return id;
}

/** The text of every block of `doc`, at any depth, that holds `id`. */
export function holdersOf(doc: ProseMirrorNode, id: string): string[] {
  return everyBlock(doc)
    .filter((block) => block.id === id)
    .map((block) => block.text);
}

export function inlineHtml(doc: ProseMirrorNode): unknown[][] {
  const found: unknown[][] = [];
  doc.descendants((node) => {
    if (node.type.name === "html") found.push([node.attrs.value, node.attrs.blockId]);
  });
  return found;
}

export function drawnHolders(view: EditorView, id: string): string[] {
  const drawn = view.dom.querySelectorAll(`[data-block-id="${id}"]`);
  return Array.from(drawn, (element) => element.localName);
}

export function selectBlock(view: EditorView, text: string, nth = 0): void {
  const { pos } = blockOf(view.state.doc, text, nth);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

export function caretAtEndOf(view: EditorView, text: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
}

/** Selects `from` to `to` as a reader's drag over the text selects it. */
export function selectRange(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** Where `words` start inside the first text node of `doc` that holds them. */
export function startOfWords(doc: ProseMirrorNode, words: string): number {
  let from: number | undefined;
  doc.descendants((node, pos) => {
    if (from !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(words) : -1;
    if (at >= 0) from = pos + at;
    return true;
  });
  if (from === undefined) throw new Error(`no text holds ${JSON.stringify(words)}`);
  return from;
}

/** Selects `words` inside the first text node of the document that holds them. */
export function selectWords(view: EditorView, words: string): void {
  const from = startOfWords(view.state.doc, words);
  selectRange(view, from, from + words.length);
}

/** The id of the one block of `doc`, at any depth, of type `type` whose text is `text`. */
export function idOfType(doc: ProseMirrorNode, type: string, text: string): string {
  const found = everyBlock(doc).filter((block) => block.type === type && block.text === text);
  if (found.length !== 1)
    throw new Error(`${found.length} blocks of type ${type} read ${JSON.stringify(text)}`);
  return found[0].id;
}

/**
 * A reader's drag of the block reading `text` by its handle, dropped below the block reading
 * `below`, as the outliner's own listeners take it: the handle serves the caret's block, its
 * `dragstart` writes the drag, the drop reaches the editor's capture-phase listener on its way
 * to the block under the pointer, and the handle's `dragend` comes after the drop, as a browser
 * sends it. happy-dom lays nothing out and implements no `setDragImage`, so the hit test answers
 * the block under the pointer (`pointerBelow` lays out the rest) and the drag image is set to
 * nothing.
 */
export function dragByHandle(view: EditorView, text: string, below: string): void {
  caretAtEndOf(view, text);
  view.focus();
  const handle = view.dom.ownerDocument.querySelector<HTMLButtonElement>(
    '.proof-outline-controls button[aria-label="Move block"]'
  );
  if (handle === null) throw new Error("the editor shows no handle that moves a block");
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setDragImage = () => {};
  const start = new window.DragEvent("dragstart", { bubbles: true, cancelable: true });
  Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
  const { pos } = blockOf(view.state.doc, below);
  const { clientX, clientY } = pointerBelow(view, pos);
  const target = view.nodeDOM(pos);
  if (!(target instanceof window.HTMLElement)) throw new Error(`no element draws ${below}`);
  view.root.elementFromPoint = () => target;
  const drop = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(drop, {
    clientX: { value: clientX },
    clientY: { value: clientY },
    dataTransfer: { value: dataTransfer },
  });
  withHTMLElementGlobal(() => {
    handle.dispatchEvent(start);
    target.dispatchEvent(drop);
    handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
  });
}

/** Where a reader's paste at the end of the document goes: the end of its last block's text, or
 *  a gap after its last block where that block holds no text of its own, as a typed block does,
 *  whose own text a paste would go into. */
export function caretAtTheEnd(view: EditorView): void {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.setSelection(
      doc.lastChild?.isTextblock
        ? TextSelection.atEnd(doc)
        : new GapCursor(doc.resolve(doc.content.size))
    )
  );
}

/** The clipboard HTML a view serializes for a closed slice of `nodes`. */
export function closedSlice(view: EditorView, nodes: ProseMirrorNode[]): Required<Clipboard> {
  const { dom, text } = view.serializeForClipboard(new Slice(Fragment.from(nodes), 0, 0));
  return { html: dom.innerHTML, text };
}

export function paragraph(
  view: EditorView,
  text: string,
  blockId: string | null = null
): ProseMirrorNode {
  const { schema } = view.state;
  return schema.nodes.paragraph.create({ blockId }, schema.text(text));
}

/** The prosemirror-view input state a paste and a composition read, which the editor's view keeps
 *  in a field its declarations leave out. */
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

/** The paste DOM handlers of the editor, offered `event` as prosemirror-view's listener offers it
 *  before its own handler, which is all a paste during a composition reaches. */
export function offerToTheDomHandlers(view: EditorView, event: ClipboardEvent): void {
  view.someProp("handleDOMEvents", (handlers) => {
    const paste = handlers.paste;
    return paste ? paste(view, event) || event.defaultPrevented : false;
  });
}

/** Ends the composition as `compositionend` ends it, through the view's own handler, and waits
 *  for the paste the editor put off to land: the editor reads `composing` again on page timers
 *  this harness does not replace (`afterTheComposition`). */
export async function endTheComposition(view: EditorView): Promise<void> {
  const before = view.state.doc;
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await until("the paste put off for the composition lands", () => !view.state.doc.eq(before));
}

/** A peer's update applied to the editor's `ydoc`, which the block-id plugin, reading a remote
 *  transaction, does not repair. */
export function peerUpdate(ydoc: Y.Doc, change: (fragment: Y.XmlFragment) => void): void {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  change(peer.getXmlFragment("prosemirror"));
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

export function childElement(parent: Y.XmlFragment | Y.XmlElement, index: number): Y.XmlElement {
  const child = parent.get(index);
  if (!(child instanceof Y.XmlElement)) throw new Error(`child ${index} is not an element`);
  return child;
}

/** The id of the cell holding `text` and of that cell's paragraph. */
export function cellIds(view: EditorView, text: string): { cell: string; paragraph: string } {
  const cell = view.state.doc.nodeAt(cellHolding(view.state.doc, text));
  const id = (node: ProseMirrorNode | null | undefined): string => {
    const value = node?.attrs.blockId;
    if (typeof value !== "string" || value === "")
      throw new Error(`a block of ${text} holds no id`);
    return value;
  };
  return { cell: id(cell), paragraph: id(cell?.firstChild) };
}

export const BLOCKS: [string, string][] = [
  ["paragraph", "Alpha."],
  ["paragraph", "Beta gamma."],
  ["paragraph", "Delta."],
  ["paragraph", "End."],
];
