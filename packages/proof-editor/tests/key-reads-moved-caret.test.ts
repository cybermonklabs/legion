import { expect, test } from "bun:test";
import { baseKeymap } from "@milkdown/kit/prose/commands";
import { keymap } from "@milkdown/kit/prose/keymap";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState, Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, EditorView } from "@milkdown/kit/prose/view";
import type { Window } from "happy-dom";
import { withDomWindow } from "./dom-window";

const schema = new Schema({
  nodes: {
    doc: { content: "paragraph+" },
    paragraph: { content: "text*", parseDOM: [{ tag: "p" }], toDOM: () => ["p", 0] },
    text: {},
  },
});

// The page's reports of the caret's moves are held until `signal` aborts, as a busy page holds
// them behind a key or an update.
function holdSelectionReports(window: Window, signal: AbortSignal): void {
  window.document.addEventListener("selectionchange", (event) => event.stopImmediatePropagation(), {
    capture: true,
    signal,
  });
}

function pressEnter(window: Window, view: EditorView): void {
  view.dom.dispatchEvent(
    new window.KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      key: "Enter",
      keyCode: 13,
    }) as unknown as Event
  );
}

// A busy page runs a key's event before the `selectionchange` that reports a caret moved just
// before it, since the browser runs input ahead of other tasks: the editor then holds the
// selection it last read. The key is read where the caret stands on the page
// (patches/prosemirror-view@1.42.3.patch), so Enter pressed after a click or End collapsed a
// selected run splits the line at its end and deletes nothing.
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
    const holding = new window.AbortController();
    try {
      view.focus();
      // The line's words selected, in the editor and on the page.
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 14)));
      holdSelectionReports(window, holding.signal);
      const words = mount.querySelector("p")?.firstChild;
      if (words == null) throw new Error("the editor drew no line");
      // The caret moved to the line's end on the page.
      window.getSelection()?.collapse(words, 13);
      pressEnter(window, view);
      expect(view.state.doc.childCount, "Enter split no line").toBe(2);
      expect(view.state.doc.textContent, "Enter replaced the run the editor last read").toBe(
        "Nothing waits"
      );
    } finally {
      holding.abort();
      view.destroy();
    }
  });
});

// An update that sets no selection of its own, such as the host's decorations changing, can
// arrive after a key moved the caret and before the page reported the move. The update keeps the
// caret where the page put it (patches/prosemirror-view@1.42.3.patch) instead of writing the
// selection the editor last read over it, so the next key acts where the caret stands.
test("an update that sets no selection keeps a caret the page moved and has not reported yet, and the next key acts there", async () => {
  await withDomWindow(async (window) => {
    const mount = window.document.createElement("div");
    window.document.body.append(mount);
    const doc = schema.node("doc", null, [
      schema.node("paragraph", null, [schema.text("Nothing waits")]),
    ]);
    // The line is marked or not, flipped by a transaction's meta, so the update redraws the line.
    const marking = new PluginKey<boolean>("marking");
    const marks = new Plugin<boolean>({
      key: marking,
      state: {
        init: () => false,
        apply: (tr, marked) => (tr.getMeta(marking) === true ? !marked : marked),
      },
      props: {
        decorations: (state) =>
          marking.getState(state) === true
            ? DecorationSet.create(state.doc, [
                Decoration.node(0, state.doc.child(0).nodeSize, { class: "marked" }),
              ])
            : DecorationSet.empty,
      },
    });
    const view = new EditorView(mount as unknown as HTMLElement, {
      state: EditorState.create({ doc, plugins: [marks, keymap(baseKeymap)] }),
    });
    const holding = new window.AbortController();
    try {
      // The caret at the line's start, in the editor and on the page.
      view.focus();
      holdSelectionReports(window, holding.signal);
      const words = mount.querySelector("p")?.firstChild;
      if (words == null) throw new Error("the editor drew no line");
      // A key moved the caret after "Nothing" on the page.
      window.getSelection()?.collapse(words, 7);
      view.dispatch(view.state.tr.setMeta(marking, true));
      expect(mount.querySelector("p")?.className, "the update drew no decoration").toBe("marked");
      const caret = window.getSelection();
      expect(
        [caret?.focusNode === words, caret?.focusOffset],
        "the update wrote the editor's selection over the caret the page moved"
      ).toEqual([true, 7]);
      pressEnter(window, view);
      const lines: string[] = [];
      view.state.doc.forEach((line) => {
        lines.push(line.textContent);
      });
      expect(lines, "Enter split the line where the editor last read the caret").toEqual([
        "Nothing",
        " waits",
      ]);
    } finally {
      holding.abort();
      view.destroy();
    }
  });
});
