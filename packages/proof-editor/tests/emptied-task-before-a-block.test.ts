import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

import { createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

/** A node as the readers can give it back: its type, a textblock's or code block's text, and the
 *  outline of each child of a container. Attributes are left out: no Markdown reads an emptied
 *  task back as a task, so its `checked` is lost, and spread is not compared. */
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
// held: a code block, a quote or a table, tight and spread, as a list's first or later item, as a
// sub-item under words, in a quote, checked or not. Both writers must keep that block inside the
// item: no block of the item may read back after the list, and the code keeps its text.
for (const seed of [
  "- [ ] X\n  ```\n  c\n  ```\n",
  "- [ ] X\n\n  ```\n  c\n  ```\n",
  "- [x] X\n  ```\n  c\n  ```\n",
  "- [ ] X\n  > q\n",
  "- [ ] X\n\n  | a |\n  | - |\n  | b |\n",
  "- [ ] A\n- [ ] X\n  ```\n  c\n  ```\n",
  "- P\n  - [ ] X\n    > q\n",
  "> - [ ] X\n>   ```\n>   c\n>   ```\n",
]) {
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
        expect(writings.map((saved) => outline(engine.parseMarkdown(saved)))).toEqual([
          outline(shown),
          outline(shown),
        ]);
      },
      { proofMarks: false }
    );
  });
}

// A paragraph after the emptied task's first paragraph: no Markdown keeps the empty paragraph
// before it, so the item reads back opening with `y`, as the Go renderer writes it (`- y`), but `y`
// must stay inside the list.
test("an emptied task keeps the paragraph it holds inside the list", async () => {
  const engine = await createHeadlessProof();
  await withMarksEditor(
    "- [ ] X\n\n  y\n",
    ({ handle, view }) => {
      deleteWord(view, "X");
      const writings = [
        handle.getMarkdown(),
        engine.serializeMarkdown(engine.schema.nodeFromJSON(view.state.doc.toJSON())),
      ];
      expect(writings.map((saved) => outline(engine.parseMarkdown(saved)))).toEqual([
        {
          type: "doc",
          children: [
            { type: "bullet_list", children: [{ type: "list_item", children: ["paragraph:y"] }] },
          ],
        },
        {
          type: "doc",
          children: [
            { type: "bullet_list", children: [{ type: "list_item", children: ["paragraph:y"] }] },
          ],
        },
      ]);
    },
    { proofMarks: false }
  );
});
