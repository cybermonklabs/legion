import { expect } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  drag,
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

export function holdersOf(doc: ProseMirrorNode, id: string): string[] {
  return everyBlock(doc)
    .filter((block) => block.id === id)
    .map((block) => block.text);
}

export function commentOn(view: EditorView, text: string): string {
  const { node, pos } = blockOf(view.state.doc, text);
  const range = { from: pos + 1, to: pos + 1 + node.textContent.length };
  return comment(view, text, BY, "", range).id as string;
}

export function inlineHtml(doc: ProseMirrorNode): unknown[][] {
  const found: unknown[][] = [];
  doc.descendants((node) => {
    if (node.type.name === "html") found.push([node.attrs.value, node.attrs.blockId]);
  });
  return found;
}

export function dropFromOutside(
  view: EditorView,
  { html = "", text = "" }: Clipboard,
  below: string,
  files: readonly File[] = []
): DragEvent {
  const dataTransfer = new window.DataTransfer();
  for (const file of files) dataTransfer.items.add(file);
  if (html !== "") dataTransfer.setData("text/html", html);
  if (text !== "") dataTransfer.setData("text/plain", text);
  const { node, pos } = blockOf(view.state.doc, below);
  const { clientY } = pointerBelow(view, pos);
  return withHTMLElementGlobal(() =>
    drag(view, "drop", dataTransfer, { inside: -1, pos: pos + node.nodeSize - 1 }, clientY)
  );
}

export function drawnHolders(view: EditorView, id: string): string[] {
  const drawn = view.dom.querySelectorAll(`[data-block-id="${id}"]`);
  return Array.from(drawn, (element) => element.localName);
}

export function markHolders(doc: ProseMirrorNode, markId: string): unknown[] {
  const holders: unknown[] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    let marked = false;
    node.forEach((child) => {
      if (child.marks.some((mark) => mark.attrs.id === markId)) marked = true;
    });
    if (marked) holders.push(node.attrs.blockId);
    return false;
  });
  return holders;
}

export function selectBlock(view: EditorView, text: string, nth = 0): void {
  const { pos } = blockOf(view.state.doc, text, nth);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

export function caretAtEndOf(view: EditorView, text: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
}

export function selectRange(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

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

export function selectWords(view: EditorView, words: string): void {
  const from = startOfWords(view.state.doc, words);
  selectRange(view, from, from + words.length);
}

export function idOfType(doc: ProseMirrorNode, type: string, text: string): string {
  const found = everyBlock(doc).filter((block) => block.type === type && block.text === text);
  if (found.length !== 1)
    throw new Error(`${found.length} blocks of type ${type} read ${JSON.stringify(text)}`);
  return found[0].id;
}

export function expectEachIdOnce(doc: ProseMirrorNode): void {
  for (const { id } of everyBlock(doc)) expect(holdersOf(doc, id), id).toHaveLength(1);
}

export function dragByHandle(
  view: EditorView,
  text: string,
  onto: string,
  {
    above = false,
    copyModifier = false,
    during,
  }: { above?: boolean; copyModifier?: boolean; during?: () => void } = {}
): void {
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
  withHTMLElementGlobal(() => handle.dispatchEvent(start));
  during?.();
  const { pos } = blockOf(view.state.doc, onto);
  const { clientX, clientY } = pointerBelow(view, pos);
  const target = view.nodeDOM(pos);
  if (!(target instanceof window.HTMLElement)) throw new Error(`no element draws ${onto}`);
  view.root.elementFromPoint = () => target;
  const drop = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(drop, {
    altKey: { value: copyModifier },
    clientX: { value: clientX },
    clientY: { value: above ? target.getBoundingClientRect().top : clientY },
    ctrlKey: { value: copyModifier },
    dataTransfer: { value: dataTransfer },
  });
  withHTMLElementGlobal(() => {
    target.dispatchEvent(drop);
    handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
  });
}

export function selectTopLevel(view: EditorView, index: number): void {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.setSelection(NodeSelection.create(doc, doc.resolve(0).posAtIndex(index)))
  );
}

export function giveInlineId(ydoc: Y.Doc, path: readonly number[], id: string): void {
  peerUpdate(ydoc, (fragment) => {
    const html = new Y.XmlElement("html");
    html.setAttribute("value", "X");
    html.setAttribute("blockId", id);
    let parent: Y.XmlFragment | Y.XmlElement = fragment;
    for (const index of path) parent = childElement(parent, index);
    (parent as Y.XmlElement).insert(0, [html]);
  });
}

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
