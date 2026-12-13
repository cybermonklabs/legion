import { beforeAll, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
});

function reading(doc: ProseMirrorNode) {
  const runs: unknown[] = [];
  doc.descendants((node) => {
    if (node.isInline) runs.push(node.toJSON());
  });
  return runs;
}

const rows = [
  [
    "a mention upload",
    "Ask [@session:abc](dispatch://agent/abc) about \\e.\n",
    "Ask [@session:abc](dispatch://agent/abc) about \\e.\n",
  ],
  ["an ordinary label", "[section:alpha](target)\n", "[section:alpha](target)\n"],
  ["a marked label", "[**section:alpha**](target)\n", "[**section:alpha**](target)\n"],
  ["an address label", "[h2\\:abc](h2\\:abc)\n", "[h2\\:abc](h2\\:abc)\n"],
  ["a titled address label", '[h2\\:abc](h2\\:abc "t")\n', '[h2\\:abc](h2\\:abc "t")\n'],
  [
    "an address destination under other words",
    "[section:alpha](h2\\:abc)\n",
    "[section:alpha](h2\\:abc)\n",
  ],
  [
    "a protocol colon in a label",
    "[https://example.test](target)\n",
    "[https://example.test](target)\n",
  ],
  [
    "a colon outside the label",
    "[section:alpha](target) p\\:alpha\n",
    "[section:alpha](target) p\\:alpha\n",
  ],
] as const;

for (const [name, source, written] of rows) {
  test(`headless link-label colon: ${name}`, () => {
    const tree = engine.parseMarkdown(source);
    const actual = engine.serializeMarkdown(tree);
    expect(actual).toBe(written);
    expect(reading(engine.parseMarkdown(actual))).toEqual(reading(tree));
    expect(engine.serializeMarkdown(engine.parseMarkdown(actual))).toBe(written);
  });
}

test("the live writer keeps label colons and address-label escapes", async () => {
  await withMarksEditor("", ({ handle }) => {
    for (const [name, source, written] of rows) {
      handle.setMarkdown(source);
      expect(handle.getMarkdown(), name).toBe(written);
    }
  });
});

test("a refused directive line is not made valid by a link label", () => {
  expect(() => engine.parseMarkdown(':name{a="b"} [section:alpha](target)\n')).toThrow();
});
