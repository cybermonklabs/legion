import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";

function outline(node: ProseMirrorNode): string {
  const marks = node.marks.map((mark) => mark.type.name).join("+");
  const suffix = marks === "" ? "" : `<${marks}>`;
  if (node.isText) return `${JSON.stringify(node.text)}${suffix}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}[${children.join(", ")}]`;
}

const proof = await createHeadlessProof();

// A directive can obtain its brace from text after the span's closing backtick. The writer
// must inspect the whole later line, not only the code value, before keeping its line ending.
for (const row of [
  { name: "a brace after the span", after: " {x}", written: "a `b :c` {x}\n", code: "b :c" },
  {
    name: "text without a directive brace",
    after: " tail",
    written: "a `b\n:c` tail\n",
    code: "b\n:c",
  },
]) {
  test(`a code line with ${row.name} remains readable`, () => {
    const tree = documentFromJSON(proof.schema, {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "a " },
            { type: "text", text: "b\n:c", marks: [{ type: "inlineCode" }] },
            { type: "text", text: row.after },
          ],
        },
      ],
    });
    const written = proof.serializeMarkdown(tree);
    const back = proof.parseMarkdown(written);
    expect(outline(back)).toBe(
      `doc[paragraph["a ", ${JSON.stringify(row.code)}<inlineCode>, ${JSON.stringify(row.after)}]]`
    );
    expect(written).toBe(row.written);
  });
}
