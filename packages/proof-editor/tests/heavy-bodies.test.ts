/**
 * The bodies that froze a reader's browser tab (sjawhar/legion#2519): a long list, a list or a
 * quote followed by lines carrying no marker of their own, a run of brackets, and lists nested
 * deeply. Each parses here in time a reader can wait through, and the blocks of each nest no
 * deeper than the document service accepts, so a body the service stores reads the same in the
 * browser and a body it refuses reads as the text it is instead of freezing or overflowing the
 * stack.
 *
 * Three things are asserted:
 *
 * 1. What each shape parses to, and what it costs. Every shape, at its row's size (the body cap,
 *    or a larger draft or document), parses in the read-only engine and in the default mode to
 *    the text and the nesting its row names, within `parseCpuBudgetMs` of CPU time, and at a cost
 *    that grows no faster than its growing dimension does: a row reads the shape at its full
 *    size and at an eighth of that dimension, in CPU time rather than wall time
 *    (tests/cpu-time.ts). The one shape the default mode refuses is read the same way and then
 *    asked for its refusal. Which dependency patch holds which shape is in
 *    packages/proof-editor/docs/upstream.md, "Editor and parser patches".
 * 2. The nesting bound, at the boundaries the document service draws them at
 *    (`maxNesting`, packages/envoy/internal/dispatch/pmdoc/nesting.go: a quote, a list, a list
 *    item, a typed block and a footnote definition each count one). A list opener opens a list and
 *    its first item, so it takes two of the hundred; a quote takes one; a `:::` opener takes one.
 *    Every line past the bound is kept as the text it is, never dropped.
 * 3. That the bound reaches a bare `unified().use(remarkParse)` processor, which is the path
 *    Milkdown and the headless engine both parse through. The bound is a rewrite of the `list` and
 *    `blockQuote` constructs `micromark-core-commonmark` exports, so a second copy of that package
 *    in the tree would leave one of them unbounded, and this test is what says so.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  type CostShape,
  measuredRowCeilingMs,
  parsedWithinCostBounds,
  refusalWithinCostBounds,
} from "./cpu-time";

/** The longest comment, message or broadcast body a caller may write, in characters. */
const bodyCap = 32_000;

/**
 * How many blocks a document may open inside one another: `maxNesting` in
 * packages/envoy/internal/dispatch/pmdoc/nesting.go, which refuses a write that opens one more.
 */
const maxBlockNesting = 100;

/** How deeply list markers alone may nest: each opens a list and its first item. */
const maxListNesting = maxBlockNesting / 2;

/** How deeply quotes alone may nest: each opens one block. */
const maxQuoteNesting = maxBlockNesting;

/** How deeply a quote and a list alternating may nest: the two open three blocks a level. */
const maxAlternatingNesting = Math.floor(maxBlockNesting / 3);

function nestedItems(depth: number): string {
  const lines: string[] = [];
  for (let level = 0; level < depth; level++) lines.push(`${"  ".repeat(level)}- a`);
  return `${lines.join("\n")}\n`;
}

/** The two nested shapes, whose blank lines every open block above them reads. */
const nest49 = nestedItems(maxListNesting - 1);
const nest100 = nestedItems(maxBlockNesting);

/**
 * A shape, as a reader is sent it and as a row measures it: `CostShape` of tests/cpu-time.ts,
 * with what the row reads on the parse.
 *
 * `CostShape.grow` builds the shape at a size of the dimension whose growth costs: the items of a
 * list, the lines after a marker, the brackets of a run, the blank lines under a nesting. The
 * nesting of the two nested shapes is held at its depth while their blank lines shrink, because
 * what costs there is the blank lines times the blocks open above them; shrinking the whole body
 * instead drops the blank lines and measures another shape.
 */
type HeavyShape = CostShape & {
  /** What a parse of the full body produces, in a mode that reads it. */
  expectDoc: (doc: ProseMirrorNode) => void;
  /** What the default mode refuses the full body with, for the shape it refuses. */
  refusedInDefaultMode?: RegExp;
};

