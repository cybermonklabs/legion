import { beforeAll, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection } from "@milkdown/kit/prose/state";
import { dropPoint } from "@milkdown/kit/prose/transform";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { pictureMove } from "../src/picture-move";
import { serverBlockSchema } from "./block-schema-fixture";

// The rows of the editor picture state table that read a press's move alone (P8-P11, P13-P15);
// Dispatch's `web/src/features/doc/picture-view.test.ts` holds the rows that press a picture's
// controls in an editor. Each row parses its document with the server's block schema, the GFM
// preset's tables and the commonmark lists, quotes and headings, and reads its picture back as
// the editor's serializer writes it.
let proof: HeadlessProofEditor;
beforeAll(async () => {
  proof = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

const SRC = "https://example.test/x.png";
const PICTURE = `![x](${SRC})`;

function stateOf(markdown: string): EditorState {
  return EditorState.create({ doc: proof.parseMarkdown(markdown) });
}

/** The position of the one picture of `doc` whose address is `src`. */
function pictureAt(doc: ProseMirrorNode, src = SRC): number {
  const found: number[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name === "image" && node.attrs.src === src) found.push(pos);
  });
  if (found.length !== 1) throw new Error(`${found.length} pictures of ${src} in ${doc}`);
  return found[0] ?? -1;
}

/** Where the textblock that reads `text` starts and ends. */
function block(doc: ProseMirrorNode, text: string): { end: number; start: number } {
  let found: { end: number; start: number } | undefined;
  doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === text)
      found = { end: pos + node.nodeSize, start: pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no block reads "${text}" in ${doc}`);
  return found;
}

/** The document ProseMirror's own drop builds for a drag of the picture at `pos` let go at
 *  `boundary` (prosemirror-view 1.42.3, `handleDrop` in `src/input.ts`): the dragged node
 *  selection deleted, then the dragged slice put at the drop point found for `boundary`, mapped
 *  past the deletion. Its `replaceRangeWith` for a slice of one node is this `replaceRange` for an
 *  inline node. */
function dropped(state: EditorState, pos: number, boundary: number): ProseMirrorNode {
  const selection = NodeSelection.create(state.doc, pos);
  const slice = selection.content();
  const tr = state.tr.setSelection(selection);
  tr.deleteSelection();
  const at = tr.mapping.map(dropPoint(state.doc, boundary, slice) ?? boundary);
  tr.replaceRange(at, at, slice);
  return tr.doc;
}

/** A node as its blocks' types and words, so a row reads as the document's outline: a textblock is
 *  `type: words` with each picture as `[picture]`, a container its type and its children. */
function outline(node: ProseMirrorNode): unknown {
  if (node.isTextblock) {
    const words: string[] = [];
    node.forEach((child) => {
      words.push(child.type.name === "image" ? "[picture]" : child.textContent);
    });
    return `${node.type.name}: ${words.join("")}`;
  }
  const children: unknown[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return [node.type.name, ...children];
}

/** Presses Move up (`-1`) or Move down (`1`) on the picture at `pos`, and checks what every press
 *  keeps: the same `image` node at the new place, and its line written once as it was. */
function press(state: EditorState, pos: number, direction: -1 | 1, line = PICTURE) {
  const move = pictureMove(state, pos, direction);
  if (move === undefined) throw new Error(`no move ${direction} of the picture at ${pos}`);
  const next = state.apply(move.tr);
  expect(next.doc.nodeAt(move.newImagePos)?.toJSON()).toEqual(state.doc.nodeAt(pos)?.toJSON());
  expect(proof.serializeMarkdown(next.doc).split(line)).toHaveLength(2);
  return { doc: next.doc, pos: move.newImagePos, state: next, tr: move.tr };
}

test("P8: a heading holding only a picture passes the paragraph before it and the one after it, and stays in place, empty", () => {
  const markdown = `Above\n\n# ${PICTURE}\n\nBelow`;

  const up = stateOf(markdown);
  const upMoved = press(up, pictureAt(up.doc), -1);
  expect(outline(upMoved.doc)).toEqual([
    "doc",
    "paragraph: [picture]",
    "paragraph: Above",
    "heading: ",
    "paragraph: Below",
  ]);
  expect(upMoved.doc.toJSON()).toEqual(dropped(up, pictureAt(up.doc), 0).toJSON());

  const down = stateOf(markdown);
  const downMoved = press(down, pictureAt(down.doc), 1);
  expect(outline(downMoved.doc)).toEqual([
    "doc",
    "paragraph: Above",
    "heading: ",
    "paragraph: Below",
    "paragraph: [picture]",
  ]);
  expect(downMoved.doc.toJSON()).toEqual(
    dropped(down, pictureAt(down.doc), down.doc.content.size).toJSON()
  );
});

