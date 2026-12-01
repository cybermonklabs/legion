import { expect, test } from "bun:test";
import { baseKeymap } from "@milkdown/kit/prose/commands";
import { keymap } from "@milkdown/kit/prose/keymap";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { withDomWindow } from "./dom-window";

const schema = new Schema({
  nodes: {
    doc: { content: "paragraph+" },
    paragraph: { content: "text*", parseDOM: [{ tag: "p" }], toDOM: () => ["p", 0] },
    text: {},
  },
});

// A busy page runs a key's event before the `selectionchange` that reports a caret moved just
// before it, since the browser runs input ahead of other tasks: the editor then holds the
// selection it last read. The key is read where the caret stands on the page
// (patches/prosemirror-view@1.42.3.patch), so Enter pressed after a click and End that collapsed
// a selected run splits the line at its end and deletes nothing.
test("a key pressed after the caret moved, before the page reported the move, acts where the caret is", async () => {
  await withDomWindow(async (window) => {
    const mount = window.document.createElement("div");
    window.document.body.append(mount);
    const doc = schema.node("doc", null, [
      schema.node("paragraph", null, [schema.text("Nothing waits")]),
    ]);
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({ doc, plugins: [keymap(baseKeymap)] }),
    });
    // The page's report of the caret's move is held, as a busy page holds it behind the key.
    const held = (event: Event) => event.stopImmediatePropagation();
    try {
      view.focus();
      // The line's words selected, in the editor and on the page.
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 14)));
      window.document.addEventListener("selectionchange", held, { capture: true });
      const words = view.dom.querySelector("p")?.firstChild;
      if (words == null) throw new Error("the editor drew no line");
      // The caret moved to the line's end on the page.
      window.getSelection()?.collapse(words as unknown as Node, 13);
      view.dom.dispatchEvent(
        new window.KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          key: "Enter",
          keyCode: 13,
        }) as unknown as Event
      );
      expect(view.state.doc.childCount, "Enter split no line").toBe(2);
      expect(view.state.doc.textContent, "Enter replaced the run the editor last read").toBe(
        "Nothing waits"
      );
    } finally {
      window.document.removeEventListener("selectionchange", held, { capture: true });
      view.destroy();
    }
  });
});
