import { expect, spyOn, test } from "bun:test";
import { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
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

/** Runs `run` and counts the nodes that every `nodesBetween` walk visits meanwhile, those of
 *  `descendants` among them. */
function countWalkedNodes(run: () => void): number {
  const nodesBetween = ProseMirrorNode.prototype.nodesBetween;
  let walked = 0;
  const walk = spyOn(ProseMirrorNode.prototype, "nodesBetween").mockImplementation(function (
    this: ProseMirrorNode,
    from,
    to,
    visit,
    startPos
  ) {
    nodesBetween.call(
      this,
      from,
      to,
      (node, pos, parent, index) => {
        walked++;
        return visit(node, pos, parent, index);
      },
      startPos
    );
  });
  try {
    run();
  } finally {
    walk.mockRestore();
  }
  return walked;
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

test("the open-ask filter takes a pasted copy of an open ask with its reading, and refuses a reading no ask held", () => {
  const ask = (reading: string) =>
    schema.node("ask", { blockId: "open" }, [
      schema.node("paragraph", null, schema.text("Ship it?")),
      schema.node("reading", { blockId: reading }, schema.text("Read as now.")),
    ]);
  const paragraph = schema.node("paragraph", null, schema.text("Words"));
  const state = EditorState.create({
    doc: schema.node("doc", null, [ask("r1"), paragraph, paragraph]),
    plugins: [readingsInOpenAsksPlugin(() => "open")],
  });
  const paste = (copy: ProseMirrorNode) =>
    state.applyTransaction(state.tr.insert(state.doc.content.size, copy)).state.doc.childCount;
  // A pasted copy keeps its blocks' ids until the editor mints new ones, so its reading is one
  // the old document held, in a block the paste did not change.
  expect(paste(ask("r1"))).toBe(4);
  // A refused paste leaves the document as it was.
  expect(paste(ask("r2"))).toBe(3);
});

test("the broken-ask guard examines only ancestors of an edit among 10,000 blocks", () => {
  let ancestors = 0;
  const state = EditorState.create({
    doc: largeDocument(),
    plugins: [
      createKeepUnselectedAskBlocks(() => {
        ancestors++;
      }),
    ],
  });
  const pos = state.doc.resolve(0).posAtIndex(4_999) + 1;
  const edit = state.tr.insertText("x", pos, pos + 1);
  let after = state;
  // The ancestors the guard reads count, and so does every node any walk of the guard visits.
  const walked = countWalkedNodes(() => {
    after = state.applyTransaction(edit).state;
  });
  expect(after.doc.child(4_999).textContent).toBe("xords");
  expect(ancestors).toBeGreaterThan(0);
  expect(ancestors).toBeLessThanOrEqual(3);
  expect(walked).toBeLessThanOrEqual(3);
});
