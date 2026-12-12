import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { canonicalInlineSource, inlineFormulaMarkdown, readsBackAsItself } from "../src/math";
import { serverBlockSchema, mathBlockSchema as stagedSchema } from "./block-schema-fixture";
import { type CostShape, growthStep, parsedWithinCostBounds } from "./cpu-time";
import {
  type MathWrittenTree,
  mathCanonicalData,
  mathLargeCanonicalRows,
  mathPropertyRows,
  mathTakenDelimiterRows,
} from "./math-testdata";

let blockNumber = 0;
const creatingEngine = () =>
  createHeadlessProof({ blockSchema: stagedSchema, blockId: () => `b-${++blockNumber}` });

// Each document holds one formula whose source is X, in each place a formula stands.
const inlineContainers = {
  "top level": inlineFormulaMarkdown("X", false),
  "tight list item": "- Item $X$ after\n- Next\n",
  quote: "> Before $X$ after.\n",
  "table cell": "| h |\n| --- |\n| Before $X$ after |\n",
};
const displayContainers = {
  "top level": "Above.\n\n$$\nX\n$$\n\nBelow.\n",
  "tight list item": "- Item\n  $$\n  X\n  $$\n- Next\n",
  quote: "> $$\n> X\n> $$\n",
};

function withoutIds(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutIds);
  if (value === null || typeof value !== "object") return value;
  const out: Record<string, unknown> = {};
  for (const [key, inner] of Object.entries(value)) {
    if (key !== "blockId") out[key] = withoutIds(inner);
  }
  return out;
}

/** `template` with its formula of `type` whose source is X holding `source`, or no formula. */
function withSource(template: ProseMirrorNode, type: string, source: string | null) {
  let at = -1;
  template.descendants((node, pos) => {
    if (node.type.name === type && node.textContent === "X") at = pos;
    return at < 0;
  });
  const formula = template.nodeAt(at);
  if (formula === null) throw new Error(`the template holds no ${type} whose source is X`);
  if (source === null) return template.replace(at, at + formula.nodeSize, Slice.empty);
  const text = new Slice(Fragment.from(template.type.schema.text(source)), 0, 0);
  return template.replace(at + 1, at + formula.nodeSize - 1, text);
}

function formulaSources(doc: ProseMirrorNode, type: "math_inline" | "math_block"): string[] {
  const sources: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === type) sources.push(node.textContent);
  });
  return sources;
}

// Each generated source, written in each place a formula stands by the creating engine's writer,
// reads back through its parser: an inline source as its canonical form, a cell's in a table cell,
// or as no formula where that is empty, line endings and pipes included, and a display source as
// it was written.
test("each generated source reads back through the creating engine's writer and parser", async () => {
  const engine = await creatingEngine();
  const failures: string[] = [];
  for (const [type, containers] of [
    ["math_inline", inlineContainers],
    ["math_block", displayContainers],
  ] as const) {
    for (const [place, markdown] of Object.entries(containers)) {
      const template = engine.parseMarkdown(markdown);
      for (const { source } of mathPropertyRows) {
        const tree = withSource(template, type, source);
        const canonical =
          type === "math_inline" ? canonicalInlineSource(source, place === "table cell") : source;
        const want = withSource(template, type, canonical === "" ? null : canonical);
        const written = engine.serializeMarkdown(tree);
        const back = engine.parseMarkdown(written);
        if (JSON.stringify(withoutIds(back.toJSON())) !== JSON.stringify(withoutIds(want.toJSON())))
          failures.push(
            `${type} in a ${place}: ${JSON.stringify(source)} as ${JSON.stringify(written)}`
          );
      }
    }
  }
  expect(failures.slice(0, 12)).toEqual([]);
});

// Go's canonical forms for every shared row and property source, and their fixed points.
test("the canonical form of an inline source is Go's", () => {
  for (const { source, cell, canonical } of [
    ...mathCanonicalData.canonical,
    ...mathCanonicalData.dollar_macros,
    ...mathCanonicalData.cell_verb_arguments,
    ...mathLargeCanonicalRows,
  ]) {
    expect([source, cell, canonicalInlineSource(source, cell)]).toEqual([source, cell, canonical]);
    expect([canonical, cell, canonicalInlineSource(canonical, cell)]).toEqual([
      canonical,
      cell,
      canonical,
    ]);
  }
  for (const { source, canonical, cell_canonical } of mathPropertyRows) {
    for (const [cell, want] of [
      [false, canonical],
      [true, cell_canonical],
    ] as const) {
      expect([source, cell, canonicalInlineSource(source, cell)]).toEqual([source, cell, want]);
      expect([want, cell, canonicalInlineSource(want, cell)]).toEqual([want, cell, want]);
    }
  }
});

