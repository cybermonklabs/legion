import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });

function shape(doc: ProseMirrorNode): unknown {
  return JSON.parse(
    JSON.stringify(withNullAlignmentsAsNone(doc).toJSON(), (key, value) =>
      key === BLOCK_ID_ATTR ? undefined : value
    )
  );
}

async function writtenByThePage(doc: ProseMirrorNode): Promise<string> {
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  let written = "";
  await withMarksEditor(
    ydoc,
    ({ handle }) => {
      written = handle.getMarkdown();
    },
    { blockSchema: serverBlockSchema }
  );
  ydoc.destroy();
  return written;
}

async function expectReadsBack(doc: ProseMirrorNode, reading = doc): Promise<void> {
  const written = engine.serializeMarkdown(doc);
  expect(shape(engine.parseMarkdown(written)), `written as ${JSON.stringify(written)}`).toEqual(
    shape(reading)
  );
  expect(await writtenByThePage(doc)).toBe(written);
}

const CODE = "```\n";

const TEXTS: Record<string, readonly string[]> = {
  "footnote-name": [
    "[^n&#32;o]: a\n\nb [^n&#32;o]",
    "[^n&#9;o]: a\n\nb [^n&#9;o]",
    "[^n&#10;o]: a\n\nb [^n&#10;o]",
    "[^n&#13;o]: a\n\nb [^n&#13;o]",
    "[^n\\\\&#32;o]: a\n\nb [^n\\\\&#32;o]",
    "[^n&#32;\\[o]: a\n\nb [^n&#32;\\[o]",
    "[^n&#32;&amp;copy;]: a\n\nb [^n&#32;&amp;copy;]",
    "| x [^n&#32;\\|o] |\n| - |\n\n[^n&#32;\\|o]: a\n\nb [^n&#32;\\|o]",
    "| x [^n&#10;o] |\n| - |\n\n[^n&#10;o]: a\n\nb [^n&#10;o]",
    "[^N&amp;c]: a\n\nb [^n&amp;c]",
    "[^n@o.p]: a\n\nb [^n@o.p]",
  ],
  "code-span-break": [
    "a `b\n--c` d",
    "a `b\n#c` d",
    "a `b\n2. c` d",
    "a ``b\n`c`` d",
    "a `b\n<c` d",
    "a `b\n--c\n-d` e",
    "- a `b\n  --c` d",
    "> a `b\n> --c` d",
    "[^a]: a `b\n    --c` d",
    "**a `b\n--c`** d",
    "a `b\n--|--\nc` d",
    "- [x] <!-- --> a `b\n  c` d",
    "- [ ] <div> a `\n        ` b",
  ],
  "blank-code-line": [
    "[^f]:\n       ```\n     ",
    `[^f]: ${CODE}    a\n  \n    b\n    \`\`\``,
    `[^f]: ${CODE}\t\t\n    b\n    \`\`\``,
    `- [^f]: ${CODE}        \n      b\n      \`\`\``,
    `[^f]: - ${CODE}         \n        b\n        \`\`\``,
    `> [^f]: ${CODE}>   \n>     b\n>     \`\`\``,
  ],
  "footnote-opens-list": [
    `- a\n  [^a]: - ${CODE}        b\n        \`\`\``,
    "- a\n  [^a]: - > b",
    "- a\n  [^a]: - | b |\n        | - |",
    "- a\n  [^a]: - :::callout{}\n        b\n        :::",
    "- a\n  [^a]: - ***",
    `- a\n  [^a]: - - ${CODE}          b\n          \`\`\``,
    `- a\n  [^a]: 1. ${CODE}         b\n         \`\`\``,
    `- a\n  [^a]: > - ${CODE}        >   b\n        >   \`\`\``,
    `> - a\n>   [^a]: - ${CODE}>         b\n>         \`\`\``,
  ],
  "table-after-pipes": [
    "- ] a   | b |\n--- | - |\n  | ------- | - |",
    "- a \\| b\n  | --- | - |\n  | - | - |",
    "1. a | b\n   \\--- | -\n   | - | - |",
  ],
  "backslash-before-letter": [
    "\\a*_*",
    "\\a**_**",
    "\\\\\\a*_*",
    "\\a*_*\\b*_*",
    "# \\a*_*",
    "| \\a*_* |\n| - |",
    "- \\a*_*",
  ],
  "character-of-two-units": [
    "😀*_*",
    "*_*😀",
    "a😀**_**b",
    "# 😀*_*",
    "| 😀*_* |\n| - |",
    "\\😀*_*",
    "🐁 \\a*_* 🐁*_*",
  ],
  "carriage-return": ["a&#13;", "&#13;a", "&#13;", "# a&#13;", "- a\n\n  b&#13;", "<a@b.c>&#13;"],
  "byte-order-mark": [
    "&#xFEFF;a",
    "&#xFEFF;# a",
    "&#xFEFF;**a**",
    "&#xFEFF;",
    "&#xFEFF;&#xFEFF;a",
    "&#xFEFF;- a",
  ],
  "footnote-body-line": [
    "- [^a]:\n      b",
    "1. [^a]:\n       b",
    "- [^a]:\n      - b",
    "- [^a]:\n\n  b",
    "- - [^a]:\n        b",
    "> - [^a]:\n>       b",
  ],
};

