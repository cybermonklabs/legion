/**
 * A no-break space is text before a typed-looking opener, not tokenizer indentation. Both
 * writers keep these code-span bytes even at the 32-typed-block bound; the strict reader must
 * keep them too, while still refusing a real 33rd opener.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";

// Reuse the corpus's fence lengths, ids and attributes instead of copying its large shape.
const corpus = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/typed-blocks-nested-32-deep.md",
    import.meta.url
  ),
  "utf8"
);
const [before, after] = corpus.split("\n\n")[1].split("\na\n");
const openings = before.split("\n");
const closings = after.split("\n");
const atDepth = (depth: number, paragraph: string): string =>
  `${openings.slice(32 - depth).join("\n")}\n${paragraph}${closings.slice(0, depth).join("\n")}\n`;

function nestedCode(depth: number, value: string): DocumentJSON {
  let node: DocumentJSON = {
    attrs: { blockId: "paragraph" },
    type: "paragraph",
    content: [
      { type: "text", text: "a " },
      { type: "text", text: value, marks: [{ type: "inlineCode" }] },
    ],
  };
  for (let level = 32; level > 32 - depth; level--) {
    node = {
      type: "callout",
      attrs: { blockId: `n${level}`, kind: "note", title: "T" },
      content: [node],
    };
  }
  return { type: "doc", content: [node] };
}

const proof = await createHeadlessProof({
  blockSchema: serverBlockSchema,
  blockId: () => "paragraph",
});

for (const row of [
  {
    depth: 31,
    value: "b\n\u00a0:::requirement{#r}\n  |",
    paragraph: "a `b\n\u00a0:::requirement{#r}\n  |`\n",
  },
  {
    depth: 32,
    value: "b\n\u00a0:::requirement{#r}\n  |",
    paragraph: "a `b\n\u00a0:::requirement{#r}\n  |`\n",
  },
]) {
  test(`a no-break-space-led typed-looking code line keeps its literal bytes inside ${row.depth} typed blocks`, () => {
    expect(openings).toHaveLength(32);
    expect(closings).toHaveLength(32);
    const tree = documentFromJSON(proof.schema, nestedCode(row.depth, row.value));
    const markdown = atDepth(row.depth, row.paragraph);
    expect(proof.serializeMarkdown(tree)).toBe(markdown);
    const read = proof.parseMarkdown(markdown);
    expect(read.toJSON()).toEqual(tree.toJSON());
    expect(proof.serializeMarkdown(read)).toBe(markdown);
  });
}

test("the strict reader still refuses a real 33rd typed opener", () => {
  const markdown = readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/corpus-errors/typed-blocks-nested-33-deep.md",
      import.meta.url
    ),
    "utf8"
  );
  expect(() => proof.parseMarkdown(markdown)).toThrow(
    "line 33: a typed block opens inside 32 typed blocks; a document nests at most 32 typed blocks"
  );
});

test("the strict reader still refuses a real 33rd typed opener after a CR", () => {
  expect(() =>
    proof.parseMarkdown(atDepth(32, 'a\n\u00a0\r:::callout{#extra kind="note" title="T"}\n'))
  ).toThrow("a typed block opens inside 32 typed blocks; a document nests at most 32 typed blocks");
});

for (const [line, reason] of [
  ["\u00a0::::requirement{#r}", "typed block directives use :::name{...}"],
  ["\u00a0::leaf{#r}", "leaf directives (::name) are not supported"],
  ["\u00a0:name{#r}", "text directives (:name{...}) are not supported"],
]) {
  test(`the strict reader keeps its other directive refusal for ${JSON.stringify(line)}`, () => {
    expect(() => proof.parseMarkdown(atDepth(32, `a\n${line}\n`))).toThrow(`line 34: ${reason}`);
  });
}
