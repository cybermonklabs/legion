import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

import type { DocumentJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });

function tree(doc: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(doc.toJSON(), (key, value) => (key === BLOCK_ID_ATTR ? undefined : value))
  );
}

async function expectBothWrite(doc: ProseMirrorNode, written: string): Promise<void> {
  expect(engine.serializeMarkdown(doc)).toBe(written);
  await withMarksEditor(
    "",
    ({ handle }) => {
      handle.setDocumentJSON(doc.toJSON() as DocumentJSON);
      expect(handle.getMarkdown()).toBe(written);
    },
    { blockSchema: serverBlockSchema, proofMarks: false }
  );
}

type Row = readonly [markdown: string, written: string];

function readsBackAsWritten(title: string, rows: readonly Row[]): void {
  for (const [markdown, written] of rows) {
    test(`${title}: ${JSON.stringify(markdown)}`, async () => {
      const doc = engine.parseMarkdown(markdown);
      await expectBothWrite(doc, written);
      expect(tree(engine.parseMarkdown(written))).toEqual(tree(doc));
    });
  }
}

readsBackAsWritten("a spaced item holds the block it opens with", [
  ["- > a\n\n  b", "* > a\n\n  b\n"],
  ["- ```\n  a\n  ```\n\n  b", "* ```\n  a\n  ```\n\n  b\n"],
  ["- | a |\n  | - |\n\n  b", "* | a |\n  | - |\n\n  b\n"],
  [
    '- :::callout{#c kind="note" title="T"}\n  a\n  :::\n\n  b',
    '* :::callout{#c kind="note" title="T"}\n  a\n  :::\n\n  b\n',
  ],
  ["- [^n]: a\n\n  b[^n]", "* [^n]: a\n\n  b[^n]\n"],
  ["- ***\n\n  b", "- ***\n\n  b\n"],
  ["1. a\n2. > b\n\n   c", "1. a\n2. > b\n\n   c\n"],
  ["- - > a\n\n    b", "* * > a\n\n    b\n"],
  ["> - > a\n>\n>   b", "> * > a\n>\n>   b\n"],
]);