for (const [cause, texts] of Object.entries(TEXTS)) {
  test(`${cause}: each text reads back as its document`, async () => {
    for (const text of texts) await expectReadsBack(engine.parseMarkdown(text));
  });
}

test("carriage-return: one inside words or a title is written as its code", async () => {
  for (const text of [
    "a&#13;b",
    "# a&#13;b",
    "**a&#13;b**",
    "b&#13;**c**",
    "[a&#13;b](u)",
    "![a&#13;b](u)",
    '[a](u "b&#13;c")',
  ]) {
    const doc = engine.parseMarkdown(text);
    await expectReadsBack(doc);
    expect(engine.serializeMarkdown(doc)).not.toContain("\r");
  }
});

test("table-after-pipes: a heading row of dashes keeps its dashes where no line above takes it", async () => {
  for (const text of [
    "1.\n   | - | - |\n   | - | - |\n",
    "* a\n  | - | - |\n  | - | - |\n",
    "* [x] <!-- --> a\n  | - | - |\n  | - | - |\n",
  ]) {
    const doc = engine.parseMarkdown(text);
    expect(engine.serializeMarkdown(doc)).toBe(text);
    await expectReadsBack(doc);
  }
});

test("code-span-break: a paragraph keeps each character, beside code over two lines too", async () => {
  const halves = Array.from({ length: 1024 }, (_, low) => String.fromCodePoint(0x1f400 + low));
  for (const words of ["🐀", "𝐀", halves.join("")]) {
    await expectReadsBack(engine.parseMarkdown(words));
    await expectReadsBack(engine.parseMarkdown(`a ${words} \`${words}\n--c ${words}\` ${words}`));
  }
});

test("code-span-break: a line that the readers refuse as a directive joins the line above it", async () => {
  const { schema } = engine;
  const code = (words: string) =>
    schema.node("paragraph", null, [schema.text(words, [schema.mark("inlineCode")])]);
  for (const line of [":0{x}", "::b", ":::", ":::note", ":::note{}", "  ::b"]) {
    const held = code(`a\n${line}`);
    const joined = code(`a ${line}`);
    await expectReadsBack(schema.node("doc", null, [held]), schema.node("doc", null, [joined]));
    await expectReadsBack(
      schema.node("doc", null, [schema.node("blockquote", null, [held])]),
      schema.node("doc", null, [schema.node("blockquote", null, [joined])])
    );
  }
});

type Cell = string | { text: string; colspan?: number; rowspan?: number; alignment?: string };

function tableOf(...rows: readonly (readonly Cell[])[]): ProseMirrorNode {
  const { schema } = engine;
  const written = rows.map((cells, index) => {
    const [rowType, cellType] =
      index === 0 ? ["table_header_row", "table_header"] : ["table_row", "table_cell"];
    return schema.node(
      rowType,
      null,
      cells.map((cell) => {
        const { text, ...attrs } = typeof cell === "string" ? { text: cell } : cell;
        const words = text === "" ? [] : [schema.text(text)];
        return schema.node(cellType, attrs, [schema.node("paragraph", null, words)]);
      })
    );
  });
  return schema.node("doc", null, [schema.node("table", null, written)]);
}

const WIDE_TABLES: readonly { name: string; table: ProseMirrorNode; reads: ProseMirrorNode }[] = [
  {
    name: "a cell over two columns",
    table: tableOf(["A", "B", "C"], [{ text: "c1", colspan: 2 }, "c3"]),
    reads: tableOf(["A", "B", "C"], ["c1", "", "c3"]),
  },
  {
    name: "a cell over two rows",
    table: tableOf(["A", "B"], [{ text: "c1", rowspan: 2 }, "c2"], ["d2"]),
    reads: tableOf(["A", "B"], ["c1", "c2"], ["", "d2"]),
  },
  {
    name: "a centred heading over two columns",
    table: tableOf([{ text: "A", colspan: 2, alignment: "center" }, "C"], ["c1", "c2", "c3"]),
    reads: tableOf(
      [{ text: "A", alignment: "center" }, { text: "", alignment: "center" }, "C"],
      [{ text: "c1", alignment: "center" }, { text: "c2", alignment: "center" }, "c3"]
    ),
  },
  {
    name: "a cell over two columns and two rows",
    table: tableOf(["A", "B", "C"], ["c1", { text: "c2", colspan: 2, rowspan: 2 }], ["d1"]),
    reads: tableOf(["A", "B", "C"], ["c1", "c2", ""], ["d1", "", ""]),
  },
  {
    name: "a cell wider than the heading row",
    table: tableOf(["A"], [{ text: "c1", colspan: 2 }, "c3"]),
    reads: tableOf(["A", "", ""], ["c1", "", "c3"]),
  },
];

for (const { name, table, reads } of WIDE_TABLES) {
  test(`wide-cell: ${name} leaves each cell in its column`, async () => {
    await expectReadsBack(table, reads);
  });
}

test("wide-cell: a table whose cells cover more places than a page can hold is still written", () => {
  const table = tableOf(["A"], [{ text: "c1", colspan: 1_000_000_000 }]);
  expect(engine.serializeMarkdown(table)).toBe("| A  |\n| -- |\n| c1 |\n");
});
