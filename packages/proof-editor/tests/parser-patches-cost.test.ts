import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import {
  costGrewTooFast,
  linearSlack,
  measuredRowCeilingMs,
  parsedWithinCostBoundsAtThreeSizes,
} from "./cpu-time";

const SIZES = [1_000, 4_000, 16_000] as const;

let engine: Promise<HeadlessProofEditor> | undefined;

function headlessProof(): Promise<HeadlessProofEditor> {
  engine ??= createHeadlessProof();
  return engine;
}

function outline(node: ProseMirrorNode): string {
  if (node.isText) return JSON.stringify(node.text);
  const label = node.type.name.startsWith("footnote_") ? `[${String(node.attrs.label)}]` : "";
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}${label}${children.length > 0 ? `(${children.join(", ")})` : ""}`;
}

function brackets(count: number): string {
  return "[".repeat(count) + "]".repeat(count);
}

test(
  "micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes",
  async () => {
    const proof = await headlessProof();
    const doc = parsedWithinCostBoundsAtThreeSizes(
      "brackets with no footnote definition",
      SIZES,
      brackets,
      (body) => proof.parseMarkdown(body)
    );
    const n = SIZES[2];
    expect(doc.textContent.length).toBe(2 * n);
    expect(outline(doc)).toBe(`doc(paragraph(${JSON.stringify(brackets(n))}))`);
  },
  measuredRowCeilingMs
);

test(
  "micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes",
  async () => {
    const proof = await headlessProof();
    const doc = parsedWithinCostBoundsAtThreeSizes(
      "brackets with a footnote definition",
      SIZES,
      (size) => `[^1]: note\n\n${brackets(size)}`,
      (body) => proof.parseMarkdown(body)
    );
    const n = SIZES[2];
    expect(doc.textContent.length).toBe("note".length + 2 * n);
    expect(outline(doc)).toBe(
      `doc(footnote_definition[1](paragraph("note")), paragraph(${JSON.stringify(brackets(n))}))`
    );
  },
  measuredRowCeilingMs
);

test("micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately", async () => {
  const proof = await headlessProof();
  const doc = proof.parseMarkdown(
    `First[^a] ${brackets(200)} second[^b].\n\n[^a]: alpha\n[^b]: beta\n`
  );
  expect(outline(doc)).toBe(
    `doc(paragraph("First", footnote_reference[a], ${JSON.stringify(` ${brackets(200)} second`)}, footnote_reference[b], "."), ` +
      `footnote_definition[a](paragraph("alpha")), footnote_definition[b](paragraph("beta")))`
  );
});

type SourcePoint = { line: number; column: number; offset?: number };

type MdastNode = {
  type: string;
  value?: string;
  children?: MdastNode[];
  position?: { start: SourcePoint; end: SourcePoint };
};

function mdastText(node: MdastNode): string {
  if (node.children === undefined) return node.value ?? "";
  return node.children.map(mdastText).join("");
}

function splicedElementsOf(run: () => unknown): number {
  const splice = Array.prototype.splice;
  let moved = 0;
  Array.prototype.splice = function (this: unknown[], ...args: unknown[]) {
    const start = Math.trunc(Number(args[0])) || 0;
    moved +=
      this.length - (start < 0 ? Math.max(this.length + start, 0) : Math.min(start, this.length));
    return Reflect.apply(splice, this, args);
  } as typeof splice;
  try {
    run();
  } finally {
    Array.prototype.splice = splice;
  }
  return moved;
}

function expectSplicesMoveLinearly(
  name: string,
  sizes: readonly [number, number, number],
  build: (size: number) => string,
  parse: (markdown: string) => unknown
): void {
  const moved = sizes.map((size) => {
    const markdown = build(size);
    return splicedElementsOf(() => parse(markdown));
  });
  const [small, , large] = sizes;
  const smallMoved = moved[0] ?? Number.NaN;
  const ratio = (moved[2] ?? Number.NaN) / smallMoved;
  const counts = sizes.map((size, index) => `n=${size} -> ${moved[index]}`).join(", ");
  console.log(
    `[splice-moves] ${name}: ${counts} (ratio ${large / small}x -> ${ratio.toFixed(1)}x, bound <= ${linearSlack * (large / small)}x)`
  );
  for (const [index, size] of [...sizes.entries()].slice(1).reverse()) {
    const count = moved[index] ?? Number.NaN;
    const step = size / small;
    expect(
      costGrewTooFast(smallMoved, count, step),
      `${name}'s splices moved ${(count / smallMoved).toFixed(1)} times as many elements at n=${size} as at n=${small}, for an input ${step} times longer (at most ${linearSlack * step} times)`
    ).toBe(false);
  }
}

test(
  "mdast-util-from-markdown: long flat list scales linearly across 3 sizes",
  () => {
    const processor = unified().use(remarkParse);
    const body = (size: number) => "- x\n".repeat(size);
    const root = parsedWithinCostBoundsAtThreeSizes(
      "a flat list",
      SIZES,
      body,
      (markdown) => processor.parse(markdown) as unknown as MdastNode
    );

    expectSplicesMoveLinearly("a flat list", SIZES, body, (markdown) => processor.parse(markdown));

    const n = SIZES[2];
    expect(root.children?.length).toBe(1);
    const list = root.children?.[0];
    expect(list?.type).toBe("list");
    expect(list?.children?.length).toBe(n);
    expect(
      list?.children?.every((item) => item.type === "listItem" && mdastText(item) === "x")
    ).toBe(true);
  },
  measuredRowCeilingMs
);

