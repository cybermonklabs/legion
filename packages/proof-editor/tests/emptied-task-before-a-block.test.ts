import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

import { createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

/** A node as the readers can give it back: its type, a textblock's or code block's text, and the
 *  outline of each child of a container. Attributes are left out: each test compares the items'
 *  checked states on their own (`checkedStates`), and spread is not compared. */
type Outline = string | { readonly type: string; readonly children: readonly Outline[] };

function outline(node: ProseMirrorNode): Outline {
  if (node.isTextblock || node.type.name === "code_block") {
    return `${node.type.name}:${node.textContent}`;
  }
  const children: Outline[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return { type: node.type.name, children };
}

/** The `checked` attribute of each list item of `node`, in document order. */
function checkedStates(node: ProseMirrorNode): unknown[] {
  const states: unknown[] = [];
  node.descendants((child) => {
    if (child.type.name === "list_item") states.push(child.attrs.checked);
  });
  return states;
}

/** Deletes `word` from the first text that holds it, as a person's Backspace over it does. */
function deleteWord(
  view: {
    state: {
      doc: ProseMirrorNode;
      tr: { delete(from: number, to: number): unknown };
    };
    dispatch(tr: unknown): void;
  },
  word: string
): void {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at < 0 && node.isText && node.text?.includes(word)) at = pos + node.text.indexOf(word);
    return at < 0;
  });
  expect(at).toBeGreaterThanOrEqual(0);
  view.dispatch(view.state.tr.delete(at, at + word.length));
}

// A task item whose words a person deletes holds an empty first paragraph and then the block it
// held: a code block, a quote, a table, a sublist or a heading, tight and spread, as a list's
// first or later item, as a sub-item under words, in a quote, checked or not. Both writers must
// keep that block inside the item: no block of the item may read back after the list, and the
// code keeps its text. The task's box cannot stand before such a block, so the item reads back as
// a plain item, and every other item keeps its checked state (`checked`).
for (const [seed, checked] of [
  ["- [ ] X\n  ```\n  c\n  ```\n", [null]],
  ["- [ ] X\n\n  ```\n  c\n  ```\n", [null]],
  ["- [x] X\n  ```\n  c\n  ```\n", [null]],
  ["- [ ] X\n  > q\n", [null]],
  ["- [ ] X\n\n  | a |\n  | - |\n  | b |\n", [null]],
  ["- [ ] A\n- [ ] X\n  ```\n  c\n  ```\n", [false, null]],
  ["- P\n  - [ ] X\n    > q\n", [null, null]],
  ["> - [ ] X\n>   ```\n>   c\n>   ```\n", [null]],
  ["- [x] X\n  - c\n", [null, null]],
  ["- [ ] X\n  ## h\n", [null]],
] as const) {
  test(`an emptied task keeps the block it holds: ${JSON.stringify(seed)}`, async () => {
    const engine = await createHeadlessProof();
    await withMarksEditor(
      seed,
      ({ handle, view }) => {
        deleteWord(view, "X");
        const shown = view.state.doc;
        let emptiedTasks = 0;
        shown.descendants((node) => {
          if (node.type.name === "list_item" && node.attrs.checked !== null) {
            if (node.firstChild?.content.size === 0) emptiedTasks++;
          }
        });
        // The edit left a task whose first paragraph is empty.
        expect(emptiedTasks).toBe(1);
        const writings = [
          handle.getMarkdown(),
          engine.serializeMarkdown(engine.schema.nodeFromJSON(shown.toJSON())),
        ];
        for (const saved of writings) {
          const reopened = engine.parseMarkdown(saved);
          expect(outline(reopened)).toEqual(outline(shown));
          expect(checkedStates(reopened)).toEqual([...checked]);
        }
      },
      { proofMarks: false }
    );
  });
}

// A blank line after the empty link keeps the emptied task's two paragraphs separate, and its box
// stands before the link, so the task keeps its checked state.
test("an emptied task keeps the paragraph it holds inside the list", async () => {
  const engine = await createHeadlessProof();
  for (const [seed, written, checked] of [
    ["- [ ] X\n\n  y\n", "* [ ] []()\n\n  y\n", false],
    ["- [x] X\n\n  y\n", "* [x] []()\n\n  y\n", true],
  ] as const) {
    await withMarksEditor(
      seed,
      ({ handle, view }) => {
        deleteWord(view, "X");
        const writings = [
          handle.getMarkdown(),
          engine.serializeMarkdown(engine.schema.nodeFromJSON(view.state.doc.toJSON())),
        ];
        for (const saved of writings) {
          expect(saved).toBe(written);
          const reopened = engine.parseMarkdown(saved);
          expect(outline(reopened)).toEqual({
            type: "doc",
            children: [
              {
                type: "bullet_list",
                children: [{ type: "list_item", children: ["paragraph:", "paragraph:y"] }],
              },
            ],
          });
          expect(checkedStates(reopened)).toEqual([checked]);
        }
      },
      { proofMarks: false }
    );
  }
});

// An empty second paragraph makes the task's first paragraph come before a paragraph too, so the
// task keeps its box, every empty paragraph is an empty link of its own, and a block after them
// stays in the item.
test("an emptied task keeps its box before a second empty paragraph and the block after it", async () => {
  const engine = await createHeadlessProof();
  for (const [seed, written, children, checked] of [
    ["- [ ] X\n\n  Y\n", "* [ ] []()\n\n  []()\n", ["paragraph:", "paragraph:"], false],
    [
      "- [x] X\n\n  Y\n\n  ```\n  c\n  ```\n",
      "* [x] []()\n\n  []()\n\n  ```\n  c\n  ```\n",
      ["paragraph:", "paragraph:", "code_block:c"],
      true,
    ],
  ] as const) {
    await withMarksEditor(
      seed,
      ({ handle, view }) => {
        deleteWord(view, "X");
        deleteWord(view, "Y");
        const writings = [
          handle.getMarkdown(),
          engine.serializeMarkdown(engine.schema.nodeFromJSON(view.state.doc.toJSON())),
        ];
        for (const saved of writings) {
          expect(saved).toBe(written);
          const reopened = engine.parseMarkdown(saved);
          expect(outline(reopened)).toEqual({
            type: "doc",
            children: [
              { type: "bullet_list", children: [{ type: "list_item", children: [...children] }] },
            ],
          });
          expect(checkedStates(reopened)).toEqual([checked]);
        }
      },
      { proofMarks: false }
    );
  }
});
