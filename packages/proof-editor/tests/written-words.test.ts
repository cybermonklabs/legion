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
    "| x [^n&#10;\\|-o] | z |\n| - | - |\n\n[^n&#10;\\|-o]: a",
    "| x [^n&#10;\\|:o] | z |\n| - | - |\n\n[^n&#10;\\|:o]: a",
    "[^N&amp;c]: a\n\nb [^n&amp;c]",
    "[^n@o.p]: a\n\nb [^n@o.p]",
    "[^n&amp;copy;]: a",
    "[^p:/&amp;copy;]: a\n\nb [^P:/&amp;Copy;]",
    "- [^m]: a\n\n> [^k]: b\n\n[^n&#32;o]: a\n\nb [^n&#32;o]",
  ],
  "reference-before-colon": [
    "[^b]\\: words\n\n[^b]: a",
    "a\\\n[^b]\\: words\n\n[^b]: a",
    "- [^b]\\: words\n\n[^b]: a",
    "[^b]\\:words **c**\n\n[^b]: a",
    "[^b]\\:words\n\n[^b]: a",
    "a\\\n[^b]\\:words\n\n[^b]: a",
    "> - [^b]\\:words\n\n[^b]: a",
    "[^b]\\:https://c.test\n\n[^b]: a",
    "[^b]\\:`c`\n\n[^b]: a",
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
  "footnote-body-line": [
    "- [^a]:\n      - b\n\n      > c",
    "> - [^a]:\n>       - b\n>\n>       c",
    "- a\n  - [^a]:\n        - ***\n\n        b",
    "- a\n  [^b]: - [^a]:\n            c",
    "[^b]: - [^a]:\n          c",
    "- [^a]:\n      b",
    "1. [^a]:\n       b",
    "- [^a]:\n      - b",
    "- [^a]:\n      [^b]:\n\n  c",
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

test("a text that reads back already keeps its bytes", async () => {
  for (const text of [
    "1.\n   | - | - |\n   | - | - |\n",
    "* a\n  | - | - |\n  | - | - |\n",
    "* [x] [^b]: words\n\n[^b]: a\n",
    "a [^b]: words\n\n[^b]: a\n",
    "a [^P:/]\n\n[^p:/]: b\n",
    "| [^HTTPS://a] |\n| ------------ |\n\n[^https://a]: b\n",
    "a [^&ß]\n\n[^&ss]: b\n",
    "* [x] <!-- --> a\n  | - | - |\n  | - | - |\n",
    "* a | b\n  |   |   |\n  | - | - |\n  | x | y |\n",
    "* a\n  * [^x]: [^y]: b\n\n            c\n",
    "* a\n  > q\n  [^a]: *\n        ***\n",
    "* a\n  * b\n  [^a]: -\n        ***\n",
    "* [^f]: * x\n\n      y\n",
    "* a\n  * [^f]: * x\n\n        y\n",
    "* a\n  * [^f]: * x\n\n        # y\n",
    "* a\n  * [^f]: [^g]: * x\n\n            y\n",
  ]) {
    const doc = engine.parseMarkdown(text);
    await expectReadsBack(doc);
    expect(engine.serializeMarkdown(doc)).toBe(text);
  }
});

test("footnote-name: a name of many backslashes is written in time near its length", () => {
  const { schema } = engine;
  const label = "\\".repeat(200_000);
  const words = schema.node("paragraph", null, [schema.text("a")]);
  const doc = schema.node("doc", null, [schema.node("footnote_definition", { label }, [words])]);
  expect(engine.serializeMarkdown(doc)).toBe(`[^${label}${label}]: a\n`);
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
    name: "a row that the cells above cover whole",
    table: tableOf(
      ["A", "B"],
      [
        { text: "c1", rowspan: 2 },
        { text: "c2", rowspan: 2 },
      ],
      [],
      ["e1", "e2"]
    ),
    reads: tableOf(["A", "B"], ["c1", "c2"], ["e1", "e2"]),
  },
  {
    name: "a cell wider than the heading row",
    table: tableOf(
      ["A"],
      [
        { text: "c1", colspan: 2 },
        { text: "c3", alignment: "center" },
      ]
    ),
    reads: tableOf(
      ["A", "", { text: "", alignment: "center" }],
      ["c1", "", { text: "c3", alignment: "center" }]
    ),
  },
  {
    name: "a cell wider than the server's widest",
    table: tableOf(["A"], [{ text: "c1", colspan: 1_000_000_000 }, "c2"]),
    reads: tableOf(
      ["A", ...Array.from({ length: 1000 }, () => "")],
      ["c1", ...Array.from({ length: 999 }, () => ""), "c2"]
    ),
  },
];

for (const { name, table, reads } of WIDE_TABLES) {
  test(`wide-cell: ${name} leaves each cell in its column`, async () => {
    await expectReadsBack(table, reads);
  });
}

test("wide-cell: a cell over 11,000 rows leaves each cell in its column", async () => {
  const rows = (text: string) => Array.from({ length: 11_000 }, () => [text, "c2"]);
  const [, ...below] = rows("").map(([, second]) => [second]);
  const table = tableOf(["A", "B"], [{ text: "c1", rowspan: 11_000 }, "c2"], ...below);
  const [, ...read] = rows("");
  expect(engine.serializeMarkdown(table)).toBe(
    engine.serializeMarkdown(tableOf(["A", "B"], ["c1", "c2"], ...read))
  );
});

test("wide-cell: the tables of one document grow by at most 10,000 cells in all", async () => {
  const { schema } = engine;
  const rows = Array.from({ length: 8 }, (_, index) => [`c${index}`]);
  const table = (end: Cell) => tableOf(["A"], ...rows, [end]).child(0);
  const wide = Array.from({ length: 4 }, () => table({ text: "end", colspan: 1000 }));
  const filled = table("end");
  const written = engine.serializeMarkdown(schema.node("doc", null, wide));
  const grown = engine.serializeMarkdown(schema.node("doc", null, wide.slice(0, 1)));
  const plain = engine.serializeMarkdown(schema.node("doc", null, [filled]));
  expect(grown.length).toBeGreaterThan(plain.length + 9_000);
  expect(written).toBe([grown, plain, plain, plain].join("\n"));
  expect(engine.serializeMarkdown(schema.node("doc", null, wide))).toBe(written);
  expect(await writtenByThePage(schema.node("doc", null, wide))).toBe(written);
});

test("wide-cell: a wide cell adds at most 10,000 cells to its table", async () => {
  const rows = Array.from({ length: 400 }, (_, index) => [`c${index}`]);
  const wide = tableOf(["A"], ...rows, [{ text: "end", colspan: 1000 }]);
  const written = engine.serializeMarkdown(wide);
  expect(written).toBe(engine.serializeMarkdown(tableOf(["A"], ...rows, ["end"])));
  expect(await writtenByThePage(wide)).toBe(written);
});
