import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof } from "../src/lib-headless";
import { emptyTask, serverBlockSchema, withoutBlockIds } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });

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
      const reopened = engine.parseMarkdown(written);
      expect(withoutBlockIds(reopened)).toEqual(withoutBlockIds(doc));
      expect(engine.serializeMarkdown(reopened)).toBe(written);
    });
  }
}

function losesOnlyItsBox(title: string, rows: readonly Row[]): void {
  for (const [markdown, written] of rows) {
    test(`${title}: ${JSON.stringify(markdown)} without X`, async () => {
      const [emptied, plain] = emptyTask(engine.parseMarkdown(markdown), "X");
      await expectBothWrite(emptied, written);
      expect(withoutBlockIds(engine.parseMarkdown(written))).toEqual(withoutBlockIds(plain));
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
      expect(withoutBlockIds(engine.parseMarkdown(written))).toEqual(withoutBlockIds(spaced));
    });
  }
}

staysApartOnceItsItemIsTight("a list on its item's line stays apart from the words before it", [
  ["- a\n\n  - 2. b\n\n    c", "* a\n\n  * 2. b\n\n    c\n"],
  ["- a\n\n  - -\n\n    c", "* a\n\n  * *\n\n    c\n"],
  ["- a\n\n  -\n    -\n      -\n\n    c", "* a\n\n  * * -\n\n    c\n"],
  ["- a\n\n  2. > b", "* a\n\n  2.\n     > b\n"],
]);

const note = '{#c kind="note" title="T"}';
const inner = '{#d kind="note" title="T"}';

staysApartOnceItsItemIsTight("only a blank line ends HTML such as a tag", [
  ["- <div>\n\n  - > b", "* <div>\n\n  *\n    > b\n"],
  ["- <div>\n\n  <!-- b -->", "* <div>\n\n  <!-- b -->\n"],
  ["- a\n\n  [^n]: <div>\n\n      # b\n\nc[^n]", "* a\n  [^n]: <div>\n\n      # b\n\nc[^n]\n"],
  [
    `- a\n  ::::callout${note}\n  <div>\n\n  :::callout${inner}\n  b\n  :::\n  ::::`,
    `* a\n  ::::callout${note}\n  <div>\n\n  :::callout${inner}\n  b\n  :::\n  ::::\n`,
  ],
]);

readsBackAsWritten(
  "HTML that ends by its own mark takes in nothing below it",
  ["<!-->", "<!--->", "<!-- a -->", "<?a?>", "<!A b>", "<![CDATA[a]]>", "<script></script>"]
    .flatMap((html) => [`${html}\n  > 2. b`, `${html}\n  > *`, `${html}\n  b`, `a\n  ${html}`])
    .map((blocks): Row => [`- ${blocks}`, `* ${blocks}\n`])
);

readsBackAsWritten("a tag over two lines is words", [
  ['- <a\n  href="b">\n  > c', '* <a\n  href="b">\n  > c\n'],
]);
staysApartOnceItsItemIsTight("a tag that cannot interrupt words stays apart from them", [
  ["- a\n\n  <b>", "* a\n\n  <b>\n"],
  ["- a\n\n  <b>\n  <div>", "* a\n\n  <b>\n  <div>\n"],
]);
staysApartOnceItsItemIsTight("words below a tag over two lines stay apart from it", [
  ['- <a\n  href="b">\n\n  c', '* <a\n  href="b">\n\n  c\n'],
]);

staysApartOnceItsItemIsTight(
  "blocks of a typed block that would run together stay apart",
  [
    ["a", "b"],
    ["a", "2. b"],
    ["a", "> 2. b"],
    ["> a", "b"],
    ["> a", "> b"],
    ["* a", "b"],
    ["> a", "| b |\n  | - |"],
    ["| a |\n  | - |", "b"],
    ["| a |\n  | - |", "| b |\n  | - |"],
    ["> | a |\n  > | - |", "| b |\n  | - |"],
    ["* a\n    | b |\n    | - |", "| c |\n  | - |"],
    ["> a", "b\\\n  c\n  ="],
    ["* a", "b\\\n  c\n  ="],
    ["| a |\n  | - |", "<br> b"],
    ["| a |\n  | - |", "*"],
    ["| a |\n  | - |", "2. b"],
    ["> | a |\n  > | - |", "b"],
    ["<div>\n  </div>", "# b"],
    ["<br>", "> b"],
  ].map(([first, second]): Row => {
    const block = `  :::callout${note}\n  ${first}\n\n  ${second}\n  :::`;
    return [`- a\n${block}`, `* a\n${block}\n`];
  })
);

