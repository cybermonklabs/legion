/**
 * How the editor writes a code span's line endings, held to the rows Go's renderer is held to
 * (`packages/envoy/internal/dispatch/pmdoc/testdata/code-span-lines.json`, which Go's
 * `TestCodeSpanLinesReadBackInTheirParagraph` reads). Each row holds a code value, the markdown each
 * writer writes of the paragraph `a `, or the row's text, and that code in a place, with a paragraph
 * `next` after it where the row says so, and the code's text both readers read that markdown as, or
 * null where a blank line in the code ends the paragraph before any reader reads the span. This writer writes a line ending as a space, a CRLF as one space, before a
 * line one of its `atBreak` patterns matches, before the closing fence after a last line of spaces
 * and tabs, and before a line that opens a directive Go's reader refuses (the root patch of
 * `mdast-util-to-markdown@2.1.2`); Go's writer only where the line changes the paragraph. Here this
 * editor, built with the block schema the document service serves, so that it reads as the strict
 * headless reader (`mode: "strict"` in `src/lib-headless.ts`), which refuses the paragraph lines
 * Go's write path refuses, writes the rows it writes, and reads every row's markdown, Go's bytes
 * among them; Go reads each row's markdown in its own test.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/**
 * `node` as nested `type[child, ...]` text: a text node is its quoted string and a node under
 * marks carries `<mark+mark>`, so a tree reads without its block ids.
 */
function outline(node: ProseMirrorNode): string {
  const marks = node.marks.map((mark) => mark.type.name).join("+");
  const under = marks === "" ? "" : `<${marks}>`;
  if (node.type.name === "text") return `${JSON.stringify(node.text)}${under}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}${under}[${children.join(", ")}]`;
}

const text = (value: string): DocumentJSON => ({ type: "text", text: value });
const code = (value: string): DocumentJSON => ({
  type: "text",
  text: value,
  marks: [{ type: "inlineCode" }],
});
const paragraph = (...content: DocumentJSON[]): DocumentJSON => ({ type: "paragraph", content });
const doc = (...content: DocumentJSON[]): DocumentJSON => ({ type: "doc", content });

const reference: DocumentJSON = { type: "footnote_reference", attrs: { label: "1" } };
const quote = (block: DocumentJSON): DocumentJSON => ({ type: "blockquote", content: [block] });
const list = (...blocks: DocumentJSON[]): DocumentJSON => ({
  type: "ordered_list",
  attrs: { order: 1, spread: false },
  content: [
    {
      type: "list_item",
      attrs: { label: "•", listType: "bullet", spread: false, checked: null },
      content: blocks,
    },
  ],
});
const orderedList = (...blocks: DocumentJSON[]): DocumentJSON => doc(list(...blocks));
const footnote = (block: DocumentJSON): DocumentJSON =>
  doc(paragraph(text("x"), reference), {
    type: "footnote_definition",
    attrs: { label: "1" },
    content: [block],
  });
const footnoteTree = (block: string) =>
  `doc[paragraph["x", footnote_reference[]], footnote_definition[${block}]]`;

/**
 * A place holds a row's paragraph (`holding`) and outlines the tree around the paragraph's outline
 * (`tree`).
 */
interface Place {
  readonly holding: (paragraph: DocumentJSON) => DocumentJSON;
  readonly tree: (paragraph: string) => string;
}

const places: Record<string, Place> = {
  "at the top level": { holding: (p) => doc(p), tree: (p) => `doc[${p}]` },
  "in a quote": { holding: (p) => doc(quote(p)), tree: (p) => `doc[blockquote[${p}]]` },
  "in an ordered list item": {
    holding: (p) => orderedList(p),
    tree: (p) => `doc[ordered_list[list_item[${p}]]]`,
  },
  "in a footnote definition": { holding: footnote, tree: footnoteTree },
  // A list item opens with a paragraph in the Proof schema, so both readers read a quote on the
  // marker's line as an empty paragraph and the quote.
  "in a quote in an ordered list item": {
    holding: (p) => orderedList(paragraph(), quote(p)),
    tree: (p) => `doc[ordered_list[list_item[paragraph[], blockquote[${p}]]]]`,
  },
  "in a quote in a footnote definition": {
    holding: (p) => footnote(quote(p)),
    tree: (p) => footnoteTree(`blockquote[${p}]`),
  },
  "in an ordered list item in a quote": {
    holding: (p) => doc(quote(list(p))),
    tree: (p) => `doc[blockquote[ordered_list[list_item[${p}]]]]`,
  },
};

interface Write {
  readonly place: string;
  readonly by: "go" | "browser" | "both";
  readonly markdown: string;
  readonly code: string | null;
  readonly again?: boolean;
}

interface Row {
  readonly name: string;
  readonly value: string;
  /** The paragraph's text before the code, `a ` where it is absent. */
  readonly text?: string;
  /** Whether a paragraph `next` follows the place's blocks. */
  readonly next?: boolean;
  readonly writes: readonly Write[];
}

const rows: readonly Row[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/code-span-lines.json", import.meta.url),
    "utf8"
  )
).rows;

const writers = {
  go: "as Go writes it",
  browser: "as the editor writes it",
  both: "as both writers write it",
};

const proof = await createHeadlessProof({ blockSchema: serverBlockSchema });

for (const row of rows) {
  const words = row.text ?? "a ";
  for (const write of row.writes) {
    const place = places[write.place];
    test(`${write.place}: ${row.name}, ${writers[write.by]}`, () => {
      expect(place, `a place named ${write.place}`).toBeDefined();
      if (write.by !== "go") {
        const held = place.holding(paragraph(text(words), code(row.value)));
        const tree = row.next
          ? { ...held, content: [...(held.content ?? []), paragraph(text("next"))] }
          : held;
        expect(proof.serializeMarkdown(documentFromJSON(proof.schema, tree))).toBe(write.markdown);
      }
      if (write.code === null) return;
      const read = proof.parseMarkdown(write.markdown);
      const tree = place.tree(
        `paragraph[${JSON.stringify(words)}, ${JSON.stringify(write.code)}<inlineCode>]`
      );
      expect(outline(read)).toBe(row.next ? `${tree.slice(0, -1)}, paragraph["next"]]` : tree);
      if (write.again && write.by !== "go") {
        // What this editor reads back is written again as the same markdown.
        expect(proof.serializeMarkdown(read)).toBe(write.markdown);
      }
    });
  }
}