test("P9: a picture first in a quote passes the paragraph before the quote, which keeps an empty first paragraph", () => {
  const state = stateOf(`Above\n\n> ${PICTURE}\n>\n> Quoted`);
  const pos = pictureAt(state.doc);

  const moved = press(state, pos, -1);
  expect(outline(moved.doc)).toEqual([
    "doc",
    "paragraph: [picture]",
    "paragraph: Above",
    ["blockquote", "paragraph: ", "paragraph: Quoted"],
  ]);
  expect(moved.doc.toJSON()).toEqual(dropped(state, pos, 0).toJSON());
});

test("P10: a picture in a list item passes the next item's words down, and back up, inside that item", () => {
  const state = stateOf(`- ${PICTURE}\n- Next`);
  const pos = pictureAt(state.doc);

  const down = press(state, pos, 1);
  expect(outline(down.doc)).toEqual([
    "doc",
    [
      "bullet_list",
      ["list_item", "paragraph: "],
      ["list_item", "paragraph: Next", "paragraph: [picture]"],
    ],
  ]);
  expect(down.doc.toJSON()).toEqual(dropped(state, pos, block(state.doc, "Next").end).toJSON());

  const up = press(down.state, down.pos, -1);
  expect(outline(up.doc)).toEqual([
    "doc",
    [
      "bullet_list",
      ["list_item", "paragraph: "],
      ["list_item", "paragraph: [picture]", "paragraph: Next", "paragraph: "],
    ],
  ]);
  expect(up.doc.toJSON()).toEqual(
    dropped(down.state, down.pos, block(down.doc, "Next").start).toJSON()
  );
});

test("P11: an ask a concurrent edit broke stops no move beside it, a press passes it whole, and it stays as it is", () => {
  // The ask the concurrent edit of `packages/proof-editor/tests/ask-concurrent-edit.test.ts`
  // leaves: an image-only paragraph after its option list, which its content rule refuses.
  const parsed = proof.parseMarkdown(
    `Intro\n\n${PICTURE}\n\nNext\n\n:::ask{#a1}\nWhich one?\n\n- Option A\n:::\n`
  );
  const askIndex = parsed.childCount - 1;
  const ask = parsed.child(askIndex);
  expect(ask.type.name).toBe("ask");
  const { schema } = proof;
  const imageOnly = schema.nodes.paragraph?.create(null, [
    schema.nodes.image?.create({ alt: "alt", src: "https://example.com/x.png" }) ?? [],
  ]);
  if (imageOnly === undefined) throw new Error("the schema has no paragraph");
  const broken = ask.copy(ask.content.addToEnd(imageOnly));
  expect(broken.type.contentMatch.matchFragment(broken.content)?.validEnd ?? false).toBe(false);
  expect(broken.attrs.blockId).toBe("a1");
  const state = EditorState.create({
    doc: parsed.copy(parsed.content.replaceChild(askIndex, broken)),
  });
  // What the picture's controls read after each press: both ways, neither throwing.
  const both = (at: EditorState, pos: number) =>
    ([-1, 1] as const).map((direction) => pictureMove(at, pos, direction) !== undefined);
  // The types of the nodes of `doc` that carry the ask's block id.
  const withAskId = (doc: ProseMirrorNode) => {
    const types: string[] = [];
    doc.descendants((node) => {
      if (node.attrs.blockId === broken.attrs.blockId) types.push(node.type.name);
    });
    return types;
  };

  // The broken ask as it stands in every document of the row.
  const brokenOutline = [
    "ask",
    "paragraph: Which one?",
    ["bullet_list", ["list_item", "paragraph: Option A"]],
    "paragraph: [picture]",
  ];

  expect(both(state, pictureAt(state.doc))).toEqual([true, true]);
  const down = press(state, pictureAt(state.doc), 1);
  expect(outline(down.doc)).toEqual([
    "doc",
    "paragraph: Intro",
    "paragraph: ",
    "paragraph: Next",
    "paragraph: [picture]",
    brokenOutline,
  ]);
  expect(down.doc.lastChild?.eq(broken)).toBe(true);
  expect(() => both(down.state, down.pos)).not.toThrow();

  const up = press(down.state, down.pos, -1);
  expect(outline(up.doc)).toEqual([
    "doc",
    "paragraph: Intro",
    "paragraph: ",
    "paragraph: [picture]",
    "paragraph: Next",
    "paragraph: ",
    brokenOutline,
  ]);
  expect(up.doc.lastChild?.eq(broken)).toBe(true);
  expect(() => both(up.state, up.pos)).not.toThrow();

  // From just before the broken ask, Down passes the whole ask to the boundary after it, since no
  // gap inside an ask its content rule refuses is a boundary; Up from there passes it back. Each
  // press writes the picture's line once, as it was (`press`).
  const past = press(down.state, down.pos, 1);
  expect(outline(past.doc)).toEqual([
    "doc",
    "paragraph: Intro",
    "paragraph: ",
    "paragraph: Next",
    "paragraph: ",
    brokenOutline,
    "paragraph: [picture]",
  ]);
  expect(past.doc.child(4).eq(broken)).toBe(true);
  expect(withAskId(past.doc)).toEqual(["ask"]);
  expect(past.doc.toJSON()).toEqual(dropped(down.state, down.pos, down.doc.content.size).toJSON());
  expect(() => both(past.state, past.pos)).not.toThrow();

  const back = press(past.state, past.pos, -1);
  expect(outline(back.doc)).toEqual([
    "doc",
    "paragraph: Intro",
    "paragraph: ",
    "paragraph: Next",
    "paragraph: ",
    "paragraph: [picture]",
    brokenOutline,
    "paragraph: ",
  ]);
  expect(back.doc.child(5).eq(broken)).toBe(true);
  expect(withAskId(back.doc)).toEqual(["ask"]);
  expect(back.doc.toJSON()).toEqual(
    dropped(past.state, past.pos, block(past.doc, "Which one?").start - 1).toJSON()
  );
  expect(() => both(back.state, back.pos)).not.toThrow();
});

