import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { type CostShape, parsedWithinCostBounds, refusalWithinCostBounds } from "./cpu-time";

const bodyCap = 32_000;

const maxBlockNesting = 100;

const maxListNesting = maxBlockNesting / 2;

const maxQuoteNesting = maxBlockNesting;

const maxAlternatingNesting = Math.floor(maxBlockNesting / 3);

function nestedItems(depth: number): string {
  const lines: string[] = [];
  for (let level = 0; level < depth; level++) lines.push(`${"  ".repeat(level)}- a`);
  return `${lines.join("\n")}\n`;
}

const nest49 = nestedItems(maxListNesting - 1);
const nest100 = nestedItems(maxBlockNesting);

type HeavyShape = CostShape & {
  expectDoc: (doc: ProseMirrorNode) => void;
  refusedInDefaultMode?: RegExp;
};

const calloutLabel = ":::callout[";

const shapes: HeavyShape[] = [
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
    name: "signs that close nothing",
    grow: (size) => "a* b~~ ".repeat(size),
    full: 4_500,
    expectDoc: (doc) => {
      expect(doc.textContent.length).toBe(31_499);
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

function depthOf(node: ProseMirrorNode, type: string): number {
  let deepest = 0;
  node.forEach((child) => {
    deepest = Math.max(deepest, depthOf(child, type));
  });
  return node.type.name === type ? deepest + 1 : deepest;
}

for (const shape of shapes) {
  const refused = shape.refusedInDefaultMode;

  test(`the read-only engine parses ${shape.name} at a cost proportional to its length`, async () => {
    const proof = await readOnlyProof();
    const doc = parsedWithinCostBounds(
      `the read-only engine's parse of ${shape.name}`,
      shape,
      (body) => proof.parseMarkdown(body)
    );
    shape.expectDoc(doc);
  }, 300_000);

  if (refused === undefined) {
    test(`the default mode parses ${shape.name} at a cost proportional to its length`, async () => {
      const proof = await defaultProof();
      const doc = parsedWithinCostBounds(
        `the default mode's parse of ${shape.name}`,
        shape,
        (body) => proof.parseMarkdown(body)
      );
      shape.expectDoc(doc);
    }, 300_000);
  } else {
    test(`the default mode refuses ${shape.name} at a cost proportional to its length`, async () => {
      const proof = await defaultProof();
      refusalWithinCostBounds(
        `the default mode's refusal of ${shape.name}`,
        shape,
        (body) => proof.parseMarkdown(body),
        refused
      );
    }, 300_000);
  }
}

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

function mdastText(node: MdastNode): string {
  if (node.children === undefined) return node.value ?? "";
  return node.children.map(mdastText).join("");
}

test("the bound holds through a bare remark-parse processor", async () => {
  await readOnlyProof();
  const processor = unified().use(remarkParse);

  const items = processor.parse(`${"- ".repeat(maxListNesting + 1)}x`) as unknown as MdastNode;
  expect(mdastDepthOf(items, "list")).toBe(maxListNesting);
  expect(mdastText(items)).toBe("- x");

  const quotes = processor.parse(`${"> ".repeat(maxQuoteNesting + 1)}x`) as unknown as MdastNode;
  expect(mdastDepthOf(quotes, "blockquote")).toBe(maxQuoteNesting);
  expect(mdastText(quotes)).toBe("> x");
});
