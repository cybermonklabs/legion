import { expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  creatingEngine,
  expectWrittenTreeReadsBack,
  formulaSources,
  mathCanonicalData,
  withoutIds,
} from "./math-testdata";

function expectStableTreeReadsBack(
  engine: HeadlessProofEditor,
  tree: DocumentJSON,
  reader: HeadlessProofEditor,
  inspect: (written: string, back: ProseMirrorNode) => void
): void {
  const initial = documentFromJSON(engine.schema, tree);
  const before = structuredClone(initial.toJSON());
  const want = withoutIds(tree);
  let current = initial;
  let first = "";
  for (const save of [1, 2]) {
    const written = engine.serializeMarkdown(current);
    expect(initial.toJSON()).toEqual(before);
    if (save === 1) first = written;
    else expect(written).toBe(first);
    const back = reader.parseMarkdown(written);
    expect(withoutIds(back.toJSON())).toEqual(want);
    inspect(written, back);
    current = reader === engine ? back : documentFromJSON(engine.schema, back.toJSON());
  }
}

// Go's shared fused delimiter runs keep both adjacent marks through two saves, with a decimal
// reference only where the run's punctuation and letter would otherwise lose a mark. A formula
// anywhere in the document selects that writing, even for marks apart from the formula.
test("fused delimiter runs write Go's references and keep both marks", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.fused_delimiter_runs;
  expect(rows?.length ?? 0).toBeGreaterThan(0);
  for (const engine of engines) {
    for (const row of rows) expectWrittenTreeReadsBack(engine, row, reader);
  }
});

// These shared spellings retain noncharacters and controls without lossy references.
// Both readers keep the complete tree through a second save.
test("attention with no lossless reference keeps the whole tree in both readers", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.attention_without_lossless_reference;
  expect(rows.length).toBeGreaterThan(0);
  for (const engine of engines) {
    for (const row of rows) expectWrittenTreeReadsBack(engine, row, reader);
  }
});

// Go's shared attention marker rows: a component no closure of references holds in both readers
// takes the first palette of alternate markers that does, strong or emphasis written with `_`
// over whole spans, its references with it. Each writer here writes Go's text of the row, which
// the reader reads back as the tree, and a second save writes the same bytes; the live tree stays
// as it was.
test("attention markers keep every mark in both readers", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.attention_markers;
  expect(rows.length).toBeGreaterThan(0);
  for (const row of rows) {
    const { name, tree, written } = row;
    for (const engine of engines) {
      const original = documentFromJSON(engine.schema, tree);
      const before = original.toJSON();
      expect([name, engine.serializeMarkdown(original)]).toEqual([name, written]);
      expect(original.toJSON()).toEqual(before);
      expectWrittenTreeReadsBack(engine, row, reader);
    }
  }
});

// Whole-unit readback rejects locally settled partial palettes, including the two
// ends of a longer text whose delimiter pairing crosses reference components.
test("attention beyond the marker palettes keeps a common whole-unit spelling", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.attention_unmarked;
  expect(rows.length).toBeGreaterThan(0);
  for (const engine of engines) {
    for (const row of rows) expectWrittenTreeReadsBack(engine, row, reader);
  }
});

// A palette cannot change only part of a span or touch a text's own underscore.
// Each common whole-unit spelling reads back through both saves.
test("a palette beside a text's own underscore keeps the writer's markers", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.attention_marker_refusals;
  expect(rows.length).toBeGreaterThan(0);
  for (const engine of engines) {
    for (const row of rows) expectWrittenTreeReadsBack(engine, row, reader);
  }
});

// Strikethrough is a third attention kind, planned, referenced and separated as strong and
// emphasis are; a run a link label cannot hold is written outside the label; no reference beside an
// attention run is the base writer's own hexadecimal one; a mark's edge space stays inside it as a
// decimal reference; marks open in the serializer's order, an open mark outside the ones a text
// opens; an address beside a formula is bracketed, or an explicit link where no autolink takes it.
// Both writers write Go's text of each row, which reads back as its tree through a second save.
for (const list of [
  "attention_strikes",
  "attention_link_labels",
  "attention_references",
  "mark_edge_spaces",
  "attention_mark_orders",
  "autolink_addresses",
] as const) {
  test(`Go's ${list} rows are written alike and read back`, async () => {
    const reader = await creatingEngine();
    const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
    const rows = mathCanonicalData[list];
    expect(rows.length).toBeGreaterThan(0);
    for (const engine of engines) {
      for (const row of rows) expectWrittenTreeReadsBack(engine, row, reader);
    }
  });
}