// Every shared, large and property source is written between dollars, in a one-column cell and
// outside one, and read by the creating engine. Each inline formula it gives keeps its bytes in its
// canonical form, whether the spelling holds the whole source as one formula or splits it into
// several or none. The engine holds the whole source as one formula exactly where
// readsBackAsItself says so. The spellings the engine refuses give no formula, and are counted.
test("canonical sources keep every source the dollar reader already holds", async () => {
  const engine = await creatingEngine();
  const rows = [
    ...mathCanonicalData.canonical,
    ...mathCanonicalData.dollar_macros,
    ...mathLargeCanonicalRows,
    ...mathTakenDelimiterRows,
    ...mathPropertyRows.flatMap(({ source }) => [false, true].map((cell) => ({ source, cell }))),
  ];
  const clip = (text: string) => (text.length > 160 ? `${text.slice(0, 160)}…` : text);
  const failures: string[] = [];
  let formulas = 0;
  let whole = 0;
  let refused = 0;
  for (const [index, { source, cell }] of rows.entries()) {
    const markdown = inlineFormulaMarkdown(source, cell);
    const read: { source: string; cell: boolean }[] = [];
    const walk = (node: ProseMirrorNode, inCell: boolean): void => {
      if (node.type.name === "math_inline") {
        read.push({ source: node.textContent, cell: inCell });
        return;
      }
      const here = inCell || node.type.name === "table_cell" || node.type.name === "table_header";
      node.forEach((child) => {
        walk(child, here);
      });
    };
    let doc: ProseMirrorNode | undefined;
    try {
      doc = engine.parseMarkdown(markdown);
    } catch {
      refused++;
    }
    if (doc !== undefined) walk(doc, false);
    for (const formula of read) {
      formulas++;
      const canonical = canonicalInlineSource(formula.source, formula.cell);
      if (canonical !== formula.source) {
        failures.push(
          `row ${index} cell=${formula.cell}: ${JSON.stringify(clip(formula.source))} became ${JSON.stringify(clip(canonical))}`
        );
      }
    }
    const one = read.length === 1 && read[0].source === source;
    if (one) whole++;
    if (readsBackAsItself(source, cell) !== one) {
      failures.push(
        `row ${index} cell=${cell}: readsBackAsItself(${JSON.stringify(clip(source))}) is not ${one}`
      );
    }
  }
  console.info(
    `${rows.length} spellings: ${whole} read as their whole source, ${formulas} formulas kept their bytes, ${refused} refused by the engine`
  );
  expect(failures.slice(0, 12)).toEqual([]);
  expect([formulas > 0, whole > 0]).toEqual([true, true]);
});

// Each readable verb spelling is read from Markdown and written back between the same dollars,
// byte for byte, in a table cell and outside one; a table's padding may change around it.
test("readable verb dollar spellings keep their bytes inside and outside cells", async () => {
  const engine = await creatingEngine();
  for (const source of ["\\verb?a?", "\\verb.a.", "\\verb#a#", "\\verb-x-", "\\verb!a|b!"]) {
    for (const cell of [false, true]) {
      const spelling = `$${cell ? source.replaceAll("|", "\\|") : source}$`;
      const markdown = inlineFormulaMarkdown(source, cell);
      expect([source, cell, readsBackAsItself(source, cell)]).toEqual([source, cell, true]);
      expect([source, cell, canonicalInlineSource(source, cell)]).toEqual([source, cell, source]);
      const tree = engine.parseMarkdown(markdown);
      const written = engine.serializeMarkdown(tree);
      expect([markdown, written.includes(spelling)]).toEqual([markdown, true]);
      expect(withoutIds(engine.parseMarkdown(written).toJSON())).toEqual(withoutIds(tree.toJSON()));
    }
  }
});

function expectCanonicalReadBack(
  engine: HeadlessProofEditor,
  canonical: string,
  cell: boolean
): void {
  const markdown = inlineFormulaMarkdown(canonical, cell);
  const tree = engine.parseMarkdown(markdown);
  const sources = formulaSources(tree, "math_inline");
  expect(sources.length).toBe(1);
  expect(sources[0] === canonical).toBe(true);
  expect(withoutIds(engine.parseMarkdown(engine.serializeMarkdown(tree)).toJSON())).toEqual(
    withoutIds(tree.toJSON())
  );
}

// The dollar-macro rows are an open case whose drawing no test here compares; both writers still
// agree on them, each canonical form is its own, and it reads back.
test("open dollar-macro canonical forms read back in a cell and outside one", async () => {
  const engine = await creatingEngine();
  for (const { canonical, cell } of mathCanonicalData.dollar_macros) {
    expectCanonicalReadBack(engine, canonical, cell);
  }
});

