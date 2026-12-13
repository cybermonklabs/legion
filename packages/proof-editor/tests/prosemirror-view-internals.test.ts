import { expect, test } from "bun:test";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { domObserverOf } from "../src/progressive-build";
import { compositionIdOf } from "../src/prosemirror-view-internals";
import { pressKey, withMarksEditor } from "./marks-editor";
import { withDomGlobals } from "./paste";

function browserText(view: EditorView, words: string): void {
  const selection = view.dom.ownerDocument.getSelection();
  const at = selection?.focusNode;
  if (!selection || !at) throw new Error("The composition has no browser caret");
  const offset = selection.focusOffset;
  if (at.nodeType === 3) {
    (at as Text).insertData(offset, words);
    selection.collapse(at, offset + words.length);
  } else {
    const text = at.ownerDocument!.createTextNode(words);
    at.insertBefore(text, at.childNodes[offset] ?? null);
    selection.collapse(text, words.length);
  }
}

for (const undo of ["shared", "local"] as const) {
  test(`composition adapter preserves marked insertion and native history id (${undo})`, async () => {
    await withMarksEditor(
      "- <custom>\n  block\n  </custom>",
      async ({ handle, view }) => {
        const before = view.state.doc;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(before, 3)));
        const strong = view.state.schema.marks.strong!.create();
        view.dispatch(view.state.tr.setStoredMarks([strong]));
        const ids: unknown[] = [];
        view.updateState(
          view.state.reconfigure({
            plugins: [
              ...view.state.plugins,
              new Plugin({
                state: {
                  init: () => null,
                  apply(tr) {
                    if (tr.docChanged) {
                      const root = tr.getMeta("appendedTransaction") ?? tr;
                      ids.push(root.getMeta("composition"));
                    }
                    return null;
                  },
                },
              }),
            ],
          })
        );
        view.focus();
        view.dom.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
        const id = compositionIdOf(view);
        const ending = handle.whenCompositionEnds();
        expect(ending).toBeInstanceOf(Promise);
        view.dom.dispatchEvent(
          new window.InputEvent("beforeinput", {
            bubbles: true,
            cancelable: true,
            inputType: "insertCompositionText",
            data: "Words",
            isComposing: true,
          })
        );
        expect(view.composing).toBe(true);
        expect(view.state.storedMarks).toBe(null);
        withDomGlobals(["getComputedStyle"], () => {
          globalThis.getComputedStyle = window.getComputedStyle.bind(window);
          browserText(view, "Words");
          domObserverOf(view).flush();
        });
        const item = view.state.doc.firstChild!.firstChild!;
        expect(item.firstChild!.textContent).toBe("Words");
        expect(item.firstChild!.firstChild!.marks).toEqual([strong]);
        expect(item.lastChild!.toJSON()).toEqual(
          before.firstChild!.firstChild!.firstChild!.toJSON()
        );
        expect(view.state.selection.$from.parent).toBe(item.firstChild!);
        expect(view.state.selection.$from.parentOffset).toBe(5);
        expect(view.composing).toBe(true);
        expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
        expect(ids.length).toBeGreaterThan(1);
        expect(ids.every((captured) => captured === id)).toBe(true);
        handle.settleCompositionNow();
        await ending;
        pressKey(view, "Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
        pressKey(view, "Mod-Shift-z");
        expect(view.state.doc.firstChild!.firstChild!.firstChild!.textContent).toBe("Words");
        expect(view.state.doc.firstChild!.firstChild!.firstChild!.firstChild!.marks).toEqual([
          strong,
        ]);
      },
      { undo, proofMarks: false }
    );
  });

  test(`synchronous composition settlement flushes pending text before cleanup (${undo})`, async () => {
    await withMarksEditor(
      "Start\n\nOther",
      async ({ handle, view, ydoc }) => {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 6)));
        view.focus();
        view.dom.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
        const ending = handle.whenCompositionEnds();
        expect(ending).toBeInstanceOf(Promise);
        expect(handle.whenEmptyPreparationEnds()).toBeUndefined();
        withDomGlobals(["getComputedStyle"], () => {
          globalThis.getComputedStyle = window.getComputedStyle.bind(window);
          const text = (view.nodeDOM(0) as HTMLElement).firstChild as Text;
          // happy-dom fires selectionchange synchronously, which flushes the DOM observer, so
          // the caret stays put and only settlement can read this text.
          text.insertData(text.length, "Late");
          expect(text.data).toBe("StartLate");
          expect(view.state.doc.firstChild!.textContent).toBe("Start");
          handle.settleCompositionNow();
        });
        expect(view.state.doc.firstChild!.textContent).toBe("StartLate");
        expect(
          yXmlFragmentToProseMirrorRootNode(
            ydoc.getXmlFragment("prosemirror"),
            view.state.schema
          ).toJSON()
        ).toEqual(view.state.doc.toJSON());
        expect(view.composing).toBe(false);
        expect(handle.whenCompositionEnds()).toBeUndefined();
        await ending;
        const settled = view.state.doc.toJSON();
        let updates = 0;
        const changed = () => {
          updates += 1;
        };
        ydoc.on("update", changed);
        handle.settleCompositionNow();
        view.dom.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
        await Promise.resolve();
        ydoc.off("update", changed);
        expect(view.state.doc.toJSON()).toEqual(settled);
        expect(updates).toBe(0);
        expect(handle.whenCompositionEnds()).toBeUndefined();
      },
      { undo, proofMarks: false }
    );
  });
}