test("mdast-util-from-markdown: nested lists preserve exact item exit ordering", async () => {
  const proof = await headlessProof();
  const doc = proof.parseMarkdown("- a\n  - b\n    - c\n  - d\n- e\n");
  expect(outline(doc)).toBe(
    'doc(bullet_list(list_item(paragraph("a"), bullet_list(list_item(paragraph("b"), ' +
      'bullet_list(list_item(paragraph("c")))), list_item(paragraph("d")))), list_item(paragraph("e"))))'
  );
});

// The line that the Markdown viewer's one-MiB timing fixture repeats (`generatedText` in
// packages/dispatch/e2e/file-kinds.ts): the fixture is one paragraph. Under GFM each word starts a
// new `data` token, so each line is one run of adjacent `data` events between two line endings.
// The row parses at most 4,000 of its lines, to finish within Bun's default timeout for a case.
// The splice count still tells the two shapes apart at that size: splicing each run out on its own
// moves a number of elements that grows with the square of the line count.
const generatedLine = "a generated line of a text file, numbered at its end: 0000000\n";

const LINES = [250, 1_000, 4_000] as const;

test("micromark: a paragraph of many lines of several data tokens scales linearly across 3 sizes", () => {
  const processor = unified().use(remarkParse).use(remarkGfm);
  const body = (size: number) => generatedLine.repeat(size);
  const root = parsedWithinCostBoundsAtThreeSizes(
    "a paragraph of generated lines",
    LINES,
    body,
    (markdown) => processor.parse(markdown) as unknown as MdastNode
  );
  expectSplicesMoveLinearly("a paragraph of generated lines", LINES, body, (markdown) =>
    processor.parse(markdown)
  );

  const full = body(LINES[2]);
  expect(root.children?.length).toBe(1);
  const paragraph = root.children?.[0];
  expect(paragraph?.type).toBe("paragraph");
  expect(paragraph?.children?.length).toBe(1);
  const text = paragraph?.children?.[0];
  expect(text?.type).toBe("text");
  expect(text?.value).toBe(full.slice(0, -1));
  const start = { line: 1, column: 1, offset: 0 };
  const end = { line: LINES[2], column: generatedLine.length, offset: full.length - 1 };
  expect(text?.position).toEqual({ start, end });
  expect(paragraph?.position).toEqual({ start, end });
  expect(root.position).toEqual({
    start,
    end: { line: LINES[2] + 1, column: 1, offset: full.length },
  });
});

function sourcesOf(node: MdastNode, markdown: string): [string, string, MdastNode["position"]][] {
  const sources: [string, string, MdastNode["position"]][] = [];
  const walk = (child: MdastNode) => {
    const position = child.position;
    sources.push([
      child.type,
      markdown.slice(position?.start.offset, position?.end.offset),
      position,
    ]);
    for (const grandchild of child.children ?? []) walk(grandchild);
  };
  walk(node);
  return sources;
}

function at(line: number, column: number, offset: number): SourcePoint {
  return { line, column, offset };
}

test("micromark: merged data keeps a reference label across lines, soft breaks and hard breaks exact", () => {
  const markdown =
    "alpha beta & gamma\n" +
    "delta [link one\n" +
    "two & three] epsilon  \n" +
    "zeta\\\n" +
    "eta\n" +
    "\n" +
    '[Link One Two & Three]: https://example.com/target "first & second & third"\n';
  const processor = unified().use(remarkParse).use(remarkGfm);
  const root = processor.parse(markdown) as unknown as MdastNode;

  const withoutPositions: unknown = JSON.parse(
    JSON.stringify(root, (key, value: unknown) => (key === "position" ? undefined : value))
  );
  expect(withoutPositions).toEqual({
    type: "root",
    children: [
      {
        type: "paragraph",
        children: [
          { type: "text", value: "alpha beta & gamma\ndelta " },
          {
            type: "linkReference",
            children: [{ type: "text", value: "link one\ntwo & three" }],
            label: "link one\ntwo & three",
            identifier: "link one two & three",
            referenceType: "shortcut",
          },
          { type: "text", value: " epsilon" },
          { type: "break" },
          { type: "text", value: "zeta" },
          { type: "break" },
          { type: "text", value: "eta" },
        ],
      },
      {
        type: "definition",
        identifier: "link one two & three",
        label: "Link One Two & Three",
        title: "first & second & third",
        url: "https://example.com/target",
      },
    ],
  });
  expect(sourcesOf(root, markdown)).toEqual([
    ["root", markdown, { start: at(1, 1, 0), end: at(8, 1, 145) }],
    [
      "paragraph",
      "alpha beta & gamma\ndelta [link one\ntwo & three] epsilon  \nzeta\\\neta",
      { start: at(1, 1, 0), end: at(5, 4, 67) },
    ],
    ["text", "alpha beta & gamma\ndelta ", { start: at(1, 1, 0), end: at(2, 7, 25) }],
    ["linkReference", "[link one\ntwo & three]", { start: at(2, 7, 25), end: at(3, 13, 47) }],
    ["text", "link one\ntwo & three", { start: at(2, 8, 26), end: at(3, 12, 46) }],
    ["text", " epsilon", { start: at(3, 13, 47), end: at(3, 21, 55) }],
    ["break", "  \n", { start: at(3, 21, 55), end: at(4, 1, 58) }],
    ["text", "zeta", { start: at(4, 1, 58), end: at(4, 5, 62) }],
    ["break", "\\\n", { start: at(4, 5, 62), end: at(5, 1, 64) }],
    ["text", "eta", { start: at(5, 1, 64), end: at(5, 4, 67) }],
    [
      "definition",
      '[Link One Two & Three]: https://example.com/target "first & second & third"',
      { start: at(7, 1, 69), end: at(7, 76, 144) },
    ],
  ]);
});