test("macro and accent verb arguments agree with Go, are fixed and read back as one formula", async () => {
  const engine = await creatingEngine();
  for (const row of mathCanonicalData.cell_verb_arguments) {
    const { name, source, canonical, cell, accepted_scope } = row;
    expect([name, cell, accepted_scope]).toEqual([
      name,
      cell,
      cell ? "cell-verb-argument" : "strict",
    ]);
    expect([name, cell, canonicalInlineSource(source, cell)]).toEqual([name, cell, canonical]);
    expect([name, cell, canonicalInlineSource(canonical, cell)]).toEqual([name, cell, canonical]);
    expectCanonicalReadBack(engine, canonical, cell);
    const template = engine.parseMarkdown(
      cell ? inlineContainers["table cell"] : inlineContainers["top level"]
    );
    const tree = withSource(template, "math_inline", source);
    const read = formulaSources(
      engine.parseMarkdown(engine.serializeMarkdown(tree)),
      "math_inline"
    );
    expect([name, cell, read]).toEqual([name, cell, [canonical]]);
  }
});

// The character a `\char` takes after its backtick keeps its canonical spelling through the
// creating engine: an escaped pipe, which a cell writes as the pipe alone, and whitespace, a
// control space or a no-break space that ends the source, written as the character's number. Each
// form is its own canonical form, reads back as one formula, and is what the writer writes of the
// source.
test("the character a char takes is written as its canonical form and reads back as one formula", async () => {
  const engine = await creatingEngine();
  const sources = [
    "\\char`\\|",
    "\\char`\\|\\|b",
    "\\char` ",
    "\\char`\\ ",
    "\\char`\t",
    "\\char`\n",
    "\\char`\u00a0",
  ];
  const rows = mathCanonicalData.canonical.filter(({ source }) => sources.includes(source));
  expect(rows.length).toBe(sources.length * 2);
  for (const { source, cell, canonical } of rows) {
    const forms = [canonicalInlineSource(source, cell), canonicalInlineSource(canonical, cell)];
    expect([source, cell, ...forms]).toEqual([source, cell, canonical, canonical]);
    expectCanonicalReadBack(engine, canonical, cell);
    const template = engine.parseMarkdown(
      cell ? inlineContainers["table cell"] : inlineContainers["top level"]
    );
    const tree = withSource(template, "math_inline", source);
    const read = formulaSources(
      engine.parseMarkdown(engine.serializeMarkdown(tree)),
      "math_inline"
    );
    expect([source, cell, read]).toEqual([source, cell, [canonical]]);
  }
});

test("exhausted-delimiter splits read back in a cell and outside one", async () => {
  const engine = await creatingEngine();
  for (const { canonical, cell } of mathLargeCanonicalRows) {
    expectCanonicalReadBack(engine, canonical, cell);
  }
});

test("joined lines that reserve all but one delimiter keep closed verb content and read back", async () => {
  const engine = await creatingEngine();
  for (const { source, cell, canonicalSHA256 } of mathTakenDelimiterRows) {
    expect(new TextEncoder().encode(source).length).toBeLessThan(1 << 20);
    expect(source.match(/\\verb/g)?.length).toBe(63_317);
    const canonical = canonicalInlineSource(source, cell);
    expect(/[\u2028\u2029]/.test(canonical)).toBe(false);
    expect(createHash("sha256").update(canonical).digest("hex")).toBe(canonicalSHA256);
    expect(canonicalInlineSource(canonical, cell) === canonical).toBe(true);
    expectCanonicalReadBack(engine, canonical, cell);
  }
});

// pmdoc's TestMathCellVertLeavesTheBarFreeForAnUnclosedVerbsDelimiter: in a cell, an unclosed verb
// whose content holds every listed delimiter takes a fallback one, and the escaped pipe of its
// content is then written `\Vert`, which leaves the `|` free: the verb takes that `|`, as Go's
// canonical form does. That form is its own and reads back as the cell's one formula.
test("in a cell an unclosed verb takes the bar a written Vert leaves free, as Go writes it", async () => {
  const engine = await creatingEngine();
  const source = "\\verb#!+/:;=\\|x ";
  const canonical = "\\verb|!+/:;=\\Vert x";
  expect(canonicalInlineSource(source, true)).toBe(canonical);
  expect(canonicalInlineSource(canonical, true)).toBe(canonical);
  expectCanonicalReadBack(engine, canonical, true);
});

