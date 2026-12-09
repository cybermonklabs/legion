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

/** Where the text node that reads `words` starts. */
function textStart(view: EditorView, words: string): number {
  let start = -1;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text === words) start = pos;
  });
  expect(start).toBeGreaterThan(-1);
  return start;
}

/** Puts the caret `offset` characters into the text node that reads `words`. */
function placeIn(view: EditorView, words: string, offset: number): void {
  const caret = textStart(view, words) + offset;
  view.dom.focus();
  placeCaret(view, caret);
}

/** Deletes the text node that reads `words`, outside both undo histories so that a row's first
 *  Undo takes back its own key alone, and puts the caret in the paragraph it emptied. */
function emptyAndPlaceIn(view: EditorView, words: string): void {
  const start = textStart(view, words);
  view.dispatch(view.state.tr.delete(start, start + words.length).setMeta("addToHistory", false));
  view.dom.focus();
  placeCaret(view, start);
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
      emptyAndPlaceIn(view, "Words");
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

// Markdown reads no empty task back as a task, so each row below seeds the item it empties with
// Tail and deletes Tail in the editor. There `splitListItem` lifts the item out of its sublist,
// as Shift-Tab does: a task it lifts keeps a task's box, unchecked, and a plain item stays plain.
for (const [box, task] of [
  ["unchecked", "[ ]"],
  ["checked", "[x]"],
] as const) {
  test(`Enter in an empty ${box} task that ends a sublist lifts it out as an unchecked task`, async () => {
    await withMarksEditor(
      `- [ ] Parent\n  - [ ] Before\n  - ${task} Tail\n`,
      ({ handle, view }) => {
        emptyAndPlaceIn(view, "Tail");
        pressKey(view, "Enter");
        typeText(view, "Zed");
        expect(itemsOf(view.state.doc)).toEqual([
          ["Parent", false, null],
          ["Before", false, "Parent"],
          ["Zed", false, null],
        ]);
        expect(handle.getMarkdown()).toBe("* [ ] Parent\n  * [ ] Before\n* [ ] Zed\n");
      },
      { proofMarks: false }
    );
  });
}

test("Enter in an empty task that ends a third-level sublist lifts it to the second level as an unchecked task", async () => {
  await withMarksEditor(
    "- [ ] A\n  - [ ] B\n    - [ ] C\n    - [ ] Tail\n",
    ({ handle, view }) => {
      emptyAndPlaceIn(view, "Tail");
      pressKey(view, "Enter");
      typeText(view, "Zed");
      expect(itemsOf(view.state.doc)).toEqual([
        ["A", false, null],
        ["B", false, "A"],
        ["C", false, "B"],
        ["Zed", false, "A"],
      ]);
      expect(handle.getMarkdown()).toBe("* [ ] A\n  * [ ] B\n    * [ ] C\n  * [ ] Zed\n");
    },
    { proofMarks: false }
  );
});

test("Enter in an empty plain item that ends a sublist lifts it out as a plain item", async () => {
  await withMarksEditor(
    "- Parent\n  - Before\n  - Tail\n",
    ({ handle, view }) => {
      emptyAndPlaceIn(view, "Tail");
      pressKey(view, "Enter");
      typeText(view, "Zed");
      expect(itemsOf(view.state.doc)).toEqual([
        ["Parent", null, null],
        ["Before", null, "Parent"],
        ["Zed", null, null],
      ]);
      expect(handle.getMarkdown()).toBe("* Parent\n  * Before\n* Zed\n");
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

for (const undo of ["local", "shared"] as const) {
  test(`one ${undo} Undo after Enter lifts an empty task out of a sublist restores the document`, async () => {
    await withMarksEditor(
      "- [ ] Parent\n  - [ ] Before\n  - [ ] Tail\n",
      ({ depths, press, view }) => {
        emptyAndPlaceIn(view, "Tail");
        const before = view.state.doc.toJSON();
        const depth = depths()[MANAGER[undo]];
        pressKey(view, "Enter");
        expect(itemsOf(view.state.doc)).toEqual([
          ["Parent", false, null],
          ["Before", false, "Parent"],
          ["", false, null],
        ]);
        // The lifted item's box comes in the lift's own undo step.
        expect(depths()[MANAGER[undo]]).toBe(depth + 1);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
      },
      { proofMarks: false, undo }
    );
  });
}