/** The typed fence's opener, which its closers stop short by, so the body is twice the brackets. */
const calloutLabel = ":::callout[";

/** The address the text package's closing-run rows put before each run (`refs_test.go`). */
const dashboardIssue = "https://dispatch.example/issues/CORE-1";

const quotedDeclarationLines = Math.floor((1 << 20) / "> <!a\n".length);

/** The GitHub address the web unfurl row puts before its closing run. */
const githubPull = "https://github.com/owner/repository/pull/3";

/** The width of the padded table: the widest a stored span writes a row (`maxColspan`). */
const paddedColumns = 1_000;

/** The shapes, at the body cap unless a larger draft or document exercises the cost. */
const shapes: HeavyShape[] = [
  {
    name: "a mebibyte of a_ pairs",
    grow: (size) => "a_".repeat(size),
    full: 1 << 19,
    expectDoc: (doc) => {
      expect(doc.childCount).toBe(1);
      expect(doc.textContent).toBe("a_".repeat(1 << 19));
      expect(doc.firstChild?.firstChild?.marks).toEqual([]);
    },
  },
  {
    name: "a table of 1,000 columns and 101 padded rows",
    grow: (size) =>
      `| ${Array(paddedColumns).fill("x").join(" | ")} |\n` +
      `| ${Array(paddedColumns).fill("---").join(" | ")} |\n` +
      `| x ${"|  ".repeat(paddedColumns - 1)}|\n`.repeat(size),
    full: 101,
    expectDoc: (doc) => {
      expect(doc.childCount).toBe(1);
      expect(doc.firstChild?.childCount).toBe(102);
      expect(doc.firstChild?.lastChild?.childCount).toBe(paddedColumns);
      expect(doc.textContent).toBe("x".repeat(paddedColumns + 101));
    },
  },
  {
    name: "174,762 quoted declaration lines",
    grow: (size) => `${"> <!a\n".repeat(size)}\nb>`,
    full: quotedDeclarationLines,
    expectDoc: (doc) => {
      expect(doc.childCount).toBe(2);
      expect(doc.firstChild?.type.name).toBe("blockquote");
      expect(doc.firstChild?.firstChild?.firstChild?.attrs.value).toBe(
        "<!a\n".repeat(quotedDeclarationLines).trimEnd()
      );
      expect(doc.lastChild?.textContent).toBe("b>");
    },
  },
  {
    name: "a GitHub link then 65,536 closing parentheses and a letter",
    grow: (size) => `${githubPull}${")".repeat(size)}x`,
    full: 65_536,
    expectDoc: (doc) => {
      const text = `${githubPull}${")".repeat(65_536)}x`;
      expect(doc.textContent).toBe(text);
      expect(doc.firstChild?.firstChild?.marks[0]?.attrs.href).toBe(text);
    },
  },
  {
    name: "a plain list of 8,000 items",
    grow: (size) => "- x\n".repeat(size),
    full: 8_000,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(8_000);
      expect(depthOf(doc, "bullet_list")).toBe(1);
    },
  },
  {
    name: "a quote then lines carrying no marker",
    grow: (size) => `> x\n${"x\n".repeat(size)}`,
    full: 15_998,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(31_997);
      expect(depthOf(doc, "blockquote")).toBe(1);
    },
  },
  {
    name: "a list item then lines carrying no marker",
    grow: (size) => `- x\n${"x\n".repeat(size)}`,
    full: 15_998,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(31_997);
      expect(depthOf(doc, "bullet_list")).toBe(1);
    },
  },
  {
    name: "a run of 15,000 brackets and as many closers",
    grow: (size) => "[".repeat(size) + "]".repeat(size),
    full: 15_000,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(30_000);
    },
  },
  {
    name: "8,000 resource titles with no closing marker",
    grow: (size) => "[a](x (".repeat(size),
    full: 8_000,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe("[a](x (".repeat(8_000));
    },
  },
  {
    name: "8,000 resource titles whose closing marker ends no resource",
    grow: (size) => `${"[a](x (".repeat(size)} [@Alice](dispatch://agent/x) now.`,
    full: 8_000,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe(`${"[a](x (".repeat(8_000)} @Alice now.`);
      expect(doc.lastChild?.lastChild?.marks.map((mark) => mark.type.name)).toEqual([]);
      expect(doc.lastChild?.child(1).marks[0]?.attrs.href).toBe("dispatch://agent/x");
    },
  },
  {
    name: "65,536 alternating parentheses and emphasis markers",
    grow: (size) => ")_".repeat(size),
    full: 65_536,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe(")".repeat(65_536));
      expect(doc.lastChild?.childCount).toBe(65_536);
      expect(doc.lastChild?.child(1).marks.map((mark) => mark.type.name)).toEqual(["emphasis"]);
    },
  },
  {
    name: "a dashboard URL then 65,536 closing brackets",
    grow: (size) => `${dashboardIssue}${"]".repeat(size)}`,
    full: 65_536,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe(`${dashboardIssue}${"]".repeat(65_536)}`);
      expect(doc.lastChild?.child(0).marks[0]?.attrs.href).toBe(dashboardIssue);
    },
  },
  {
    name: "a reference then 262,144 parentheses and underscores",
    grow: (size) => `dispatch://CORE-1${")_".repeat(size)}`,
    full: 262_144,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe(`dispatch://CORE-1${")".repeat(262_144)}`);
      expect(doc.lastChild?.child(1).marks.map((mark) => mark.type.name)).toEqual(["emphasis"]);
    },
  },
  {
    name: "a dashboard URL then 262,144 parentheses and asterisks",
    grow: (size) => `${dashboardIssue}${")*".repeat(size)}`,
    full: 262_144,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe(`${dashboardIssue}${")".repeat(262_144)}`);
      expect(doc.lastChild?.child(0).marks[0]?.attrs.href).toBe(dashboardIssue);
      expect(doc.lastChild?.child(2).marks.map((mark) => mark.type.name)).toEqual(["emphasis"]);
    },
  },
  {
    name: "49 items nested by indentation then blank lines",
    grow: (size) => nest49 + "\n".repeat(size),
    full: bodyCap - nest49.length,
    expectDoc: (doc) => {
      expect(doc.textContent).toBe("a".repeat(maxListNesting - 1));
      expect(depthOf(doc, "bullet_list")).toBe(maxListNesting - 1);
    },
  },
  {
    name: "100 items nested by indentation then blank lines",
    grow: (size) => nest100 + "\n".repeat(size),
    full: bodyCap - nest100.length,
    expectDoc: (doc) => {
      // The 50 items past the bound are the text of the innermost item the bound allows.
      expect(doc.textContent.length).toBe(250);
      expect(depthOf(doc, "bullet_list")).toBe(maxListNesting);
    },
  },
  {
    name: "a chain of 15,999 list markers on one line",
    grow: (size) => `${"- ".repeat(size)}x`,
    full: 15_999,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(31_899);
      expect(depthOf(doc, "bullet_list")).toBe(maxListNesting);
    },
  },
  {
    name: "a typed fence whose label opens a run of brackets",
    grow: (size) => `${calloutLabel}${"[".repeat(size)}${"]".repeat(size - calloutLabel.length)}`,
    full: 15_000,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(30_000);
    },
    refusedInDefaultMode: /line 1\b/,
  },
];