// Go's unicode.IsSpace answer for each character of pmdoc's TestMathCanonicalInlineSource, which
// holds its own rule and parser to it: the canonical form drops exactly the whitespace the dollar
// rule refuses beside a dollar.
test("the canonical form drops the whitespace the dollar rule refuses, as Go's does", async () => {
  const engine = await creatingEngine();
  const formulas = (markdown: string) => {
    let count = 0;
    engine.parseMarkdown(markdown).descendants((node) => {
      if (node.type.name === "math_inline") count++;
    });
    return count;
  };
  for (const { edge, space } of mathCanonicalData.edges) {
    const name = edge.codePointAt(0)?.toString(16);
    expect([name, canonicalInlineSource(`${edge}y${edge}`) === "y"]).toEqual([name, space]);
    expect([name, formulas(`a $${edge}y$ b\n`), formulas(`a $y${edge}$ b\n`)]).toEqual([
      name,
      space ? 0 : 1,
      space ? 0 : 1,
    ]);
  }
});

// Go's shared dollar rows hold both parsers to Pandoc's first-dollar tries, backslash pairs,
// held text groups, and escaped or referenced dollars before a formula. Each writing reads back.
test("inline dollar tries and their writing read as Pandoc reads them", async () => {
  const engine = await creatingEngine();
  const inline = (doc: ProseMirrorNode) => {
    const read: [string, string][] = [];
    doc.descendants((node) => {
      if (node.type.name === "math_inline") read.push(["formula", node.textContent]);
      else if (node.isText) read.push(["text", node.text ?? ""]);
      return node.type.name !== "math_inline";
    });
    return read;
  };
  for (const { markdown, reads: want, written } of mathCanonicalData.dollars_before_a_formula) {
    const doc = engine.parseMarkdown(markdown);
    expect([markdown, inline(doc)]).toEqual([markdown, want]);
    expect([markdown, engine.serializeMarkdown(doc)]).toEqual([markdown, written]);
    expect(inline(engine.parseMarkdown(written))).toEqual(inline(doc));
  }
});

/**
 * Holds an engine to one of Go's shared written trees: it writes the live tree as exactly
 * the text Go writes, which the grammar-aware reader reads as the row's tree, and a second save
 * writes the same text. A reading build can write stored formulas without creating them on parse.
 */
function expectWrittenTreeReadsBack(
  engine: HeadlessProofEditor,
  row: MathWrittenTree,
  reader = engine
): void {
  const { name, tree, written, reads } = row;
  const want = withoutIds(documentFromJSON(engine.schema, reads ?? tree).toJSON());
  let current = documentFromJSON(engine.schema, tree);
  for (const save of [1, 2]) {
    const actual = engine.serializeMarkdown(current);
    expect([name, save, actual]).toEqual([name, save, written]);
    const back = reader.parseMarkdown(actual);
    current = reader === engine ? back : documentFromJSON(engine.schema, back.toJSON());
    expect([name, save, withoutIds(current.toJSON())]).toEqual([name, save, want]);
  }
}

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

// Go's shared formulas holding U+0000, an inline and a display one: the creating engine reads the
// character as U+FFFD, as CommonMark reads it, both in the text that holds U+0000 and in Go's
// writing, and writes the live source with U+FFFD in that place, as Go writes it, its one change.
// That writing reads back as the source with U+FFFD there, and a second save writes the same bytes.
test("a formula's U+0000 is read and written as U+FFFD, as Go reads and writes it", async () => {
  const engine = await creatingEngine();
  expect(mathCanonicalData.nul_formulas.length).toBeGreaterThan(0);
  for (const row of mathCanonicalData.nul_formulas) {
    const want = withoutIds(documentFromJSON(engine.schema, row.reads ?? row.tree).toJSON());
    for (const markdown of [row.written.replaceAll("\uFFFD", "\u0000"), row.written]) {
      const read = withoutIds(engine.parseMarkdown(markdown).toJSON());
      expect([row.name, markdown, read]).toEqual([row.name, markdown, want]);
    }
    expectWrittenTreeReadsBack(engine, row);
  }
});