staysApartOnceItsItemIsTight("blocks of an item that would run together stay apart", [
  ["- a\n\n  | b |\n  | - |\n\n  c", "* a\n  | b |\n  | - |\n\n  c\n"],
  [
    "- a\n\n  > | b |\n  > | - |\n\n  | c |\n  | - |",
    "* a\n  > | b |\n  > | - |\n\n  | c |\n  | - |\n",
  ],
]);

staysApartOnceItsItemIsTight("a comment behind a checkbox is words", [
  ["- [x] <!-- a -->\n\n  b", "* [x] <!-- a -->\n\n  b\n"],
]);

const ask = '{#a urgency="med" multiple="false" state="open"}';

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

readsBackAsWritten("an item without blank lines holds a question that opens with its options", [
  [`- a\n  :::ask${ask}\n  - b\n  :::`, `* a\n  :::ask${ask}\n  * b\n  :::\n`],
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
  ["- a\n  | b |\n  | - |\n  <br>", "* a\n  | b |\n  | - |\n  <br>\n"],
  ["- a\n  | b |\n  | - |\n  *", "* a\n  | b |\n  | - |\n  *\n"],
  ["- a\n  > | b |\n  > | - |\n  c", "* a\n  > | b |\n  > | - |\n  c\n"],
  [
    "- a\n  [^n]: | b |\n      | - |\n      - c\n\nd[^n]",
    "* a\n  [^n]: | b |\n      | - |\n      * c\n\nd[^n]\n",
  ],
  [
    `- a\n  :::callout${note}\n  | b |\n  | - |\n  <br>\n  :::`,
    `* a\n  :::callout${note}\n  | b |\n  | - |\n  <br>\n  :::\n`,
  ],
]);

readsBackAsWritten("a blank line stays below a list where it spaces nothing more", [
  ["- a\n  [^n]: - b\n\n      > c\n\nd[^n]", "* a\n  [^n]: * b\n\n      > c\n\nd[^n]\n"],
  ["- a\n  [^n]: - b\n      > c\n\nd[^n]", "* a\n  [^n]: * b\n      > c\n\nd[^n]\n"],
  ["- a\n  [^n]: 1) b\n\n      * c\n\nd[^n]", "* a\n  [^n]: 1. b\n\n      * c\n\nd[^n]\n"],
  ["- a\n  [^n]: 1) b\n      * c\n\nd[^n]", "* a\n  [^n]: 1. b\n      * c\n\nd[^n]\n"],
  [
    "- a\n  [^n]: 1) b\n         - c\n\n      * d\n\ne[^n]",
    "* a\n  [^n]: 1. b\n         * c\n\n      * d\n\ne[^n]\n",
  ],
  [
    "- a\n  [^n]: - b\n\n        c\n      # d\n\ne[^n]",
    "* a\n  [^n]: * b\n\n        c\n      # d\n\ne[^n]\n",
  ],
  [
    "> - a\n>   [^n]: - b\n>\n>       # c\n\nd[^n]",
    "> * a\n>   [^n]: * b\n>\n>       # c\n\nd[^n]\n",
  ],
  [
    "> - a\n>   [^n]: - b\n>\n>       <!-- c -->\n\nd[^n]",
    "> * a\n>   [^n]: * b\n>\n>       <!-- c -->\n\nd[^n]\n",
  ],
  [
    `- a\n  [^n]: :::callout${note}\n      - b\n\n      # c\n      :::\n\nd[^n]`,
    `* a\n  [^n]: :::callout${note}\n      * b\n\n      # c\n      :::\n\nd[^n]\n`,
  ],
  [
    `- a\n  [^n]: :::callout${note}\n      - b\n      # c\n      :::\n\nd[^n]`,
    `* a\n  [^n]: :::callout${note}\n      * b\n      # c\n      :::\n\nd[^n]\n`,
  ],
  [
    `- a\n  [^n]: ::::callout${note}\n      - b\n\n        :::callout${inner}\n        c\n        :::\n      # d\n      ::::\n\ne[^n]`,
    `* a\n  [^n]: ::::callout${note}\n      * b\n\n        :::callout${inner}\n        c\n        :::\n\n      # d\n      ::::\n\ne[^n]\n`,
  ],
  [
    `> - a\n>   :::callout${note}\n>   - b\n>\n>   # c\n>   :::`,
    `> * a\n>   :::callout${note}\n>   * b\n>\n>   # c\n>   :::\n`,
  ],
  [
    `> - a\n>   :::callout${note}\n>   - b\n>   # c\n>   :::`,
    `> * a\n>   :::callout${note}\n>   * b\n>   # c\n>   :::\n`,
  ],
  [
    `> - a\n>   :::callout${note}\n>   - b\n>     > c\n>\n>   # d\n>   :::`,
    `> * a\n>   :::callout${note}\n>   * b\n>     > c\n>\n>   # d\n>   :::\n`,
  ],
  [
    `- a\n  :::callout${note}\n  - b\n\n  - c\n  # d\n  :::`,
    `* a\n  :::callout${note}\n  * b\n\n  * c\n  # d\n  :::\n`,
  ],
]);

