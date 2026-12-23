import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { blockIdOf } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

const CODE = { markdown: "  ```\n  c\n  ```\n", block: ["code_block", "c"] } as const;
const SUBLIST = { markdown: "  - bar\n", block: ["bullet_list", "bar"] } as const;

function beforeTyping(view: EditorView, data: string): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    cancelable: true,
    data,
    inputType: "insertText",
  });
  view.dispatchEvent(event);
  return event;
}

function selectWords(view: EditorView, from: number, to: number): void {
  const start = 3;
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, start + from, start + to))
  );
}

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
