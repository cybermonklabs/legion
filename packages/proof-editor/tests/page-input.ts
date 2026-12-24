import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";

export function before(doc: Node, quote: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (at >= 0) found = pos + at;
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

export function typeOnThePage(view: EditorView, text: string): void {
  const at = view.domAtPos(view.state.selection.head);
  const node = at.node.nodeType === at.node.TEXT_NODE ? at.node : at.node.childNodes[at.offset];
  if (node === undefined || node.nodeType !== node.TEXT_NODE) {
    throw new Error("the caret stands in no text node");
  }
  const offset = node === at.node ? at.offset : 0;
  (node as Text).insertData(offset, text);
  const page = view.dom.ownerDocument;
  const drop = (event: Event) => event.stopImmediatePropagation();
  page.addEventListener("selectionchange", drop, true);
  try {
    page.getSelection()?.collapse(node, offset + text.length);
  } finally {
    page.removeEventListener("selectionchange", drop, true);
  }
}

export function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type, { bubbles: true }), { data });
  view.dom.dispatchEvent(event);
}
