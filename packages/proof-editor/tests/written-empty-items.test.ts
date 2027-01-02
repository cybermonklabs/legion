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
  ["- 2. a\n\n  b", "* 2. a\n\n  b\n"],
  ["- - > a\n  - c\n\n  b", "* * > a\n  * c\n\n  b\n"],
  ["- - 2. > a\n\n  b", "* * 2. > a\n\n  b\n"],
  ["- -\n\n  b", "* *\n\n  b\n"],
  ["-\n  -\n    -\n\n  b", "* * -\n\n  b\n"],
  ["-\n  - -\n\n    b", "*\n  * *\n\n    b\n"],
  ["- a\n\n  - 2. b\n\n    c", "* a\n\n  * 2. b\n\n    c\n"],
  ["- a\n  - - > b\n\n    c", "* a\n  * * > b\n\n    c\n"],
  ["- - - > a\n\n    b", "* * * > a\n\n    b\n"],
]);

function staysApartOnceItsItemIsTight(title: string, rows: readonly Row[]): void {
  for (const [markdown, written] of rows) {
    test(`${title}: ${JSON.stringify(markdown)}`, async () => {
      const spaced = engine.parseMarkdown(markdown);
      const json = structuredClone(spaced.toJSON());
      json.content[0].content[0].attrs.spread = false;
      await expectBothWrite(engine.schema.nodeFromJSON(json), written);
      expect(tree(engine.parseMarkdown(written))).toEqual(tree(spaced));
    });
  }
}

staysApartOnceItsItemIsTight("a list on its item's line stays apart from the words before it", [
  ["- a\n\n  - 2. b\n\n    c", "* a\n\n  * 2. b\n\n    c\n"],
  ["- a\n\n  - -\n\n    c", "* a\n\n  * *\n\n    c\n"],
  ["- a\n\n  -\n    -\n      -\n\n    c", "* a\n\n  * * -\n\n    c\n"],
]);

const note = '{#c kind="note" title="T"}';
const inner = '{#d kind="note" title="T"}';

staysApartOnceItsItemIsTight(
  "blocks of a typed block that would run together stay apart",
  [
    ["a", "b"],
    ["a", "2. b"],
    ["> a", "b"],
    ["> a", "> b"],
    ["* a", "b"],
    ["> a", "| b |\n  | - |"],
    ["| a |\n  | - |", "b"],
    ["| a |\n  | - |", "| b |\n  | - |"],
  ].map(([first, second]): Row => {
    const block = `  :::callout${note}\n  ${first}\n\n  ${second}\n  :::`;
    return [`- a\n${block}`, `* a\n${block}\n`];
  })
);

readsBackAsWritten("an item without blank lines holds an empty typed block", [
  [`- :::callout${note}\n  :::`, `*\n  :::callout${note}\n  :::\n`],
  [`- a\n  :::callout${note}\n  :::`, `* a\n  :::callout${note}\n  :::\n`],
  [`- [ ] a\n  :::callout${note}\n  :::`, `* [ ] a\n  :::callout${note}\n  :::\n`],
  [`- :::callout${note}\n  :::\n  b`, `*\n  :::callout${note}\n  :::\n  b\n`],
  [
    `- a\n  ::::callout${note}\n  :::callout${inner}\n  :::\n  ::::`,
    `* a\n  ::::callout${note}\n  :::callout${inner}\n  :::\n  ::::\n`,
  ],
  [
    `- [^n]: :::callout${note}\n      :::\n\na[^n]`,
    `*\n  [^n]: :::callout${note}\n      :::\n\na[^n]\n`,
  ],
  [`- - :::callout${note}\n    :::`, `*\n  *\n    :::callout${note}\n    :::\n`],
]);

readsBackAsWritten("an item without blank lines writes none between the blocks it holds", [
  [`- :::callout${note}\n  # h\n  > q\n  :::`, `*\n  :::callout${note}\n  # h\n  > q\n  :::\n`],
  [
    `- a\n  :::callout${note}\n  b\n  - c\n  2. d\n  # e\n  f\n  :::`,
    `* a\n  :::callout${note}\n  b\n  * c\n  2. d\n  # e\n  f\n  :::\n`,
  ],
  [
    `- a\n  ::::callout${note}\n  :::callout${inner}\n  # h\n  > q\n  :::\n  b\n  ::::`,
    `* a\n  ::::callout${note}\n  :::callout${inner}\n  # h\n  > q\n  :::\n  b\n  ::::\n`,
  ],
  ["- a\n  [^n]: # h\n      > q\n\nb[^n]", "* a\n  [^n]: # h\n      > q\n\nb[^n]\n"],
  ["- a\n  <!-- b\n  c --> d\n  e", "* a\n  <!-- b\n  c --> d\n  e\n"],
  [
    `- a\n  :::callout${note}\n  > b\n  <!-- c -->\n  d\n  :::`,
    `* a\n  :::callout${note}\n  > b\n  <!-- c -->\n  d\n  :::\n`,
  ],
]);

readsBackAsWritten("an item whose only block is a typed block stays spaced", [
  [`- :::callout${note}\n  a\n\n  :::`, `* :::callout${note}\n  a\n\n  :::\n`],
  [`- :::callout${note}\n  > a\n\n  :::`, `* :::callout${note}\n  > a\n\n  :::\n`],
  [`- :::callout${note}\n  - a\n\n  :::`, `* :::callout${note}\n  * a\n\n  :::\n`],
  [`- a\n- :::callout${note}\n  b\n\n  :::`, `* a\n* :::callout${note}\n  b\n\n  :::\n`],
  [`- :::callout${note}\n\n  :::`, `* :::callout${note}\n\n  :::\n`],
]);

readsBackAsWritten("an empty typed block elsewhere keeps its blank line", [
  [`:::callout${note}\n:::`, `:::callout${note}\n\n:::\n`],
  [`- a\n\n  :::callout${note}\n  :::`, `* a\n\n  :::callout${note}\n\n  :::\n`],
  [`- > :::callout${note}\n  > :::`, `*\n  > :::callout${note}\n  >\n  > :::\n`],
  [`- a\n\n  :::callout${note}\n  b\n\n  :::`, `* a\n\n  :::callout${note}\n  b\n  :::\n`],
]);

readsBackAsWritten("a task keeps its checkbox after the marker of a second numbered list", [
  ["1. a\n1) [x] b", "1. a\n\n1) [x] b\n"],
  ["1. a\n1) [ ] b\n2) [x] c", "1. a\n\n1) [ ] b\n2) [x] c\n"],
  ["1. a\n1) [x] b\n\n   c", "1. a\n\n1) [x] b\n\n   c\n"],
  ["1. a\n10) [x] b", "1. a\n\n10) [x] b\n"],
  ["1. a\n1) [x] <!-- -->\n   # h", "1. a\n\n1) [x] <!-- -->\n   # h\n"],
  ["1) [x] a\n2) [ ] b", "1. [x] a\n2. [ ] b\n"],
  ["- [x] <!-- -->\n  # h", "* [x] <!-- -->\n  # h\n"],
]);
