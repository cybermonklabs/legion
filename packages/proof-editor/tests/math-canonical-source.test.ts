import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless";
import { canonicalInlineSource } from "../src/math";

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const stagedSchema = { ...blockSchema, version: blockSchema.version + 1 };
let blockNumber = 0;
const creatingEngine = () =>
  createHeadlessProof({ blockSchema: stagedSchema, blockId: () => `b-${++blockNumber}` });

// The sources Go's property test draws (pmdoc's mathPropertySources), which it holds to this file.
const sources = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-property-sources.json",
      import.meta.url
    ),
    "utf8"
  )
) as string[];

// The rows of pmdoc's TestMathCanonicalInlineSource and
// TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt, which Go writes to this file and holds
// it to (TestMathCanonicalSourceRowsAreTheBrowsersToo).
const shared = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/math-canonical-source.json",
      import.meta.url
    ),
    "utf8"
  )
) as {
  canonical: { source: string; cell: boolean; canonical: string }[];
  edges: { edge: string; space: boolean }[];
  dollars_before_a_formula: { markdown: string; reads: [string, string][]; written: string }[];
};

// Each document holds one formula whose source is X, in each place a formula stands.
const inlineContainers = {
  "top level": "Before $X$ after.\n",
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
      for (const source of sources) {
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

// The rows of pmdoc's TestMathCanonicalInlineSource: the same rule on both sides, and its own
// fixed point.
test("the canonical form of an inline source is Go's", () => {
  for (const { source, cell, canonical } of shared.canonical) {
    expect([source, cell, canonicalInlineSource(source, cell)]).toEqual([source, cell, canonical]);
    expect([canonical, cell, canonicalInlineSource(canonical, cell)]).toEqual([
      canonical,
      cell,
      canonical,
    ]);
  }
  for (const source of sources) {
    for (const cell of [false, true]) {
      const canonical = canonicalInlineSource(source, cell);
      expect([source, cell, canonicalInlineSource(canonical, cell)]).toEqual([
        source,
        cell,
        canonical,
      ]);
    }
  }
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
  for (const { edge, space } of shared.edges) {
    const name = edge.codePointAt(0)?.toString(16);
    expect([name, canonicalInlineSource(`${edge}y${edge}`) === "y"]).toEqual([name, space]);
    expect([name, formulas(`a $${edge}y$ b\n`), formulas(`a $y${edge}$ b\n`)]).toEqual([
      name,
      space ? 0 : 1,
      space ? 0 : 1,
    ]);
  }
});

// The rows of pmdoc's TestMathEscapedDollarBeforeAFormulaReadsAsPandocReadsIt: a dollar written as
// a backslash escape or a character reference keeps no following `$` from opening a formula, and
// the writer's `\$` before a formula reads back.
test("a dollar written as an escape or a reference before a formula reads as Pandoc reads it", async () => {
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
  for (const { markdown, reads: want, written } of shared.dollars_before_a_formula) {
    const doc = engine.parseMarkdown(markdown);
    expect([markdown, inline(doc)]).toEqual([markdown, want]);
    expect([markdown, engine.serializeMarkdown(doc)]).toEqual([markdown, written]);
    expect(inline(engine.parseMarkdown(written))).toEqual(inline(doc));
  }
});
