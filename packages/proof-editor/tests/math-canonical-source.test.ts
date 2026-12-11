import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { canonicalInlineSource } from "../src/math";
import { serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, growthStep, parsedWithinCostBounds } from "./cpu-time";
import {
  mathCanonicalData,
  mathLargeCanonicalRows,
  mathPropertyRows,
  mathTakenDelimiterRows,
} from "./math-testdata";

const stagedSchema = { ...serverBlockSchema, version: serverBlockSchema.version + 1 };
let blockNumber = 0;
const creatingEngine = () =>
  createHeadlessProof({ blockSchema: stagedSchema, blockId: () => `b-${++blockNumber}` });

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
    ...mathCanonicalData.open_macro_arguments,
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

function expectCanonicalReadBack(
  engine: HeadlessProofEditor,
  canonical: string,
  cell: boolean
): void {
  const written = cell ? canonical.replaceAll("|", "\\|") : canonical;
  let markdown = `Before $${written}$ after.\n`;
  if (cell) markdown = `| h |\n| --- |\n| ${markdown.trimEnd()} |\n`;
  const tree = engine.parseMarkdown(markdown);
  const sources: string[] = [];
  tree.descendants((node) => {
    if (node.type.name === "math_inline") sources.push(node.textContent);
  });
  expect(sources.length).toBe(1);
  expect(sources[0] === canonical).toBe(true);
  expect(withoutIds(engine.parseMarkdown(engine.serializeMarkdown(tree)).toJSON())).toEqual(
    withoutIds(tree.toJSON())
  );
}

test("open macro-argument canonical forms read back in a cell and outside one", async () => {
  const engine = await creatingEngine();
  for (const { canonical, cell } of mathCanonicalData.open_macro_arguments) {
    expectCanonicalReadBack(engine, canonical, cell);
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

test("soft breaks keep the formula boundary on the same written line", async () => {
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
    const written = row.written.replace("$ ", "$  ");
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

// Text's line ending immediately before raw HTML is written as a space, unlike a hard break.
// The HTML's `}` therefore remains on the formula's written line.
test("a text's line ending before raw HTML keeps the formula boundary on its line", async () => {
  const engine = await creatingEngine();
  const paragraph = (formula: string, text: string) => ({
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "math_inline", content: [{ type: "text", text: formula }] },
          { type: "text", text },
          { type: "html", attrs: { value: '<i data-x="}">' } },
        ],
      },
    ],
  });
  const written = '$\\text {a$x <i data-x="}">\n';
  let current = documentFromJSON(engine.schema, paragraph("\\text{a", "x\n"));
  for (let pass = 0; pass < 2; pass++) {
    expect(engine.serializeMarkdown(current)).toBe(written);
    current = engine.parseMarkdown(written);
    expect(withoutIds(current.toJSON())).toEqual(
      withoutIds(documentFromJSON(engine.schema, paragraph("\\text {a", "x ")).toJSON())
    );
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
