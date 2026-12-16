/**
 * Input a page holds that an editor has not read yet, made as a browser makes it: a character in
 * the page's text that ProseMirror's DOM observer has not delivered, and the composition events of
 * an input method. What the rows of `saveInputBeforeTeardown` and of the editing session type with.
 */
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";

/** The position before the first occurrence of `quote` in the document's text. */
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

/**
 * Puts `text` into the page at the caret, as the browser does for a key or an input method's
 * update, and the page's caret after it. ProseMirror's `MutationObserver` delivers the change a
 * microtask later, and the browser reports the caret's move a task later, so neither has reached
 * the editor when this returns: happy-dom reports the move at once, so that report is dropped.
 */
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

/** Sends a composition event of `type` to the editable, as the browser does. happy-dom's
 *  `CompositionEvent` takes no `data`, so the event carries `data` as a property of its own. */
export function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type, { bubbles: true }), { data });
  view.dom.dispatchEvent(event);
}
