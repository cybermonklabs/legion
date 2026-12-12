import { beforeAll, expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { tableCodePipes } from "../src/table-code-pipes.js";
import { runs, serverBlockSchema } from "./block-schema-fixture.js";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
});

function code(text: string, marked: boolean): DocumentJSON {
  return {
    type: "text",
    text,
    marks: [
      ...(marked ? [{ type: "strong", attrs: { marker: "*" } }] : []),
      { type: "inlineCode" },
    ],
  };
}

function table(text: string, marked = false): DocumentJSON {
  const cell = (type: string, content: DocumentJSON[]): DocumentJSON => ({
    type,
    content: [{ type: "paragraph", content }],
  });
  return {
    type: "table",
    content: [
      { type: "table_header_row", content: [cell("table_header", [{ type: "text", text: "h" }])] },
      { type: "table_row", content: [cell("table_cell", [code(text, marked)])] },
    ],
  };
}

function doc(...content: DocumentJSON[]) {
  return documentFromJSON(engine.schema, { type: "doc", content });
}

const rows: readonly [string, readonly [string, boolean][]][] = [
  ["a|b", [["a|b", true]]],
  [
    "a\\|b",
    [
      ["a\\", true],
      ["|", false],
      ["b", true],
    ],
  ],
  ["a\\\\|b", [["a\\\\|b", true]]],
  [
    "a\\\\\\|b",
    [
      ["a\\\\\\", true],
      ["|", false],
      ["b", true],
    ],
  ],
  [
    "a\\|",
    [
      ["a\\", true],
      ["|", false],
    ],
  ],
  [
    "a\\|b\\|c",
    [
      ["a\\", true],
      ["|", false],
      ["b\\", true],
      ["|", false],
      ["c", true],
    ],
  ],
  [
    "`\\|`",
    [
      ["`\\", true],
      ["|", false],
      ["`", true],
    ],
  ],
];

test("the cell writer takes only pipes after odd backslash runs out of code", () => {
  for (const [text, expected] of rows) {
    for (const marked of [false, true]) {
      const written = engine.serializeMarkdown(doc(table(text, marked)));
      const back = engine.parseMarkdown(written);
      const paragraph = back.child(0).child(1).child(0).child(0);
      expect(runs(paragraph), JSON.stringify(written)).toEqual(
        expected.map(([run, inCode]) => ({
          text: run,
          marks: [...(marked ? ["strong"] : []), ...(inCode ? ["inlineCode"] : [])],
        }))
      );
      expect(engine.serializeMarkdown(back)).toBe(written);
      expect(tableCodePipes(back)).toEqual([]);
    }
  }
});

test("code-pipe facts keep source table and cell indexes and report each span once", () => {
  const found = tableCodePipes(
    doc(table("a\\|b\\|c"), {
      type: "blockquote",
      content: [table("a\\\\|b"), table("d\\|e", true)],
    })
  );
  expect(found).toEqual([
    { table: 0, row: 1, column: 0, code: "a\\|b\\|c" },
    { table: 2, row: 1, column: 0, code: "d\\|e" },
  ]);
});

test("a pipe after a backslash stays code outside a table cell", () => {
  const outside = doc({ type: "paragraph", content: [code("a\\|b", false)] });
  const written = engine.serializeMarkdown(outside);
  expect(written).toBe("`a\\|b`\n");
  expect(runs(engine.parseMarkdown(written).child(0))).toEqual([
    { text: "a\\|b", marks: ["inlineCode"] },
  ]);
  expect(tableCodePipes(outside)).toEqual([]);
});
