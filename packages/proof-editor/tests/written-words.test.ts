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

async function expectReadsBack(doc: ProseMirrorNode, reading = doc): Promise<string> {
  const written = engine.serializeMarkdown(doc);
  expect(
    shape(engine.parseMarkdown(written)),
    `written as ${JSON.stringify(written)}`
  ).toEqual(shape(reading));
  expect(await writtenByThePage(doc)).toBe(written);
  return written;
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
  "byte-order-mark": ["&#xFEFF;a", "&#xFEFF;# a", "&#xFEFF;**a**", "&#xFEFF;", "&#xFEFF;&#xFEFF;a"],
  "return-written": [
    "a&#13;",
    "&#13;a",
    "&#13;",
    "# a&#13;",
    "- a\n\n  b&#13;",
    "| &#13; |\n| - |",
  ],
  "backslash-letter": ["\\a*_*", "\\a**_**", "\\\\\\a*_*", "# \\a*_*", "| \\a*_* |\n| - |"],
  "table-after-pipes": [
    "- ] a   | b |\n--- | - |\n  | ------- | - |",
    "- a \\| b\n  | --- | - |\n  | - | - |",
    "1. a | b\n   \\--- | -\n   | - | - |",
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

const RETURNS_INSIDE = [
  "a&#13;b",
  "# a&#13;b",
  "**a&#13;b**",
  "[a&#13;b](u)",
  "![a&#13;b](u)",
  '[a](u "b&#13;c")',
];

test("return-written: a carriage return inside words is written as its code", async () => {
  for (const text of RETURNS_INSIDE) {
    expect(await expectReadsBack(engine.parseMarkdown(text))).not.toContain("\r");
  }
});

const { nodes } = engine.schema;

function paragraphOf(...content: ProseMirrorNode[]): ProseMirrorNode {
  return engine.schema.node("paragraph", null, content);
}

type Cell = string | { readonly text: string; readonly across?: number; readonly down?: number };

function tableOf(...rows: readonly (readonly Cell[])[]): ProseMirrorNode {
  const written = rows.map((row, index) => {
    const [rowType, cellType] =
      index === 0
        ? [nodes.table_header_row, nodes.table_header]
        : [nodes.table_row, nodes.table_cell];
    return rowType?.create(
      null,
      row.map((cell) => {
        const { text, across = 1, down = 1 } = typeof cell === "string" ? { text: cell } : cell;
        const words = text === "" ? [] : [engine.schema.text(text)];
        return cellType?.create(
          { colspan: across, rowspan: down },
          paragraphOf(...words)
        ) as ProseMirrorNode;
      })
    ) as ProseMirrorNode;
  });
  return engine.schema.node("doc", null, [engine.schema.node("table", null, written)]);
}

const WIDE_TABLES: readonly { name: string; table: ProseMirrorNode; reads: ProseMirrorNode }[] = [
  {
    name: "a cell over two columns",
    table: tableOf(["A", "B", "C"], [{ text: "c1", across: 2 }, "c3"]),
    reads: tableOf(["A", "B", "C"], ["c1", "", "c3"]),
  },
  {
    name: "a cell over two rows",
    table: tableOf(["A", "B"], [{ text: "c1", down: 2 }, "c2"], ["d2"]),
    reads: tableOf(["A", "B"], ["c1", "c2"], ["", "d2"]),
  },
  {
    name: "a heading over two columns",
    table: tableOf([{ text: "A", across: 2 }, "C"], ["c1", "c2", "c3"]),
    reads: tableOf(["A", "", "C"], ["c1", "c2", "c3"]),
  },
  {
    name: "a cell over two columns and two rows",
    table: tableOf(["A", "B", "C"], ["c1", { text: "c2", across: 2, down: 2 }], ["d1"]),
    reads: tableOf(["A", "B", "C"], ["c1", "c2", ""], ["d1", "", ""]),
  },
  {
    name: "a cell wider than the heading row",
    table: tableOf(["A"], [{ text: "c1", across: 2 }, "c3"]),
    reads: tableOf(["A", "", ""], ["c1", "", "c3"]),
  },
];

for (const { name, table, reads } of WIDE_TABLES) {
  test(`wide-cell: ${name} leaves the cells after it in their columns`, async () => {
    await expectReadsBack(table, reads);
  });
}