readsBackAsWritten("a list inside another block opens on the line below words", [
  ["- a\n  - [^n]: - ***\n\nb[^n]", "* a\n  * [^n]: - ***\n\nb[^n]\n"],
  ["- a\n  - > - > b", "* a\n  * > * > b\n"],
  ["- a\n  > - ***", "* a\n  > - ***\n"],
  ["- a\n  - b\n  1. > c", "* a\n  * b\n  1.\n     > c\n"],
  ["- a\n  [^n]: b\n      > 1. ***\n\nc[^n]", "* a\n  [^n]: b\n      > 1. ***\n\nc[^n]\n"],
  ["- a\n  [^n]: > b\n      - ***\n\nc[^n]", "* a\n  [^n]: > b\n      *\n        ***\n\nc[^n]\n"],
  ["- a\n\n  - [^n]: - > b\n\nc[^n]", "* a\n\n  *\n    [^n]: *\n          > b\n\nc[^n]\n"],
]);

readsBackAsWritten("an item whose only block is a typed block stays spaced", [
  [`- :::callout${note}\n  a\n\n  :::`, `* :::callout${note}\n  a\n\n  :::\n`],
  [`- :::callout${note}\n  > a\n\n  :::`, `* :::callout${note}\n  > a\n\n  :::\n`],
  [`- :::callout${note}\n  - a\n\n  :::`, `* :::callout${note}\n  * a\n\n  :::\n`],
  [`- a\n- :::callout${note}\n  b\n\n  :::`, `* a\n* :::callout${note}\n  b\n\n  :::\n`],
  [`- :::callout${note}\n\n  :::`, `* :::callout${note}\n\n  :::\n`],
  [
    `- [^n]: :::callout${note}\n      a\n\n      :::\n\nb[^n]`,
    `* [^n]: :::callout${note}\n      a\n\n      :::\n\nb[^n]\n`,
  ],
]);

readsBackAsWritten("the blank line below its list spaces an item that holds only a typed block", [
  [
    `[^n]: - :::callout${note}\n      b\n      :::\n\n    > c\n\na[^n]`,
    `[^n]: * :::callout${note}\n      b\n      :::\n\n    > c\n\na[^n]\n`,
  ],
  [
    `[^n]: - a\n      - :::callout${note}\n        b\n        :::\n\n    > c\n\na[^n]`,
    `[^n]: * a\n      * :::callout${note}\n        b\n        :::\n\n    > c\n\na[^n]\n`,
  ],
  [
    `[^n]: ::::callout{#d kind="note" title="T"}\n    - :::callout${note}\n      b\n      :::\n\n    c\n    ::::\n\na[^n]`,
    `[^n]: ::::callout{#d kind="note" title="T"}\n    * :::callout${note}\n      b\n      :::\n\n    c\n    ::::\n\na[^n]\n`,
  ],
  [
    `[^n]: - a\n\n      - :::callout${note}\n        b\n        :::\n\n      > c\n\na[^n]`,
    `[^n]: * a\n\n      * :::callout${note}\n        b\n        :::\n\n      > c\n\na[^n]\n`,
  ],
  [
    `[^n]: - a\n      - :::callout${note}\n        b\n\n        :::\n      > c\n\na[^n]`,
    `[^n]: * a\n      * :::callout${note}\n        b\n\n        :::\n      > c\n\na[^n]\n`,
  ],
]);

test("an empty item that ends a typed block gets no blank line below it", async () => {
  const spaced = engine.parseMarkdown(`- :::callout${note}\n  -\n\n  :::`);
  const written = `* :::callout${note}\n  *\n  :::\n`;
  await expectBothWrite(spaced, written);
  const json = structuredClone(spaced.toJSON());
  json.content[0].content[0].attrs.spread = false;
  const close = engine.schema.nodeFromJSON(json);
  expect(withoutBlockIds(engine.parseMarkdown(written))).toEqual(withoutBlockIds(close));
});

