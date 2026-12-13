import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { blockIdOf } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

// A task item draws its paragraphs inline, after its box. Over a selection of all of such a
// paragraph's words, Chromium's own edit of a key typed over them merges the block under them
// into the paragraph, so the editor types that key's text itself and prevents the browser's edit.
// happy-dom makes no edit of its own: a `beforeinput` that no handler takes leaves the document as
// it was, where the browser would make its own edit.

/** A code block under an item's words, inside the item, and the block it reads as. */
const CODE = { markdown: "  ```\n  c\n  ```\n", block: ["code_block", "c"] } as const;
/** A sublist under an item's words, and the block it reads as. */
const SUBLIST = { markdown: "  - bar\n", block: ["bullet_list", "bar"] } as const;

/**
 * Offers `view` the cancellable `beforeinput` a browser sends for a key typed over the selection,
 * before it edits the selection itself: to every `handleDOMEvents.beforeinput` the editor
 * installs, then to ProseMirror's own handler where none takes it (`view.dispatchEvent`). The
 * browser makes its own edit unless one prevented it.
 */
function beforeTyping(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.dispatchEvent(event);
  return event;
}

/** Selects the characters `from` to `to` of the words of the document's one list item. */
function selectWords(view: EditorView, from: number, to: number): void {
  // The words start after the opening tokens of the list, the item and the paragraph.
  const start = 3;
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, start + from, start + to))
  );
}

/** The document's one list item, as the test compares it: its box, and each of its blocks' type,
 *  text and block id. */
function onlyItem(doc: ProseMirrorNode): {
  checked: unknown;
  blocks: [string, string, string | null][];
} {
  expect(doc.childCount).toBe(1);
  const list = doc.child(0);
  expect([list.type.name, list.childCount]).toEqual(["bullet_list", 1]);
  const item = list.child(0);
  return {
    checked: item.attrs.checked,
    blocks: item.content.content.map((block) => [
      block.type.name,
      block.textContent,
      blockIdOf(block),
    ]),
  };
}

for (const [box, checked, under] of [
  ["[ ]", false, CODE],
  ["[x]", true, CODE],
  ["[ ]", false, SUBLIST],
] as const) {
  test(`a space typed over all of a task's words replaces them, keeping the box and the ${under.block[0]} under them in the item: ${box}`, async () => {
    await withMarksEditor(`- ${box} foo\n${under.markdown}`, ({ view }) => {
      const seeded = onlyItem(view.state.doc);
      const [[, , wordsId], [, , underId]] = seeded.blocks;
      expect(seeded).toEqual({
        checked,
        blocks: [
          ["paragraph", "foo", wordsId],
          [...under.block, underId],
        ],
      });
      expect(wordsId).not.toBeNull();

      selectWords(view, 0, "foo".length);
      expect(beforeTyping(view, " ").defaultPrevented).toBe(true);
      expect(onlyItem(view.state.doc)).toEqual({
        checked,
        blocks: [
          ["paragraph", " ", wordsId],
          [...under.block, underId],
        ],
      });
    });
  });
}
