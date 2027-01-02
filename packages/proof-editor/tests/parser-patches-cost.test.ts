import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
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

type MdastNode = { type: string; value?: string; children?: MdastNode[] };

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

    const moved = SIZES.map((size) => {
      const markdown = body(size);
      return splicedElementsOf(() => processor.parse(markdown));
    });
    const [small, , large] = SIZES;
    const smallMoved = moved[0] ?? Number.NaN;
    const ratio = (moved[2] ?? Number.NaN) / smallMoved;
    const counts = SIZES.map((size, index) => `n=${size} -> ${moved[index]}`).join(", ");
    console.log(
      `[splice-moves] a flat list: ${counts} (ratio ${large / small}x -> ${ratio.toFixed(1)}x, bound <= ${linearSlack * (large / small)}x)`
    );
    for (const [index, size] of [...SIZES.entries()].slice(1).reverse()) {
      const count = moved[index] ?? Number.NaN;
      const step = size / small;
      expect(
        costGrewTooFast(smallMoved, count, step),
        `a flat list's splices moved ${(count / smallMoved).toFixed(1)} times as many elements at n=${size} as at n=${small}, for a list ${step} times longer (at most ${linearSlack * step} times)`
      ).toBe(false);
    }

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

function movedElementsOf(run: () => unknown): number {
  const push = Array.prototype.push;
  let pushed = 0;
  Array.prototype.push = function (this: unknown[], ...args: unknown[]) {
    pushed += args.length;
    return Reflect.apply(push, this, args);
  };
  try {
    const spliced = splicedElementsOf(run);
    return spliced + pushed;
  } finally {
    Array.prototype.push = push;
  }
}

test("micromark: twice the text or the containers move about twice the events", async () => {
  const proof = await headlessProof();
  const ratios = [
    "some words of a line\n",
    "a line that ends in a blank \n",
    "some words\\\n",
    "[some](/words) of text ",
    "some\\*words ",
    "`some` words ",
    "some **bold** words ",
    "some *slanted* words ",
    "some ~~struck~~ words ",
    "> a quote\n\n",
    "- an item\n  - an item in it\n",
  ].map((unit) => {
    const [half, whole] = [unit.repeat(500), unit.repeat(1_000)].map((body) =>
      movedElementsOf(() => proof.parseMarkdown(body))
    );
    console.log(`[moves] ${JSON.stringify(unit)}: 500 -> ${half}, 1000 -> ${whole}`);
    return { unit, ratio: (whole ?? Number.NaN) / (half ?? Number.NaN) };
  });
  expect(ratios.filter(({ ratio }) => !(ratio < 2.2))).toEqual([]);
});

test("micromark: a paragraph of 640 KB with a sign in every twentieth word moves twice the events of one of 320 KB", async () => {
  const proof = await headlessProof();
  const words = "amber river stones carry quiet lanterns through the early market while a".split(
    " "
  );
  const signs = ["[a]", "b[0]", "c_d", "_e", "2*3", "* f", "**g h**", "`i_j`"];
  const paragraph = (size: number) => {
    const parts: string[] = [];
    let length = 0;
    for (let at = 0; length < size; at++) {
      const part =
        (at % 20 === 5 ? signs[((at - 5) / 20) % signs.length] : words[at % words.length]) ?? "";
      parts.push(part);
      length += part.length + 1;
    }
    return `${parts.join(" ")}.\n`;
  };
  const [half, whole] = [320_000, 640_000].map((size) =>
    movedElementsOf(() => proof.parseMarkdown(paragraph(size)))
  );
  console.log(`[moves] the paragraph with signs: 320 KB -> ${half}, 640 KB -> ${whole}`);
  expect((whole ?? Number.NaN) / (half ?? Number.NaN)).toBeLessThan(2.2);
});

test("micromark: a long paragraph keeps every mark of its words", async () => {
  const proof = await headlessProof();
  const doc = proof.parseMarkdown("some **bold**, *slanted* and ~~struck~~ words ".repeat(500));
  const marked: Record<string, number> = {};
  doc.descendants((node) => {
    for (const mark of node.marks) {
      const key = `${mark.type.name}: ${node.text}`;
      marked[key] = (marked[key] ?? 0) + 1;
    }
  });
  expect(marked).toEqual({
    "strong: bold": 500,
    "emphasis: slanted": 500,
    "strike_through: struck": 500,
  });
});
