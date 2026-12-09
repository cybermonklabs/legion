import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";

import { type MarksEditor, pressKey, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

/** A list item's words (its first paragraph's text), its box (`checked`, null for no task) and
 *  the words of the item it is nested under (null at the first level), in document order. */
type Item = [words: string, checked: boolean | null, parent: string | null];

function itemsOf(doc: Node): Item[] {
  const items: Item[] = [];
  const walk = (node: Node, parent: string | null): void => {
    node.forEach((child) => {
      if (child.type.name !== "list_item") {
        walk(child, parent);
        return;
      }
      const words = child.firstChild?.textContent ?? "";
      items.push([words, child.attrs.checked as boolean | null, parent]);
      walk(child, words);
    });
  };
  walk(doc, null);
  return items;
}

/** Puts the caret `offset` characters into the text node that reads `words`. */
function placeIn(view: EditorView, words: string, offset: number): void {
  let caret = -1;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text === words) caret = pos + offset;
  });
  expect(caret).toBeGreaterThan(-1);
  view.dom.focus();
  placeCaret(view, caret);
}

/** The ways a key reaches the Enter binding: a desktop keydown through ProseMirror's own
 *  listener, and a call of the `handleKeyDown` props alone, which Milkdown's input rules plugin
 *  makes on Android Chrome and prosemirror-view's `readDOMChange` makes on iOS. */
const ENTERS = {
  keydown: ({ view }: MarksEditor) => pressKey(view, "Enter"),
  "handleKeyDown props": ({ press }: MarksEditor) => press("Enter"),
} as const;

for (const [way, enter] of Object.entries(ENTERS)) {
  test(`Enter at the end of a checked task's words starts an unchecked task (${way})`, async () => {
    await withMarksEditor(
      "- [x] One\n- [ ] Two\n",
      (editor) => {
        const { handle, view } = editor;
        placeIn(view, "One", "One".length);
        enter(editor);
        typeText(view, "Zed");
        expect(itemsOf(view.state.doc)).toEqual([
          ["One", true, null],
          ["Zed", false, null],
          ["Two", false, null],
        ]);
        expect(handle.getMarkdown()).toBe("* [x] One\n* [ ] Zed\n* [ ] Two\n");
      },
      { proofMarks: false }
    );
  });
}

test("Enter at the end of an unchecked task's words starts an unchecked task", async () => {
  await withMarksEditor(
    "- [ ] One\n- [ ] Two\n",
    ({ handle, view }) => {
      placeIn(view, "One", "One".length);
      pressKey(view, "Enter");
      typeText(view, "Zed");
      expect(itemsOf(view.state.doc)).toEqual([
        ["One", false, null],
        ["Zed", false, null],
        ["Two", false, null],
      ]);
      expect(handle.getMarkdown()).toBe("* [ ] One\n* [ ] Zed\n* [ ] Two\n");
    },
    { proofMarks: false }
  );
});

test("Enter inside a checked task's words gives the words after the caret an unchecked task", async () => {
  await withMarksEditor(
    "- [x] OneTwo\n",
    ({ handle, view }) => {
      placeIn(view, "OneTwo", "One".length);
      pressKey(view, "Enter");
      expect(itemsOf(view.state.doc)).toEqual([
        ["One", true, null],
        ["Two", false, null],
      ]);
      // The caret starts the new item's words, as the preset's split leaves it.
      const { $head } = view.state.selection;
      expect([$head.parent.textContent, $head.parentOffset]).toEqual(["Two", 0]);
      expect(handle.getMarkdown()).toBe("* [x] One\n* [ ] Two\n");
    },
    { proofMarks: false }
  );
});

test("Enter at the start of a checked task's words leaves the box with them and the emptied item unchecked", async () => {
  await withMarksEditor(
    "- [x] One\n",
    ({ view }) => {
      placeIn(view, "One", 0);
      pressKey(view, "Enter");
      expect(itemsOf(view.state.doc)).toEqual([
        ["", false, null],
        ["One", true, null],
      ]);
      const { $head } = view.state.selection;
      expect([$head.parent.textContent, $head.parentOffset]).toEqual(["One", 0]);
    },
    { proofMarks: false }
  );
});

test("Enter on a checked task's empty first line above its sublist leaves the box with the sublist", async () => {
  await withMarksEditor(
    "- [x] Words\n  - Child\n",
    ({ view }) => {
      let line = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.isText && node.text === "Words") line = pos;
      });
      view.dispatch(view.state.tr.delete(line, line + "Words".length));
      view.dom.focus();
      placeCaret(view, line);
      pressKey(view, "Enter");
      expect(itemsOf(view.state.doc)).toEqual([
        ["", false, null],
        ["", true, null],
        ["Child", null, ""],
      ]);
      // The caret is on the empty first line of the second item, the one holding the sublist.
      const { $head } = view.state.selection;
      expect([$head.parent.content.size, $head.index(-2)]).toEqual([0, 1]);
    },
    { proofMarks: false }
  );
});

test("Enter at the end of a nested checked task's words starts an unchecked task beside it", async () => {
  await withMarksEditor(
    "- Parent\n  - [x] Child\n",
    ({ handle, view }) => {
      placeIn(view, "Child", "Child".length);
      pressKey(view, "Enter");
      typeText(view, "Zed");
      expect(itemsOf(view.state.doc)).toEqual([
        ["Parent", null, null],
        ["Child", true, "Parent"],
        ["Zed", false, "Parent"],
      ]);
      expect(handle.getMarkdown()).toBe("* Parent\n  * [x] Child\n  * [ ] Zed\n");
    },
    { proofMarks: false }
  );
});

test("Enter at the end of a plain item's words starts a plain item", async () => {
  await withMarksEditor(
    "- One\n- Two\n",
    ({ handle, view }) => {
      placeIn(view, "One", "One".length);
      pressKey(view, "Enter");
      typeText(view, "Zed");
      expect(itemsOf(view.state.doc)).toEqual([
        ["One", null, null],
        ["Zed", null, null],
        ["Two", null, null],
      ]);
      expect(handle.getMarkdown()).toBe("* One\n* Zed\n* Two\n");
    },
    { proofMarks: false }
  );
});

/** The undo manager Mod-z takes first in each undo mode: ProseMirror's history, or Yjs's. */
const MANAGER = { local: "history", shared: "yjs" } as const;

for (const undo of ["local", "shared"] as const) {
  test(`one ${undo} Undo after Enter in a checked task restores the document`, async () => {
    await withMarksEditor(
      "- [x] One\n- [ ] Two\n",
      ({ depths, press, view }) => {
        placeIn(view, "One", "One".length);
        const before = view.state.doc.toJSON();
        const depth = depths()[MANAGER[undo]];
        pressKey(view, "Enter");
        expect(itemsOf(view.state.doc)).toEqual([
          ["One", true, null],
          ["", false, null],
          ["Two", false, null],
        ]);
        // The new item's box comes in the split's own undo step.
        expect(depths()[MANAGER[undo]]).toBe(depth + 1);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
      },
      { proofMarks: false, undo }
    );
  });
}
