/**
 * The instruction atom, `<?>`: one html node of those three bytes right before an empty link,
 * `[]()`, or where no `?>` follows it in its block, and the start of a processing instruction that
 * runs to that `?>` otherwise, as Go's reader reads it (`instructionAtom` in
 * packages/envoy/internal/dispatch/pmdoc/raw_html.go) and the engine reads it through the
 * micromark-core-commonmark patch's html-text. Both writers write the empty link right after an
 * html node of value `<?>` where its paragraph, heading or table cell writes a `?>` after it
 * (`src/instruction-atom.ts`), as the Go renderer does (`separateInstructionAtoms`), so the html
 * node `<?>` and then the text `?>` read back as those two nodes, apart from the one html node
 * `<?>?>`.
 *
 * The writer rows: trees holding such nodes at the top level, in a list item, in a heading of
 * level 3 and in a table cell, before text, inline code and a link that write a `?>`, and before
 * text that writes none. Each writer must write exactly the markdown of its row, the two the same
 * bytes, and the headless engine must read that back as the tree. The reader rows: the patch's
 * readings of markdown no writer of this package writes differently, an unquoted attribute value
 * holding a `/` among them, which CommonMark and Go's reader read as one tag.
 */

import { expect, test } from "bun:test";

import type { DocumentJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

/** `node` without the block ids, which each parse mints afresh. */
function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

/** Each inline node of the first textblock of `node`, as its type and its text or HTML value. */
function inlines(node: DocumentJSON): string[] {
  if (node.type === "paragraph" || node.type === "heading") {
    return (node.content ?? []).map((child) =>
      [child.type, child.text ?? child.attrs?.value].filter((part) => part !== undefined).join(" ")
    );
  }
  for (const child of node.content ?? []) {
    const found = inlines(child);
    if (found.length > 0) return found;
  }
  return [];
}

const html = (value: string): DocumentJSON => ({ type: "html", attrs: { value } });
const text = (value: string, marks?: DocumentJSON["marks"]): DocumentJSON => ({
  type: "text",
  text: value,
  ...(marks === undefined ? {} : { marks }),
});
const paragraph = (...content: DocumentJSON[]): DocumentJSON => ({ type: "paragraph", content });
const doc = (...content: DocumentJSON[]): DocumentJSON => ({ type: "doc", content });

/** Each row: what the tree holds, the tree, and what both writers write. */
const writerRows: readonly (readonly [name: string, tree: DocumentJSON, written: string])[] = [
  [
    "the html node <?> and then the text ?> opening a paragraph",
    doc(paragraph(html("<?>"), text("?>"))),
    "[]()<?>[]()?>\n",
  ],
  ["the html node <?>?>", doc(paragraph(text("a "), html("<?>?>"), text(" b"))), "a <?>?> b\n"],
  [
    "<?> before text that writes ?> later",
    doc(paragraph(text("a "), html("<?>"), text(" b ?>"))),
    "a <?>[]() b ?>\n",
  ],
  [
    "<?> before text that writes no ?>",
    doc(paragraph(text("a "), html("<?>"), text(" b"))),
    "a <?> b\n",
  ],
  [
    "two <?> before text that writes no ?>",
    doc(paragraph(text("a "), html("<?>"), text(" x "), html("<?>"), text(" y"))),
    "a <?>[]() x <?> y\n",
  ],
  [
    "two <?> before text that writes ?>",
    doc(paragraph(text("a "), html("<?>"), text(" x "), html("<?>"), text(" y ?>"))),
    "a <?>[]() x <?>[]() y ?>\n",
  ],
  [
    "<?> before inline code that writes ?>",
    doc(paragraph(text("a "), html("<?>"), text(" "), text("?>", [{ type: "inlineCode" }]))),
    "a <?>[]() `?>`\n",
  ],
  [
    "<?> before a link whose address writes ?>",
    doc(
      paragraph(
        text("a "),
        html("<?>"),
        text(" "),
        text("x", [{ type: "link", attrs: { href: "https://a.b/?>" } }])
      )
    ),
    "a <?>[]() [x](https://a.b/?>)\n",
  ],
  [
    "<?> before text that writes ?> in a bullet list item",
    doc({
      type: "bullet_list",
      content: [
        {
          type: "list_item",
          attrs: { spread: false },
          content: [paragraph(text("a "), html("<?>"), text(" b ?>"))],
        },
      ],
    }),
    "* a <?>[]() b ?>\n",
  ],
  [
    "<?> before text that writes ?> in a heading of level 3",
    doc({
      type: "heading",
      attrs: { level: 3 },
      content: [text("a "), html("<?>"), text(" b ?>")],
    }),
    "### a <?>[]() b ?>\n",
  ],
];

for (const [name, tree, written] of writerRows) {
  test(`both writers write ${name} as ${JSON.stringify(written)}`, async () => {
    const engine = await createHeadlessProof();
    const node = engine.schema.nodeFromJSON(tree);
    const full = node.toJSON() as DocumentJSON;

    expect(engine.serializeMarkdown(node)).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(full);
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(full)
    );
  });
}

test("both writers write the empty link after <?> in a table cell whose text writes ?>", async () => {
  const engine = await createHeadlessProof();
  const read = engine.parseMarkdown("| h |\n| - |\n| a <?>[]() b ?> |\n").toJSON() as DocumentJSON;
  const cell = read.content?.[0]?.content?.[1]?.content?.[0];
  expect(cell?.type).toBe("table_cell");
  expect(inlines(cell as DocumentJSON)).toEqual(["text a ", "html <?>", "text  b ?>"]);
  const node = engine.schema.nodeFromJSON(read);

  const headless = engine.serializeMarkdown(node);
  expect(headless).toContain("| a <?>[]() b ?> |");
  let live: string | undefined;
  await withMarksEditor(
    "",
    ({ handle }) => {
      handle.setDocumentJSON(read);
      live = handle.getMarkdown();
    },
    { proofMarks: false }
  );
  expect(live).toBe(headless);
  expect(withoutBlockIds(engine.parseMarkdown(headless).toJSON() as DocumentJSON)).toEqual(
    withoutBlockIds(read)
  );
});

/** Each row: markdown, and the inline nodes the engine reads its paragraph as. */
const readerRows: readonly (readonly [markdown: string, read: readonly string[]])[] = [
  ["a <?> b", ["text a ", "html <?>", "text  b"]],
  ["a <?>[]() b ?> c", ["text a ", "html <?>", "text  b ?> c"]],
  ["a <?>?> b", ["text a ", "html <?>?>", "text  b"]],
  ["a <?> b ?> c", ["text a ", "html <?> b ?>", "text  c"]],
  ["a <? b ?> c <?> d", ["text a ", "html <? b ?>", "text  c ", "html <?>", "text  d"]],
  ["[]()<?>", ["html <?>"]],
  ["[]()<a href=/docs/x>", ["html <a href=/docs/x>"]],
  ["a <div class=a/b> c", ["text a ", "html <div class=a/b>", "text  c"]],
  ["a <iframe src=//x.test/e> c", ["text a ", "html <iframe src=//x.test/e>", "text  c"]],
];

for (const [markdown, read] of readerRows) {
  test(`the engine reads ${JSON.stringify(markdown)} as Go's reader does`, async () => {
    const engine = await createHeadlessProof();
    expect(inlines(engine.parseMarkdown(`${markdown}\n`).toJSON() as DocumentJSON)).toEqual([
      ...read,
    ]);
  });
}
