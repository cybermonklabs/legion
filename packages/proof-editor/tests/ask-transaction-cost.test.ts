import { expect, test } from "bun:test";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { createKeepUnselectedAskBlocks } from "../src/ask-content-plugin";
import { readingsInOpenAsksPlugin } from "../src/typed-block-views";

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { content: "text*", group: "block" },
    ask: { attrs: { blockId: { default: null } }, content: "paragraph reading?", group: "block" },
    reading: { attrs: { blockId: { default: null } }, content: "text*" },
    text: {},
  },
});

function largeDocument() {
  const paragraph = schema.node("paragraph", null, schema.text("Words"));
  return schema.node("doc", null, [
    ...Array(9_999).fill(paragraph),
    schema.node("ask", { blockId: "open" }, paragraph),
  ]);
}

test("the open-ask filter reads only the blocks changed by one character in 10,000 blocks", () => {
  let visited = 0;
  const state = EditorState.create({
    doc: largeDocument(),
    plugins: [
      readingsInOpenAsksPlugin(
        () => "open",
        () => {
          visited++;
        }
      ),
    ],
  });
  const pos = state.doc.resolve(0).posAtIndex(4_999) + 1;
  const edit = state.tr.insertText("x", pos);
  const after = state.applyTransaction(edit).state;
  expect(after.doc.child(4_999).textContent).toBe("xWords");
  expect(visited).toBeGreaterThan(0);
  expect(visited).toBeLessThanOrEqual(4);
});

test("the broken-ask guard examines only ancestors of an edit among 10,000 blocks", () => {
  let visited = 0;
  const state = EditorState.create({
    doc: largeDocument(),
    plugins: [
      createKeepUnselectedAskBlocks(() => {
        visited++;
      }),
    ],
  });
  const pos = state.doc.resolve(0).posAtIndex(4_999) + 1;
  const edit = state.tr.insertText("x", pos, pos + 1);
  const after = state.applyTransaction(edit).state;
  expect(after.doc.child(4_999).textContent).toBe("xords");
  expect(visited).toBeGreaterThan(0);
  expect(visited).toBeLessThanOrEqual(3);
});