test("P13: a picture after a table passes the whole table up, every cell as it was", () => {
  const state = stateOf(`Above\n\n| a | b |\n| --- | --- |\n| c | d |\n\n${PICTURE}`);
  const table = state.doc.child(1);
  expect(table.type.name).toBe("table");
  const pos = pictureAt(state.doc);

  const moved = press(state, pos, -1);
  expect(outline(moved.doc)).toEqual([
    "doc",
    "paragraph: Above",
    "paragraph: [picture]",
    [
      "table",
      ["table_header_row", ["table_header", "paragraph: a"], ["table_header", "paragraph: b"]],
      ["table_row", ["table_cell", "paragraph: c"], ["table_cell", "paragraph: d"]],
    ],
    "paragraph: ",
  ]);
  expect(moved.doc.child(2).eq(table)).toBe(true);
  expect(moved.doc.toJSON()).toEqual(dropped(state, pos, block(state.doc, "Above").end).toJSON());
});

test("P14: a picture alone in the first cell of a table that starts the document leaves by Up for the gap before the table, and Up is then held", () => {
  const state = stateOf(`| ${PICTURE} | b |\n| --- | --- |\n| c | d |\n\nAfter`);
  const pos = pictureAt(state.doc);

  const moved = press(state, pos, -1);
  expect(outline(moved.doc)).toEqual([
    "doc",
    "paragraph: [picture]",
    [
      "table",
      ["table_header_row", ["table_header", "paragraph: "], ["table_header", "paragraph: b"]],
      ["table_row", ["table_cell", "paragraph: c"], ["table_cell", "paragraph: d"]],
    ],
    "paragraph: After",
  ]);
  const table = state.doc.child(0);
  expect(moved.doc.child(1).child(0).child(1).eq(table.child(0).child(1))).toBe(true);
  expect(moved.doc.child(1).child(1).eq(table.child(1))).toBe(true);
  expect(moved.doc.toJSON()).toEqual(dropped(state, pos, 0).toJSON());
  expect(pictureMove(moved.state, moved.pos, -1)).toBeUndefined();
});

test("P15: a picture alone in the last cell of a table that ends the document leaves by Down for the gap after the table, and Down is then held", () => {
  const state = stateOf(`Before\n\n| a | b |\n| --- | --- |\n| c | ${PICTURE} |`);
  const pos = pictureAt(state.doc);

  const moved = press(state, pos, 1);
  expect(outline(moved.doc)).toEqual([
    "doc",
    "paragraph: Before",
    [
      "table",
      ["table_header_row", ["table_header", "paragraph: a"], ["table_header", "paragraph: b"]],
      ["table_row", ["table_cell", "paragraph: c"], ["table_cell", "paragraph: "]],
    ],
    "paragraph: [picture]",
  ]);
  expect(moved.doc.toJSON()).toEqual(dropped(state, pos, state.doc.content.size).toJSON());
  expect(pictureMove(moved.state, moved.pos, 1)).toBeUndefined();
});
