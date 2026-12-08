/**
 * A code span whose text ends with a line ending is written with its closing backticks at the
 * start of the line after it. Where the span is closed with three backticks or more, as code
 * holding a backtick and two backticks in a row needs, that line is a fence: the reader opens a
 * fenced code block on it, which ends the paragraph with the span unclosed and takes every block
 * after it into the code block. The closing backticks are the text after that line ending as it is
 * written, which the writer's backtick `atBreak` pattern matches, so the span must read back whole
 * in its paragraph and its container, with that line ending kept or written as a space, and the
 * block after it must stay a block of its own (Go's
 * `TestCodeSpanEndingInALineEndingReadsBackInItsParagraph` holds its writer to the same).
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";

/** `node` as nested `type[child, ...]` text, a text node as its quoted string with `<marks>`. */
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

const places = [
  { name: "at the top level", holding: (p: DocumentJSON) => p, tree: (p: string) => p },
  {
    name: "in a quote",
    holding: (p: DocumentJSON): DocumentJSON => ({ type: "blockquote", content: [p] }),
    tree: (p: string) => `blockquote[${p}]`,
  },
];

const proof = await createHeadlessProof();

for (const value of ["`a``\n", "`a``\r\n"]) {
  for (const place of places) {
    test(`${place.name}: ${JSON.stringify(value)} reads back in its paragraph, and the block after it stays a paragraph`, () => {
      const tree: DocumentJSON = {
        type: "doc",
        content: [place.holding(paragraph(text("a "), code(value))), paragraph(text("next"))],
      };
      const written = proof.serializeMarkdown(documentFromJSON(proof.schema, tree));
      const read = outline(proof.parseMarkdown(written));
      const joined = `${value.replace(/[\r\n]+$/, "")} `;
      const wanted = [value, joined].map(
        (reads) =>
          `doc[${place.tree(`paragraph["a ", ${JSON.stringify(reads)}<inlineCode>]`)}, paragraph["next"]]`
      );
      expect(wanted, `${JSON.stringify(written)} reads back as ${read}`).toContain(read);
    });
  }
}