test("a cell's edge references have the same attention spelling as Go", async () => {
  const reader = await creatingEngine();
  for (const engine of [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })]) {
    for (const row of mathCanonicalData.attention_cells) {
      const expected = row.written
        .split("\n")
        .filter((line) => line.startsWith("|"))
        .at(-1);
      expectStableTreeReadsBack(engine, row.tree, reader, (written) => {
        const cell = written
          .split("\n")
          .filter((line) => line.startsWith("|"))
          .at(-1);
        expect([row.name, cell?.replace(/ +\|$/, " |")]).toEqual([row.name, expected]);
      });
    }
  }
});

// A document with no formula keeps the base writer's bytes for a fused delimiter run: that run
// loses a mark on read-back, but the base defect is not this writer's to change.
test("a document with no formula writes a fused delimiter run with the base writer's bytes", async () => {
  const base = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const tree: DocumentJSON = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: "a.", marks: [{ type: "strong" }] },
          { type: "text", text: "e", marks: [{ type: "emphasis" }] },
        ],
      },
    ],
  };
  for (const engine of [base, await creatingEngine()]) {
    expect(engine.serializeMarkdown(documentFromJSON(engine.schema, tree))).toBe("**a.***e*\n");
  }
});

test("document BOM normalization stays separate from math text protection", async () => {
  const reader = await creatingEngine();
  const body = "$x$\n\n\uFEFFafter\n";
  expect(withoutIds(reader.parseMarkdown(`\uFEFF${body}`).toJSON())).toEqual(
    withoutIds(reader.parseMarkdown(body).toJSON())
  );
  const prose: DocumentJSON = {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text: "\uFEFFplain" }] }],
  };
  for (const engine of [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })]) {
    expect(engine.serializeMarkdown(documentFromJSON(engine.schema, prose))).toBe("\uFEFFplain\n");
  }
});

test("attention separators stay outside link labels and literal source bytes", async () => {
  const reader = await creatingEngine();
  for (const engine of [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })]) {
    for (const label of ["[**label \\[\\]()**](/target)", "[**label \\[\\]()**][target]"]) {
      const source =
        `$x[]()$ literal \\[\\]() ${label} *\`[]()\`* ![\\[\\]()](image) <!-- []() -->\n` +
        "\n[target]: /target\n";
      const original = reader.parseMarkdown(source);
      const paragraph = original.firstChild;
      if (paragraph === null) throw new Error("the source has no paragraph");
      const { schema } = reader;
      for (const prefix of ["!", "\\", "[", "literal []() ", "\uFEFF"]) {
        const children = [
          schema.text(prefix),
          schema.text(".", [schema.marks.strong.create()]),
          schema.text("\uFDD0\u0085", [schema.marks.emphasis.create()]),
          schema.text(".", [schema.marks.strong.create()]),
          schema.text(" "),
        ];
        paragraph.forEach((child) => {
          children.push(child);
        });
        const live = original.copy(Fragment.from(paragraph.copy(Fragment.fromArray(children))));
        expectStableTreeReadsBack(engine, live.toJSON(), reader, (written, back) => {
          expect(written).toContain("$x[]()$");
          expect(written).toContain("`[]()`");
          expect(written).toContain("<!-- []() -->");
          expect(formulaSources(back, "math_inline")).toEqual(["x[]()"]);
        });
      }
    }
  }
});

test("whole-cell readback checks attention even without a sibling boundary", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const original = reader.parseMarkdown("$x$\n\n| h |\n| --- |\n| A |\n");
  let at = -1;
  original.descendants((node, position) => {
    if (node.isText && node.text === "A") at = position;
    return at < 0;
  });
  if (at < 0) throw new Error("the table template has no A cell");
  const { schema } = reader;
  for (const children of [
    [schema.text("\u0085", [schema.marks.emphasis.create()])],
    [
      schema.text(".", [schema.marks.strong.create()]),
      schema.text("\uFDD0\u0085", [schema.marks.emphasis.create()]),
      schema.text(".", [schema.marks.strong.create()]),
    ],
  ]) {
    const live = original.replace(at, at + 1, new Slice(Fragment.fromArray(children), 0, 0));
    for (const engine of engines) {
      expectStableTreeReadsBack(engine, live.toJSON(), reader, (_written, back) => {
        expect(formulaSources(back, "math_inline")).toEqual(["x"]);
      });
    }
  }
});

test("attention requiring a separator in a math document keeps no-formula base output", async () => {
  const tree: DocumentJSON = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: ".", marks: [{ type: "strong" }] },
          { type: "text", text: "\uFDD0\u0085", marks: [{ type: "emphasis" }] },
          { type: "text", text: ".", marks: [{ type: "strong" }] },
        ],
      },
    ],
  };
  for (const engine of [
    await creatingEngine(),
    await createHeadlessProof({ blockSchema: serverBlockSchema }),
  ]) {
    expect(engine.serializeMarkdown(documentFromJSON(engine.schema, tree))).toBe(
      "**.***\uFDD0\u0085***.**\n"
    );
  }
});
