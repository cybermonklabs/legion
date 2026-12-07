/**
 * A hard break right before inline HTML, as both of this package's writers write it
 * (`src/hard-break-before-html.ts`): a backslash, a line ending, then the HTML, four spaces in
 * where the HTML would open a block of HTML of types 1 to 6 at the start of the line, as the Go
 * renderer writes it. Before, remark-stringify wrote `x\ <!-- c -->`, which reads back as the text
 * `x\ ` and no break.
 *
 * The trees: a paragraph of the text `x`, a hard break and inline HTML, at the top level, in a
 * bullet list item and in a quote. With `<i>a</i>` (a complete tag, type 7) the tree is what the
 * headless engine reads `x\` and `<i>a</i>` on the next line as; with `<!-- c -->` (type 2) and
 * `<div>` (type 6) it is that tree with its first HTML node's value replaced and the nodes after it
 * removed. Each writer must write exactly the markdown of its row, the two the same bytes, and the
 * headless engine must read that back as the tree. A bullet list writes back with remark's `*`.
 */

import { expect, test } from "bun:test";

import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

type NodeJson = {
  readonly type: string;
  readonly attrs?: Readonly<Record<string, unknown>>;
  readonly content?: readonly NodeJson[];
  readonly text?: string;
};

/** `node` without the block ids, which each parse mints afresh. */
function withoutBlockIds(node: NodeJson): NodeJson {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

/** The inline nodes of the paragraph `node` holds, at any depth, each as its type and its text or
 *  HTML value. */
function inlines(node: NodeJson): string[] {
  if (node.type === "paragraph") {
    return (node.content ?? []).map((child) =>
      [child.type, child.text ?? child.attrs?.value].filter((part) => part !== undefined).join(" ")
    );
  }
  return (node.content ?? []).flatMap(inlines);
}

/** `node` with its paragraph's first inline HTML node holding `value`, and no node after it. */
function withHtml(node: NodeJson, value: string): NodeJson {
  const content = node.content ?? [];
  const at = content.findIndex((child) => child.type === "html");
  if (at === -1) return { ...node, content: content.map((child) => withHtml(child, value)) };
  const html = content[at];
  return {
    ...node,
    content: [...content.slice(0, at), { ...html, attrs: { ...html.attrs, value } }],
  };
}

/** Where the paragraph stands, and the markdown whose reading is its tree with `<i>a</i>`. */
const containers = {
  "at the top level": "x\\\n<i>a</i>\n",
  "in a bullet list item": "- x\\\n  <i>a</i>\n",
  "in a quote": "> x\\\n> <i>a</i>\n",
} as const;

const rows: readonly (readonly [html: string, where: keyof typeof containers, written: string])[] =
  [
    ["<i>a</i>", "at the top level", "x\\\n<i>a</i>\n"],
    ["<!-- c -->", "at the top level", "x\\\n    <!-- c -->\n"],
    ["<div>", "at the top level", "x\\\n    <div>\n"],
    ["<i>a</i>", "in a bullet list item", "* x\\\n  <i>a</i>\n"],
    ["<!-- c -->", "in a bullet list item", "* x\\\n      <!-- c -->\n"],
    ["<div>", "in a bullet list item", "* x\\\n      <div>\n"],
    ["<i>a</i>", "in a quote", "> x\\\n> <i>a</i>\n"],
    ["<!-- c -->", "in a quote", "> x\\\n>     <!-- c -->\n"],
    ["<div>", "in a quote", "> x\\\n>     <div>\n"],
  ];

for (const [html, where, written] of rows) {
  test(`both writers keep a hard break before ${html} ${where}`, async () => {
    const engine = await createHeadlessProof();
    const read = engine.parseMarkdown(containers[where]).toJSON() as NodeJson;
    expect(inlines(read)).toEqual(["text x", "hardbreak", "html <i>", "text a", "html </i>"]);
    const tree = html === "<i>a</i>" ? read : withHtml(read, html);
    const doc = engine.schema.nodeFromJSON(tree);

    // The headless engine's writer, then the live editor's.
    const headless = engine.serializeMarkdown(doc);
    expect(headless).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);
    expect(live).toBe(headless);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as NodeJson)).toEqual(
      withoutBlockIds(tree)
    );
  });
}