/**
 * The two engines, each built once: building one costs about as much as a small parse, and a parse
 * that throws drops only the parser state it opened (`parseMarkdown`, src/lib-headless.ts), so the
 * tests below share them.
 */
let readOnly: Promise<HeadlessProofEditor> | undefined;
let editor: Promise<HeadlessProofEditor> | undefined;

function readOnlyProof(): Promise<HeadlessProofEditor> {
  readOnly ??= createHeadlessProof({ blockSchema: serverBlockSchema, readOnly: true });
  return readOnly;
}

function defaultProof(): Promise<HeadlessProofEditor> {
  editor ??= createHeadlessProof({ blockSchema: serverBlockSchema });
  return editor;
}

/** How many blocks of type `type` stand inside one another on `node`'s deepest path. */
function depthOf(node: ProseMirrorNode, type: string): number {
  let deepest = 0;
  node.forEach((child) => {
    deepest = Math.max(deepest, depthOf(child, type));
  });
  return node.type.name === type ? deepest + 1 : deepest;
}

for (const shape of shapes) {
  const refused = shape.refusedInDefaultMode;

  test(
    `the read-only engine parses ${shape.name} at a cost proportional to its length`,
    async () => {
      const proof = await readOnlyProof();
      const doc = parsedWithinCostBounds(
        `the read-only engine's parse of ${shape.name}`,
        shape,
        (body) => proof.parseMarkdown(body)
      );
      shape.expectDoc(doc);
    },
    measuredRowCeilingMs
  );

  if (refused === undefined) {
    test(
      `the default mode parses ${shape.name} at a cost proportional to its length`,
      async () => {
        const proof = await defaultProof();
        const doc = parsedWithinCostBounds(
          `the default mode's parse of ${shape.name}`,
          shape,
          (body) => proof.parseMarkdown(body)
        );
        shape.expectDoc(doc);
      },
      measuredRowCeilingMs
    );
  } else {
    test(
      `the default mode refuses ${shape.name} at a cost proportional to its length`,
      async () => {
        const proof = await defaultProof();
        refusalWithinCostBounds(
          `the default mode's refusal of ${shape.name}`,
          shape,
          (body) => proof.parseMarkdown(body),
          refused
        );
      },
      measuredRowCeilingMs
    );
  }
}

