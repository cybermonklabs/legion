import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { press, typeText, withMarksEditor } from "./marks-editor";

/** Moves the DOM selection without happy-dom's synchronous selectionchange report: a browser
 *  reports a native selection key's move in a later task, after the next key may have arrived. */
function selectInDOM(view: EditorView, anchor: number, head: number): Selection {
  const doc = view.dom.ownerDocument;
  const selection = doc.getSelection();
  if (selection === null) throw new Error("the editor's document has no selection");
  const from = view.domAtPos(anchor);
  const to = view.domAtPos(head);
  const drop = (event: Event) => event.stopImmediatePropagation();
  doc.addEventListener("selectionchange", drop, true);
  try {
    selection.setBaseAndExtent(from.node, from.offset, to.node, to.offset);
  } finally {
    doc.removeEventListener("selectionchange", drop, true);
  }
  return selection;
}

function ownSelection(view: EditorView): number[] {
  const { $anchor, $head } = view.state.selection;
  return [$anchor.parentOffset, $head.parentOffset];
}

/** Runs the real keydown listener, including DOMObserver.forceFlush and Milkdown's keymap.
 *  forceFlush alone does not read a selection move with no DOM flush scheduled. */
function bold(view: EditorView): void {
  const mod = /Mac|iP(hone|[oa]d)/.test(navigator.platform) ? "metaKey" : "ctrlKey";
  const event = new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    key: "b",
    keyCode: 66,
    [mod]: true,
  });
  view.dispatchEvent(event);
  expect(event.defaultPrevented, "Milkdown's Mod-b keymap did not take the chord").toBe(true);
}

test("Mod+B immediately after typing and Shift+Home bolds the DOM range, not stored marks", async () => {
  await withMarksEditor(
    "Hidden one",
    ({ handle, view }) => {
      const directKeyDown = view.props.handleKeyDown;
      if (!directKeyDown) throw new Error("the document editor has no direct key handler");
      const atKeyDown: number[][] = [];
      view.setProps({
        handleKeyDown(view, event) {
          if (event.key === "b") atKeyDown.push(ownSelection(view));
          return directKeyDown.call(this, view, event);
        },
      });
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, "Hidden one".length + 1))
      );
      view.focus();
      typeText(view, " typed");
      const text = "Hidden one typed";
      const before = handle.getMarkdown();
      expect(before).toContain(text);
      expect(ownSelection(view)).toEqual([text.length, text.length]);

      expect(press(view, "Home", { keyCode: 36, shiftKey: true })).toBe(false);
      const selection = selectInDOM(view, text.length + 1, 1);
      expect(selection.toString()).toBe(text);
      expect(ownSelection(view), "the browser has not reported Shift+Home yet").toEqual([
        text.length,
        text.length,
      ]);
      expect(view.state.storedMarks).toBeNull();

      bold(view);
      expect(
        atKeyDown,
        "the selection at direct keydown entry, after ProseMirror's forceFlush"
      ).toEqual([[text.length, text.length]]);

      expect(handle.getMarkdown()).toBe(before.replace(text, `**${text}**`));
      expect(ownSelection(view)).toEqual([text.length, 0]);
      expect(view.state.storedMarks).toBeNull();
      expect(view.dom.ownerDocument.getSelection()?.toString()).toBe(text);
    },
    { proofMarks: false }
  );
});

test("Mod+B after successive Shift+ArrowRight keys includes the last unreported letter", async () => {
  await withMarksEditor(
    "Bold the first two letters.",
    ({ handle, view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      view.focus();
      const before = handle.getMarkdown();
      for (const end of [1, 2]) {
        expect(press(view, "ArrowRight", { keyCode: 39, shiftKey: true })).toBe(false);
        selectInDOM(view, 1, end + 1);
      }
      expect(ownSelection(view), "only the preceding arrow's move has been read").toEqual([0, 1]);
      expect(view.dom.ownerDocument.getSelection()?.toString()).toBe("Bo");

      bold(view);

      expect(handle.getMarkdown()).toBe(before.replace("Bold the", "**Bo**ld the"));
      expect(ownSelection(view)).toEqual([0, 2]);
      expect(view.state.storedMarks).toBeNull();
    },
    { proofMarks: false }
  );
});

for (const [name, held] of [
  ["isComposing", { isComposing: true }],
  ["keyCode 229", { keyCode: 229 }],
] as const) {
  test(`a key reporting ${name} leaves an unreported DOM selection unread`, async () => {
    await withMarksEditor(
      "Composition boundary.",
      ({ handle, view }) => {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
        view.focus();
        const before = handle.getMarkdown();
        selectInDOM(view, 1, 3);
        expect(ownSelection(view)).toEqual([0, 0]);
        expect(view.composing).toBe(false);

        expect(press(view, "F8", held)).toBe(false);
        expect(ownSelection(view)).toEqual([0, 0]);
        expect(handle.getMarkdown()).toBe(before);

        expect(press(view, "F8", {})).toBe(false);
        expect(ownSelection(view)).toEqual([0, 2]);
        expect(handle.getMarkdown()).toBe(before);
      },
      { proofMarks: false }
    );
  });
}

test("the direct key handler waits until the view's composition ends before reading selection", async () => {
  await withMarksEditor(
    "Composition boundary.",
    ({ handle, view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
      view.focus();
      const before = handle.getMarkdown();
      view.dispatchEvent(new window.CompositionEvent("compositionstart", { bubbles: true }));
      expect(view.composing).toBe(true);
      try {
        selectInDOM(view, 1, 3);
        expect(ownSelection(view)).toEqual([0, 0]);
        // Offer the direct handler a key even though ProseMirror's outer listener normally
        // filters it while composing. The real composition event above sets view.composing.
        expect(press(view, "F8", {})).toBe(false);
        expect(ownSelection(view)).toEqual([0, 0]);
        expect(view.composing).toBe(true);
        expect(handle.getMarkdown()).toBe(before);
      } finally {
        view.dispatchEvent(new window.CompositionEvent("compositionend", { bubbles: true }));
      }
      expect(view.composing).toBe(false);
      expect(press(view, "F8", {})).toBe(false);
      expect(ownSelection(view)).toEqual([0, 2]);
      expect(handle.getMarkdown()).toBe(before);
    },
    { proofMarks: false }
  );
});
