import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";

const engine = await createHeadlessProof();

function outline(node: ProseMirrorNode): string {
  if (node.isText) return JSON.stringify(node.text);
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}[${children.join(" ")}]`;
}

const NOTE = 'footnote_definition[paragraph["b"]]';

const OUTER: readonly [name: string, after: string, blocks: string][] = [
  ["a paragraph", "\n\n    d", `${NOTE} paragraph["d"]`],
  [
    "an item with code",
    "\n\n    - ```\n      d\n      ```",
    `${NOTE} bullet_list[list_item[paragraph[] code_block["d"]]]`,
  ],
  ["a heading with no empty line before it", "\n    # d", `${NOTE} heading["d"]`],
  ["another definition", "\n\n    [^3]: d", `${NOTE} footnote_definition[paragraph["d"]]`],
];

test.each(OUTER)("%s after a footnote inside a footnote stands beside it", (_, after, blocks) => {
  expect(outline(engine.parseMarkdown(`[^1]: a\n\n    [^2]: b${after}`))).toBe(
    `doc[footnote_definition[paragraph["a"] ${blocks}]]`
  );
});

test("a footnote inside a footnote keeps what its own indentation holds", () => {
  expect(outline(engine.parseMarkdown("[^1]: a\n\n    [^2]: b\n  \n        c\n\n    d"))).toBe(
    'doc[footnote_definition[paragraph["a"] footnote_definition[paragraph["b"] paragraph["c"]] paragraph["d"]]]'
  );
});