/** The two modes, which read a body's blocks the same way: only their directives differ. */
const modes = [
  ["the read-only engine", readOnlyProof],
  ["the default mode", defaultProof],
] as const;

for (const [mode, proofOf] of modes) {
  test(`${mode} nests 50 list markers and reads the 51st as text`, async () => {
    const proof = await proofOf();
    const deepest = proof.parseMarkdown(`${"- ".repeat(maxListNesting)}x`);
    expect(depthOf(deepest, "bullet_list")).toBe(maxListNesting);
    expect(deepest.textContent).toBe("x");

    const over = proof.parseMarkdown(`${"- ".repeat(maxListNesting + 1)}x`);
    expect(depthOf(over, "bullet_list")).toBe(maxListNesting);
    expect(over.textContent).toBe("- x");
  });

  test(`${mode} nests 100 quotes and reads the 101st as text`, async () => {
    const proof = await proofOf();
    const deepest = proof.parseMarkdown(`${"> ".repeat(maxQuoteNesting)}x`);
    expect(depthOf(deepest, "blockquote")).toBe(maxQuoteNesting);
    expect(deepest.textContent).toBe("x");

    const over = proof.parseMarkdown(`${"> ".repeat(maxQuoteNesting + 1)}x`);
    expect(depthOf(over, "blockquote")).toBe(maxQuoteNesting);
    expect(over.textContent).toBe("> x");
  });

  test(`${mode} nests 33 quote-and-list levels and reads the 34th list as text`, async () => {
    const proof = await proofOf();
    const deepest = proof.parseMarkdown(`${"> - ".repeat(maxAlternatingNesting)}x`);
    expect(depthOf(deepest, "blockquote")).toBe(maxAlternatingNesting);
    expect(depthOf(deepest, "bullet_list")).toBe(maxAlternatingNesting);
    expect(deepest.textContent).toBe("x");

    // The 34th quote stands at the bound's hundredth block; the list its line would open next
    // would stand past it, so the rest of the line is that quote's text.
    const over = proof.parseMarkdown(`${"> - ".repeat(maxAlternatingNesting + 1)}x`);
    expect(depthOf(over, "blockquote")).toBe(maxAlternatingNesting + 1);
    expect(depthOf(over, "bullet_list")).toBe(maxAlternatingNesting);
    expect(over.textContent).toBe("- x");
  });

  test(`${mode} opens a typed block inside 99 blocks and reads one inside 100 as text`, async () => {
    const proof = await proofOf();
    const fence = [":::callout{}", "a", ":::"];
    const insideQuotes = "> ".repeat(maxBlockNesting - 1);
    const inside = proof.parseMarkdown(`${fence.map((line) => insideQuotes + line).join("\n")}\n`);
    expect(depthOf(inside, "blockquote")).toBe(maxBlockNesting - 1);
    expect(depthOf(inside, "callout")).toBe(1);
    expect(inside.textContent).toBe("a");

    const atBound = "> ".repeat(maxBlockNesting);
    const over = proof.parseMarkdown(`${fence.map((line) => atBound + line).join("\n")}\n`);
    expect(depthOf(over, "blockquote")).toBe(maxBlockNesting);
    expect(depthOf(over, "callout")).toBe(0);
    expect(over.textContent).toContain(":::callout{}");
  });

  test(`${mode} keeps every line past the bound as the text it is`, async () => {
    const proof = await proofOf();
    const past = 5;
    const lines: string[] = [];
    for (let level = 1; level <= maxListNesting + past; level++) {
      // Each line past the bound stands at the indentation of the innermost item the bound allows,
      // so every one of them is a list opener the bound refuses rather than a deeper item.
      const indent = Math.min(level, maxListNesting + 1) - 1;
      lines.push(`${"  ".repeat(indent)}- level ${level} words`);
    }
    const doc = proof.parseMarkdown(`${lines.join("\n")}\n`);

    expect(depthOf(doc, "bullet_list")).toBe(maxListNesting);
    for (let level = 1; level <= maxListNesting + past; level++) {
      expect(doc.textContent).toContain(`level ${level} words`);
    }
    expect(doc.textContent).toContain(`- level ${maxListNesting + 1} words`);
  });

  test(`${mode} reads a chain of 1,000 list markers as text past the bound`, async () => {
    // Without the bound this chain overflows the stack of Milkdown's parser, which is a page the
    // reader loses rather than a body they cannot read.
    const proof = await proofOf();
    const doc = proof.parseMarkdown(`${"- ".repeat(1_000)}x`);
    expect(depthOf(doc, "bullet_list")).toBe(maxListNesting);
    expect(doc.textContent).toBe(`${"- ".repeat(1_000 - maxListNesting)}x`);
  });
}