// Go's shared text ending in a backslash right before a formula: the creating engine writes that
// backslash escaped, as Go writes it, since a bare one would escape the formula's opening dollar.
// The writing reads back as the same text and formula, and a second save writes the same bytes.
test("a backslash ending the text before a formula is written escaped, as Go writes it, and reads back", async () => {
  const engine = await creatingEngine();
  expect(mathCanonicalData.trailing_backslashes.length).toBeGreaterThan(0);
  for (const row of mathCanonicalData.trailing_backslashes) expectWrittenTreeReadsBack(engine, row);
});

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
// over whole spans, its references with it. Each writer here writes the browser's text of the row
// (browser_written, or Go's own where they agree), which the reader reads back as the tree, and a
// second save writes the same bytes; the live tree stays as it was. The reader reads Go's own text
// as the tree too, and Go reads the browser's.
test("attention markers keep every mark in both readers", async () => {
  const reader = await creatingEngine();
  const engines = [reader, await createHeadlessProof({ blockSchema: serverBlockSchema })];
  const rows = mathCanonicalData.attention_markers;
  expect(rows.length).toBeGreaterThan(0);
  for (const row of rows) {
    const { name, tree } = row;
    const goWritten = row.written;
    const written = row.browser_written ?? goWritten;
    for (const engine of engines) {
      const original = documentFromJSON(engine.schema, tree);
      const before = original.toJSON();
      expect([name, engine.serializeMarkdown(original)]).toEqual([name, written]);
      expect(original.toJSON()).toEqual(before);
      expectWrittenTreeReadsBack(engine, { name, tree, written, reads: tree }, reader);
    }
    const want = withoutIds(documentFromJSON(reader.schema, tree).toJSON());
    const read = withoutIds(reader.parseMarkdown(goWritten).toJSON());
    expect([name, goWritten, read]).toEqual([name, goWritten, want]);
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

// Go's shared line-ending rows: no formula crosses a CR, a CR LF or an LF, a balanced `\text{`
// group ends at one, and a try after one reads its own line's groups, as Go's reader reads them.
test("an inline formula ends at every line ending, as Go's reader ends it", async () => {
  const engine = await creatingEngine();
  for (const { markdown, formulas } of mathCanonicalData.line_endings) {
    const read = formulaSources(engine.parseMarkdown(markdown), "math_inline");
    expect([markdown, read]).toEqual([markdown, formulas]);
  }
});

// Both readers take each named source's paragraph and both table spellings as that one formula.
// The browser writes the paragraph back byte for byte and either table as exactly its padded
// spelling, header and delimiter included, and a second save of what it wrote changes nothing; no
// output normalization hides a difference.
test("named sources read as Go reads them and write the exact paragraph and browser table", async () => {
  const engine = await creatingEngine();
  for (const row of mathCanonicalData.named_texts) {
    const { paragraph, markdown, browser_markdown, formulas } = row;
    const pairs: [string, string][] = [
      [paragraph, paragraph],
      [markdown, browser_markdown],
      [browser_markdown, browser_markdown],
    ];
    for (const [input, want] of pairs) {
      let written = input;
      let previous: unknown;
      for (const save of [1, 2]) {
        const doc = engine.parseMarkdown(written);
        const read = formulaSources(doc, "math_inline");
        expect([input, save, read]).toEqual([input, save, formulas]);
        const tree = withoutIds(doc.toJSON());
        if (previous !== undefined) expect([input, save, tree]).toEqual([input, save, previous]);
        previous = tree;
        written = engine.serializeMarkdown(doc);
        expect([input, save, written]).toEqual([input, save, want]);
      }
    }
  }
});

/** The type names of the blocks around the first node of `type` in `doc`, outermost first. */
function typesAround(doc: ProseMirrorNode, type: string): string[] {
  const around: string[] = [];
  let found = false;
  doc.descendants((node, pos) => {
    if (found) return false;
    if (node.type.name !== type) return true;
    found = true;
    const at = doc.resolve(pos);
    for (let depth = 1; depth <= at.depth; depth++) around.push(at.node(depth).type.name);
    return false;
  });
  return around;
}

// Go's shared containers hold a display formula whose source has a lone CR or a CR LF: a typed
// block, a spread list item and a quote in a footnote definition. The creating engine writes the
// containers' prefix after a lone CR as after a line feed, and the writing reads back as the same
// tree, the formula's source CR for CR. A second save writes the same bytes.
test("a display formula's carriage returns read back in a typed block, a spread list item and a quote in a footnote", async () => {
  const engine = await creatingEngine();
  expect(mathCanonicalData.display_line_ending_containers.length).toBeGreaterThan(0);
  for (const {
    name: place,
    markdown,
    around,
  } of mathCanonicalData.display_line_ending_containers) {
    const template = engine.parseMarkdown(markdown);
    expect([place, typesAround(template, "math_block")]).toEqual([place, around]);
    template.descendants((node) => {
      if (node.type.name === "list_item") expect([place, node.attrs.spread]).toEqual([place, true]);
      return true;
    });
    for (const source of ["a\rb", "a\r\nb"]) {
      const tree = withSource(template, "math_block", source);
      const want = withoutIds(tree.toJSON());
      let current = tree;
      let first: string | undefined;
      for (const save of [1, 2]) {
        const written = engine.serializeMarkdown(current);
        first ??= written;
        expect([place, source, save, written]).toEqual([place, source, save, first]);
        current = engine.parseMarkdown(written);
        expect([place, source, save, formulaSources(current, "math_block")]).toEqual([
          place,
          source,
          save,
          [source],
        ]);
        expect([place, source, save, withoutIds(current.toJSON())]).toEqual([
          place,
          source,
          save,
          want,
        ]);
      }
    }
  }
});

// Go's shared math fences: a creating build reads each as a display formula without its last line
// ending, a CR LF taken off whole and every CR before it kept. Quotes, spread list items and quotes
// inside footnotes take their prefixes after a lone CR as after an LF. Each formula is written as
// the same dollar fence Go writes, except a list's bullet marker, and reads back as the same source.
test("a math fence's formula holds none of its last line ending, as Go's does", async () => {
  const engine = await creatingEngine();
  for (const { markdown, source, written, browser_written } of mathCanonicalData.fence_endings) {
    const doc = engine.parseMarkdown(markdown);
    expect([markdown, formulaSources(doc, "math_block")]).toEqual([markdown, [source]]);
    const output = engine.serializeMarkdown(doc);
    expect([markdown, output]).toEqual([markdown, browser_written ?? written]);
    expect([written, formulaSources(engine.parseMarkdown(written), "math_block")]).toEqual([
      written,
      [source],
    ]);
    if (output !== written) {
      expect([output, formulaSources(engine.parseMarkdown(output), "math_block")]).toEqual([
        output,
        [source],
      ]);
    }
  }
});

// Go's shared kept texts: the creating engine reads each text's formulas from it as Go reads them
// and writes the text exactly as the row says the browser does, Go's spelling where the row names
// no browser spelling. Reading that writing back gives the same formulas and tree, and a second
// save of it changes nothing.
test("a kept text's formulas read as Go reads them and the text writes back exactly", async () => {
  const engine = await creatingEngine();
  expect(mathCanonicalData.kept_formula_texts.length).toBeGreaterThan(0);
  for (const row of mathCanonicalData.kept_formula_texts) {
    const { markdown, formulas, written, browser_written } = row;
    const want = browser_written ?? written;
    let current = markdown;
    let previous: unknown;
    for (const save of [1, 2]) {
      const doc = engine.parseMarkdown(current);
      expect([markdown, save, formulaSources(doc, "math_inline")]).toEqual([
        markdown,
        save,
        formulas,
      ]);
      const tree = withoutIds(doc.toJSON());
      if (previous !== undefined)
        expect([markdown, save, tree]).toEqual([markdown, save, previous]);
      previous = tree;
      current = engine.serializeMarkdown(doc);
      expect([markdown, save, current]).toEqual([markdown, save, want]);
      const back = engine.parseMarkdown(current);
      expect([
        markdown,
        save,
        formulaSources(back, "math_inline"),
        withoutIds(back.toJSON()),
      ]).toEqual([markdown, save, formulas, tree]);
    }
  }
});

// These shared texts check only formula sources: the browser's autolink writer can change an
// address without changing the formula before it. Check the initial read and the read of each
// of two saves, without accepting a particular spelling or link value.
test("kept formula sources survive each write and the next read", async () => {
  const engine = await creatingEngine();
  expect(mathCanonicalData.kept_formula_sources.length).toBeGreaterThan(0);
  for (const { markdown, formulas } of mathCanonicalData.kept_formula_sources) {
    let doc = engine.parseMarkdown(markdown);
    expect([markdown, formulaSources(doc, "math_inline")]).toEqual([markdown, formulas]);
    for (const save of [1, 2]) {
      const written = engine.serializeMarkdown(doc);
      doc = engine.parseMarkdown(written);
      expect([markdown, save, written, formulaSources(doc, "math_inline")]).toEqual([
        markdown,
        save,
        written,
        formulas,
      ]);
    }
  }
});

// The shared boundary rows compare complete trees, including surrounding marks and later nodes.
// Two writes retain every protective prose escape and every contextual source spelling. Go's
// spelling, where Go writes the tree, reads here as Go reads it.
test("held text groups stop at every written formula boundary", async () => {
  const engine = await creatingEngine();
  for (const row of mathCanonicalData.boundaries) {
    const { name, tree, canonical, written, browser_written, browser_canonical } = row;
    const original = documentFromJSON(engine.schema, tree);
    const before = original.toJSON();
    const want = withoutIds(
      documentFromJSON(engine.schema, browser_canonical ?? canonical).toJSON()
    );
    // The existing writers pad table columns differently. Keep formula bytes and escapes in
    // the comparison, ignoring only column padding and delimiter-row dash widths.
    const spelling = (value: string) =>
      original.firstChild?.type.name === "table"
        ? value
            .split("\n")
            .map((line) => {
              const padded = line.replace(/[ \t]*\|[ \t]*/g, "|");
              return /^\|(?:[:-]+\|)+$/.test(padded) ? padded.replace(/-+/g, "-") : padded;
            })
            .join("\n")
        : value;
    let current = original;
    for (let pass = 0; pass < 2; pass++) {
      const actual = engine.serializeMarkdown(current);
      expect([name, spelling(actual)]).toEqual([name, spelling(browser_written ?? written)]);
      current = engine.parseMarkdown(actual);
      expect([name, withoutIds(current.toJSON())]).toEqual([name, want]);
    }
    expect(original.toJSON()).toEqual(before);
    if (written !== "")
      expect([name, withoutIds(engine.parseMarkdown(written).toJSON())]).toEqual([
        name,
        withoutIds(documentFromJSON(engine.schema, canonical).toJSON()),
      ]);
  }
});

test("soft breaks keep exact formula bytes when a later boundary needs a line slot", async () => {
  const engine = await creatingEngine();
  const named = new Set(["later formula", "prose after formula"]);
  for (const row of mathCanonicalData.boundaries) {
    if (!named.delete(row.name)) continue;
    const original = documentFromJSON(engine.schema, row.tree);
    const canonical = documentFromJSON(engine.schema, row.canonical);
    const insert = (doc: ProseMirrorNode, space: boolean) => {
      const children: ProseMirrorNode[] = [];
      doc.firstChild?.forEach((child, _offset, index) => {
        if (index === 1)
          children.push(
            space
              ? engine.schema.text(" ")
              : engine.schema.nodes.hardbreak.create({ isInline: true })
          );
        children.push(child);
      });
      return doc.copy(Fragment.from(doc.firstChild?.copy(Fragment.fromArray(children))));
    };
    const live = insert(original, false);
    const before = live.toJSON();
    const want = withoutIds(insert(canonical, true).toJSON());
    // Both spaces still read back. The last one ends the line and the preceding one is
    // protected from line-end trimming (Go spells its reference as &#32;).
    const written =
      row.name === "later formula" ? "$\\text{a$&#x20;\n$}$\n" : row.written.replace("$ ", "$  ");
    let current = live;
    for (let pass = 0; pass < 2; pass++) {
      expect(engine.serializeMarkdown(current)).toBe(written);
      current = engine.parseMarkdown(written);
      expect(withoutIds(current.toJSON())).toEqual(want);
    }
    expect(live.toJSON()).toEqual(before);
  }
  expect([...named], "the named boundary rows that no row of the shared file holds").toEqual([]);
});

// A text LF draws as a hard break. Preserve that line slot before HTML, matching Go, instead
// of flattening it to a space and changing the formula's source.
test("a text's line ending before raw HTML keeps the formula source through a line slot", async () => {
  const engine = await creatingEngine();
  const row = mathCanonicalData.boundaries.find(
    ({ name }) => name === "text line ending before raw HTML"
  );
  expect(row).toBeDefined();
  if (row === undefined) throw new Error("the shared text-LF boundary row is missing");
  expect(row.written).toBe('$\\text{a$x\\\n<i data-x="}">\n');
  const original = documentFromJSON(engine.schema, row.tree);
  const before = original.toJSON();
  let current = original;
  for (let pass = 0; pass < 2; pass++) {
    expect(engine.serializeMarkdown(current)).toBe(row.written);
    current = engine.parseMarkdown(row.written);
    expect(formulaSources(current, "math_inline")).toEqual(["\\text{a"]);
    expect(withoutIds(current.toJSON())).toEqual(
      withoutIds(documentFromJSON(engine.schema, row.canonical).toJSON())
    );
  }
  expect(original.toJSON()).toEqual(before);
});

// The browser's twin of Go's TestMathDigitRightAfterAFormulaIsWrittenAsAReference: a formula's
// closing `$` before a digit closes nothing, so the creating engine writes the digit that opens a
// text right after a formula, with no mark syntax between, as the reference Go writes. It reads
// that writing, Go's bytes, back as the same tree, and a second save writes the same bytes. A digit
// that a mark's syntax, a space or a text dollar keeps apart from a formula is written as it is,
// and so is a price in the base grammar.
test("a digit right after a formula is written as Go's reference and reads back", async () => {
  const creating = await creatingEngine();
  const base = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const strong = [{ type: "strong", attrs: { marker: "*" } }];
  const formula = (marks?: DocumentJSON["marks"]): DocumentJSON => ({
    type: "math_inline",
    marks,
    content: [{ type: "text", text: "x" }],
  });
  const text = (value: string, marks?: DocumentJSON["marks"]): DocumentJSON => ({
    type: "text",
    text: value,
    marks,
  });
  const paragraph = (...content: DocumentJSON[]): DocumentJSON => ({
    type: "doc",
    content: [{ type: "paragraph", content }],
  });
  const rows: [string, HeadlessProofEditor, DocumentJSON, string][] = [
    ["a digit right after a formula", creating, paragraph(formula(), text("1 b")), "$x$&#49; b\n"],
    [
      "a digit right after a formula in the same mark",
      creating,
      paragraph(formula(strong), text("1", strong)),
      "**$x$&#49;**\n",
    ],
    [
      "a digit after a mark that opens after a formula",
      creating,
      paragraph(formula(), text("1", strong)),
      "$x$**1**\n",
    ],
    [
      "a digit after a space after a formula",
      creating,
      paragraph(formula(), text(" 1 b")),
      "$x$ 1 b\n",
    ],
    ["a digit after a text dollar", creating, paragraph(text("a $1 b")), "a \\$1 b\n"],
    [
      "a price in the base grammar",
      base,
      paragraph(text("It costs $110 a month and $20 more.")),
      "It costs $110 a month and $20 more.\n",
    ],
  ];
  for (const [name, engine, json, written] of rows) {
    const tree = withoutIds(documentFromJSON(engine.schema, json).toJSON());
    let current = documentFromJSON(engine.schema, json);
    for (const save of [1, 2]) {
      const actual = engine.serializeMarkdown(current);
      expect([name, save, actual]).toEqual([name, save, written]);
      current = engine.parseMarkdown(actual);
      expect([name, save, withoutIds(current.toJSON())]).toEqual([name, save, tree]);
    }
  }
});

// A comment after a letter, then a letter on the next line, many times over: each comment goes
// with its line ending, and the letters meet with no space, since no control word stands before
// any of them. Reading whether one does from the lexer state kept as the source is written, and
// not from the text written before each comment, keeps the cost linear in the comments.
const repeatedComments: CostShape = {
  name: "a letter then comments each followed by a letter",
  grow: (comments) => `a${"%\nb".repeat(comments)}`,
  full: 100_000,
};

test("a source of 100,000 comments after letters reads in time linear in its comments", () => {
  const small = Math.floor(repeatedComments.full / growthStep);
  expect(canonicalInlineSource(repeatedComments.grow(small))).toBe(`a${"b".repeat(small)}`);
  const canonical = parsedWithinCostBounds("canonicalInlineSource", repeatedComments, (source) =>
    canonicalInlineSource(source)
  );
  expect(canonical).toBe(`a${"b".repeat(repeatedComments.full)}`);
});

// Distinct CJK delimiters leave every verb open after the line fold; no suffix can be rescanned.
const unclosedVerbs: CostShape = {
  name: "distinct CJK-delimited unclosed verbs",
  full: 8_000,
  grow: (verbs) =>
    Array.from(
      { length: verbs },
      (_, index) => `\\verb*${String.fromCodePoint(0x4e00 + index)}\n`
    ).join(""),
};

test("80 KB of unclosed verbs canonicalizes in linear time", () => {
  const canonical = parsedWithinCostBounds(
    "canonicalInlineSource",
    unclosedVerbs,
    canonicalInlineSource
  );
  expect(new TextEncoder().encode(unclosedVerbs.grow(unclosedVerbs.full)).length).toBe(80_000);
  expect(canonicalInlineSource(canonical)).toBe(canonical);
  expect(canonical.match(/\\verb\*/g)?.length).toBe(8_000);
});

test("footnote brace labels use the document writing grammar without changing base output", async () => {
  const base = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const math = await creatingEngine();
  expect(mathCanonicalData.footnote_grammars.map((row) => row.math)).toEqual([false, true]);
  for (const row of mathCanonicalData.footnote_grammars) {
    const writer = row.math ? math : base;
    let current = row.markdown;
    let previous: unknown;
    for (const save of [1, 2]) {
      const doc = writer.parseMarkdown(current);
      const tree = withoutIds(doc.toJSON());
      expect(formulaSources(doc, "math_inline")).toEqual([]);
      if (previous !== undefined) expect(tree).toEqual(previous);
      previous = tree;
      current = writer.serializeMarkdown(doc);
      expect([row.math, save, current]).toEqual([row.math, save, row.written]);
      expect(withoutIds(writer.parseMarkdown(current).toJSON())).toEqual(tree);
    }
  }
});

test("a reading-build browser writes stored math, text dollars and footnote braces as Go does", async () => {
  const writer = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const reader = await creatingEngine();
  const row = mathCanonicalData.boundaries.find(
    ({ name }) => name === "stored math grammar escapes dollars and footnote braces"
  );
  expect(row).toBeDefined();
  if (row === undefined) throw new Error("missing shared stored-math grammar row");
  expect(row.written).toBe("$x$ \\$ [^a\\}].\n\n[^a\\}]: Note.\n");
  let doc = documentFromJSON(writer.schema, row.tree);
  const original = doc.toJSON();
  for (const save of [1, 2]) {
    expect(writer.serializeMarkdown(doc)).toBe(row.written);
    doc = documentFromJSON(writer.schema, reader.parseMarkdown(row.written).toJSON());
    expect(formulaSources(doc, "math_inline")).toEqual(["x"]);
    expect([save, withoutIds(doc.toJSON())]).toEqual([save, withoutIds(original)]);
  }
});