readsBackAsWritten("a list stays close to a quote or a list that ends in a table", [
  [
    `- :::callout${note}\n  > | a |\n  > | - |\n  *\n  :::`,
    `*\n  :::callout${note}\n  > | a |\n  > | - |\n  *\n  :::\n`,
  ],
  [
    `- a\n  :::callout${note}\n  - | b |\n    | - |\n  2. c\n  :::`,
    `* a\n  :::callout${note}\n  *\n    | b |\n    | - |\n  2. c\n  :::\n`,
  ],
]);

readsBackAsWritten("a typed block that holds a blank line gets no second one", [
  [
    `- a\n  - :::callout${note}\n    b\n\n    c\n    :::`,
    `* a\n  * :::callout${note}\n    b\n\n    c\n    :::\n`,
  ],
  [
    `1. a\n   1. :::callout${note}\n      b\n\n      c\n      :::`,
    `1. a\n   1. :::callout${note}\n      b\n\n      c\n      :::\n`,
  ],
  [
    `- # a\n  - :::callout${note}\n    b\n\n    c\n    :::`,
    `* # a\n  * :::callout${note}\n    b\n\n    c\n    :::\n`,
  ],
  [
    `- a\n  - ::::callout${note}\n    :::callout${inner}\n\n    :::\n    ::::`,
    `* a\n  * ::::callout${note}\n    :::callout${inner}\n\n    :::\n    ::::\n`,
  ],
  [
    `- a\n  - ::::callout${note}\n    :::callout${inner}\n    b\n\n    c\n    :::\n    ::::`,
    `* a\n  * ::::callout${note}\n    :::callout${inner}\n    b\n\n    c\n    :::\n    ::::\n`,
  ],
  [
    `- [^n]: :::callout${note}\n      a\n\n      b\n      :::\n\nc[^n]`,
    `* [^n]: :::callout${note}\n      a\n\n      b\n      :::\n\nc[^n]\n`,
  ],
]);

readsBackAsWritten("a sublist that opens with a block stays close to the words above it", [
  ["- a\n  1. > b\n  2. c", "* a\n  1. > b\n  2. c\n"],
  ["- a\n  - - > b", "* a\n  * * > b\n"],
  ["- [ ] a\n  - > b", "* [ ] a\n  * > b\n"],
  [
    `- a\n  :::callout${note}\n  b\n  - > c\n  :::`,
    `* a\n  :::callout${note}\n  b\n  * > c\n  :::\n`,
  ],
  ["- > a\n  - > b", "*\n  > a\n  *\n    > b\n"],
]);

readsBackAsWritten("bullets on one line read as no rule, and two lists stay two", [
  ["- a\n\n+ - *\n\n  b", "* a\n\n- - *\n\n  b\n"],
  ["- a\n\n+ b\n+ - -\n\n  c", "* a\n\n- b\n- * *\n\n  c\n"],
  ["- a\n\n+ ***\n\n  b", "* a\n\n- ***\n\n  b\n"],
  ["- ***\n\n  a\n\n+ b", "- ***\n\n  a\n\n* b\n"],
  ["- ***\n\n  a\n\n+ ***\n\n  b", "- ***\n\n  a\n\n+ ***\n\n  b\n"],
  [
    "- ***\n\n  a\n\n+ ***\n\n  b\n\n- ***\n\n  c",
    "- ***\n\n  a\n\n+ ***\n\n  b\n\n- ***\n\n  c\n",
  ],
  ["- a\n  - ***\n  + ***\n\n    b", "* a\n  - ***\n  + ***\n\n    b\n"],
]);

losesOnlyItsBox("an emptied task writes what it holds in its item", [
  ["- a\n  - - - [ ] X\n        # h\n\n      b", "* a\n  * * * # h\n\n      b\n"],
  ["- a\n  - - - [ ] X\n        - b\n\n      c", "* a\n  * * * * b\n\n      c\n"],
  ["- - - [ ] X\n      # h\n\n    b", "* * * # h\n\n    b\n"],
  ["- - - [ ] X\n\n  b", "* * -\n\n  b\n"],
  ["- a\n\n+ - - [ ] X\n\n  b", "* a\n\n- - *\n\n  b\n"],
  ["1. a\n1) [x] X\n   > b", "1. a\n\n1)\n   > b\n"],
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
