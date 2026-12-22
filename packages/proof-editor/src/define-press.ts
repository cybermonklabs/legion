import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { readThePage } from "./progressive-build";

/**
 * The words a press of Define defines: `view`'s selection once ProseMirror has read the page's,
 * or null where that selection is empty.
 *
 * Why the page is read first. The browser moves the page's selection at once, and ProseMirror
 * reads the move only when the browser reports it, with a `selectionchange` a task later
 * (`readThePage` in `./progressive-build.ts` says when). In an editable view that has the focus,
 * prosemirror-view's `editHandlers.keydown` reads such a move before a key's handlers run
 * (`patches/prosemirror-view@1.42.3.patch`). A view only read runs no edit handler, and the focus
 * stands on an ancestor of its editable, not on the editable itself, so no handler of
 * ProseMirror's reads the page before a key: a Define pressed right after the reader selected
 * finds `view.state.selection` still the one from before, empty or over other words.
 *
 * What the read takes. In a view only read, `readThePage` reads even while a DOM change waits,
 * because such a view's `flush` reads no DOM change. It reads the page's selection into the view
 * only where both ends of that selection lie in the view. Into an editable view it reads only
 * while that view has the focus and no DOM change waits. So a selection elsewhere on the page is
 * never taken for the view's.
 */
export function selectionToDefine(view: EditorView): MarkRange | null {
  readThePage(view);
  const { from, to } = view.state.selection;
  if (from === to) return null;
  return { from, to };
}

/**
 * Has a press on the words Define stands over (`defined`) act, in a view only read, as a press on
 * words that are not selected: it places a caret at the press, and a drag from it selects.
 *
 * Why. Define leaves the words it defines selected, and in a view only read the browser does not
 * handle a press inside a selection as it handles one on unselected words: a click clears the
 * selection and places no caret, so a Shift-click after it has no anchor and places a caret alone,
 * and a drag from inside the selection drags the selected text instead of selecting. So this
 * clears the page's selection before the browser's own default action of the press runs, and that
 * action finds no selection to clear or drag. An editable view places the caret at such a press
 * itself, and is left as it is.
 *
 * Which press. One no handler has prevented (`defaultPrevented`), whose default action still
 * runs; of the primary button; the first of its clicks, since a double or triple click selects a
 * word or a paragraph and is left to do so; with no Shift, which extends the selection from its
 * anchor, nor Alt, Control or Meta, which give a press meanings of their own; and at a position
 * from `from` to `to` of `defined`, both ends included. Clearing the selection for a press the
 * browser would not have taken as inside it changes nothing, since such a press replaces the
 * selection with a caret at the press anyway.
 */
export function pressOnDefinedWords(view: EditorView, defined: MarkRange, event: MouseEvent): void {
  if (view.editable || event.defaultPrevented || event.button !== 0 || event.detail > 1) return;
  if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
  const pressed = view.posAtCoords({ left: event.clientX, top: event.clientY });
  if (pressed === null || pressed.pos < defined.from || pressed.pos > defined.to) return;
  view.dom.ownerDocument.getSelection()?.removeAllRanges();
}