type MdastNode = {
  type: string;
  value?: string;
  children?: MdastNode[];
};

function mdastDepthOf(node: MdastNode, type: string): number {
  let deepest = 0;
  for (const child of node.children ?? []) deepest = Math.max(deepest, mdastDepthOf(child, type));
  return node.type === type ? deepest + 1 : deepest;
}

/** Every character of text `node` holds, in order. */
function mdastText(node: MdastNode): string {
  if (node.children === undefined) return node.value ?? "";
  return node.children.map(mdastText).join("");
}

test("the bound holds through a bare remark-parse processor", async () => {
  // Loading the headless engine loads the module that holds micromark's own `list` and
  // `blockQuote` to the bound. The processor below shares those two objects with every parser in
  // this tree - unless a second copy of `micromark-core-commonmark` is installed, which is what
  // this test fails on.
  await readOnlyProof();
  const processor = unified().use(remarkParse);

  const items = processor.parse(`${"- ".repeat(maxListNesting + 1)}x`) as unknown as MdastNode;
  expect(mdastDepthOf(items, "list")).toBe(maxListNesting);
  expect(mdastText(items)).toBe("- x");

  const quotes = processor.parse(`${"> ".repeat(maxQuoteNesting + 1)}x`) as unknown as MdastNode;
  expect(mdastDepthOf(quotes, "blockquote")).toBe(maxQuoteNesting);
  expect(mdastText(quotes)).toBe("> x");
});
