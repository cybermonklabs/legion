/**
 * Each list key pressed in a bullet, a numbered and a task list, then undone, redone and undone
 * again, with the list and the caret checked after each: for `tests/list-tab.test.ts` with local
 * Undo and `tests/shared-undo.test.ts` with shared Undo.
 */

import { expect } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import type { keyEvent } from "./marks-editor";

type Chord = Parameters<typeof keyEvent>[0];

export const LIST_KINDS = ["bullet", "numbered", "task"] as const;

type Lists = Record<(typeof LIST_KINDS)[number], string>;

/** A list item's words, and the words of the item it is nested under (null at the first level). */
export type Item = [words: string, parent: string | null];

/** The words of the paragraph that holds the caret, and the caret's offset in them. */
type Caret = [words: string, offset: number];

interface ListKeyCase {
  /** The key, and where it is pressed when that is not plain from the key. */
  name: string;
  key: Chord;
  /** The document of each kind of list. */
  lists: Lists;
  /** Where the key finds the caret. */
  from: Caret;
  /** The items the key leaves. */
  items: Item[];
  /** Where the key leaves the caret. */
  to: Caret;
}

/** Each kind of list with `Target` the second item of a sublist. */
const TARGET_LISTS: Lists = {
  bullet: "- Parent\n  - Child\n  - Target\n",
  numbered: "1. Parent\n   1. Child\n   2. Target\n",
  task: "- [ ] Parent\n  - [x] Child\n  - [ ] Target\n",
};

export const LIST_KEYS: readonly ListKeyCase[] = [
  {
    name: "Tab",
    key: "Tab",
    lists: TARGET_LISTS,
    from: ["Target", 3],
    items: [
      ["Parent", null],
      ["Child", "Parent"],
      ["Target", "Child"],
    ],
    to: ["Target", 3],
  },
  {
    name: "Shift-Tab",
    key: "Shift-Tab",
    lists: TARGET_LISTS,
    from: ["Target", 3],
    items: [
      ["Parent", null],
      ["Child", "Parent"],
      ["Target", null],
    ],
    to: ["Target", 3],
  },
  {
    name: "Enter",
    key: "Enter",
    lists: TARGET_LISTS,
    from: ["Target", 3],
    items: [
      ["Parent", null],
      ["Child", "Parent"],
      ["Tar", "Parent"],
      ["get", "Parent"],
    ],
    to: ["get", 0],
  },
  {
    // The item's words join the item before it, as that item's second paragraph.
    name: "Backspace",
    key: "Backspace",
    lists: TARGET_LISTS,
    from: ["Target", 0],
    items: [
      ["Parent", null],
      ["Child", "Parent"],
    ],
    to: ["Target", 0],
  },
  {
    // The empty item leaves the sublist and follows its parent item.
    name: "Enter on an empty last sub-item",
    key: "Enter",
    lists: {
      bullet: "- Parent\n  - Child\n  -\n",
      numbered: "1. Parent\n   1. Child\n   2.\n",
      task: "- [ ] Parent\n  - [x] Child\n  -\n",
    },
    from: ["", 0],
    items: [
      ["Parent", null],
      ["Child", "Parent"],
      ["", null],
    ],
    to: ["", 0],
  },
  {
    // The empty item leaves the list as an empty paragraph after it.
    name: "Enter on an empty last item",
    key: "Enter",
    lists: {
      bullet: "- Parent\n-\n",
      numbered: "1. Parent\n2.\n",
      task: "- [ ] Parent\n-\n",
    },
    from: ["", 0],
    items: [["Parent", null]],
    to: ["", 0],
  },
  {
    // Enter's input rule turns the item into a task and removes the box from its words.
    name: "Enter after a task box",
    key: "Enter",
    lists: {
      bullet: "- Parent\n- \\[ \\]\n",
      numbered: "1. Parent\n2. \\[ \\]\n",
      task: "- [ ] Parent\n- \\[ \\]\n",
    },
    from: ["[ ]", 3],
    items: [
      ["Parent", null],
      ["", null],
    ],
    to: ["", 0],
  },
];

export function itemsOf(doc: Node): Item[] {
  const items: Item[] = [];
  const walk = (node: Node, parent: string | null): void => {
    node.forEach((child) => {
      if (child.type.name === "list_item") {
        const words = child.firstChild?.textContent ?? "";
        items.push([words, parent]);
        walk(child, words);
      } else {
        walk(child, parent);
      }
    });
  };
  walk(doc, null);
  return items;
}

/** The document without its block ids: a local Redo stamps a block it makes again with a new id. */
function withoutBlockIds(doc: Node): unknown {
  return JSON.parse(
    JSON.stringify(doc.toJSON(), (key, value) => (key === BLOCK_ID_ATTR ? undefined : value))
  );
}

/** The caret's words and offset, as `Caret` gives them, and its place in the document. */
function caretOf(view: EditorView): { words: string; offset: number; at: number } {
  const { $anchor, empty, from } = view.state.selection;
  expect(empty).toBe(true);
  return { words: $anchor.parent.textContent, offset: $anchor.parentOffset, at: from };
}

/** Puts the caret at `offset` in the one textblock that reads `words`. */
function placeCaret(view: EditorView, [words, offset]: Caret): void {
  const at: number[] = [];
  view.state.doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === words) at.push(pos + 1 + offset);
  });
  expect(at).toHaveLength(1);
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at[0])));
}

/**
 * Presses the case's key, then Undo, Redo and Undo, each through `press`, and checks the list and
 * the caret after each: Undo puts the caret back where the key found it, Redo where the key left
 * it, and the second Undo where the first one did.
 */
export function checkListKeyCarets(
  view: EditorView,
  press: (chord: Chord) => void,
  { key, from, items, to }: ListKeyCase
): void {
  placeCaret(view, from);
  const before = withoutBlockIds(view.state.doc);
  const found = caretOf(view);
  press(key);
  expect(itemsOf(view.state.doc)).toEqual(items);
  const left = caretOf(view);
  expect([left.words, left.offset]).toEqual(to);
  const keyed = withoutBlockIds(view.state.doc);
  press("Mod-z");
  expect(withoutBlockIds(view.state.doc)).toEqual(before);
  const undone = caretOf(view);
  expect(undone).toEqual(found);
  press("Mod-Shift-z");
  expect(withoutBlockIds(view.state.doc)).toEqual(keyed);
  expect(caretOf(view)).toEqual(left);
  press("Mod-z");
  expect(withoutBlockIds(view.state.doc)).toEqual(before);
  expect(caretOf(view)).toEqual(undone);
}
