/**
 * The rows that hold two of the markdown parsers' patches (packages/proof-editor/docs/upstream.md,
 * "Editor and parser patches"): `patches/micromark-extension-gfm-footnote@2.1.0.patch` and
 * `patches/mdast-util-from-markdown@2.0.3.patch`.
 *
 * Each patch has rows of two kinds. A cost row reads a shape the unpatched package parses in time
 * that grows with the square of its size, at three sizes, in CPU time (tests/cpu-time.ts): it
 * prints the three readings, and holds each of the two larger sizes to `parseCpuBudgetMs` and to
 * the growth check of `costGrewTooFast` across the step from the smallest size to it, and then
 * holds the largest size's parse to its exact output. The largest step is 16, so its bound is 64
 * times, against about 256 times for a cost that grows with the square of the size; the middle
 * step is 4, whose bound of 16 such a cost only equals, so it is the largest step that tells the
 * two apart. The flat list's row also counts the array elements its parse's splices move, and
 * holds that count to the same growth checks (`splicedElementsOf`). A correctness row parses a
 * small body whose output the patch's rewrite must keep exactly as the unpatched package gives it:
 * the patch is a cache, or a deferred write, and a fault in either is a wrong tree, not a slow one.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import {
  costGrewTooFast,
  fastestCpuTimeOf,
  linearSlack,
  measuredRowCeilingMs,
  parseCpuBudgetMs,
} from "./cpu-time";

/** The three sizes a cost row reads its shape at: the largest is 16 times the smallest. */
const SIZES = [1_000, 4_000, 16_000] as const;

/**
 * Reads `run` over the shape `build` makes at each of `sizes`, smallest first, prints the three
 * readings, and holds each larger size to `parseCpuBudgetMs` and to growing no more than
 * `linearSlack` times faster than the size did from the smallest, the largest first, since its
 * step tells a cost that grows with the square of the size from a linear one; then answers what
 * the largest size's parse produced, for the row to hold to its exact output.
 *
 * Every body is built before any is measured, as `parsedWithinCostBounds` in tests/cpu-time.ts
 * builds its two: building a body is not the work under test. A parse that threw is reported once
 * every cost assertion has passed, because a break can make a parse both dearer and throwing, and
 * the cost is what the row is for.
 */
function measureThreeSizes<T>(
  name: string,
  sizes: readonly [number, number, number],
  build: (size: number) => string,
  run: (body: string) => T
): T {
  const bodies = sizes.map(build);
  let parsed: T | undefined;
  // The largest size is measured last, so `parsed` is what its measured parse produced.
  const readings = bodies.map((body) =>
    fastestCpuTimeOf(() => {
      parsed = run(body);
    })
  );
  const [small, , large] = sizes;
  const smallMs = readings[0]?.cpuMs ?? Number.NaN;
  const largeMs = readings[2]?.cpuMs ?? Number.NaN;
  const times = sizes
    .map((size, index) => `n=${size} -> ${(readings[index]?.cpuMs ?? Number.NaN).toFixed(1)}ms`)
    .join(", ");
  console.log(
    `[cpu-time] ${name}: ${times} (ratio ${large / small}x -> ${(largeMs / smallMs).toFixed(1)}x, bound <= ${linearSlack * (large / small)}x)`
  );
  for (const [index, size] of [...sizes.entries()].slice(1).reverse()) {
    const ms = readings[index]?.cpuMs ?? Number.NaN;
    const step = size / small;
    expect(ms, `${name} cost ${Math.round(ms)} ms of CPU time at n=${size}`).toBeLessThan(
      parseCpuBudgetMs
    );
    expect(
      costGrewTooFast(smallMs, ms, step),
      `${name} cost ${(ms / smallMs).toFixed(1)} times as much at n=${size} as at n=${small}, for a size ${step} times larger (at most ${linearSlack * step} times)`
    ).toBe(false);
  }
  // The largest size's throw first: it is the side the row reads its document from.
  for (const reading of [...readings].reverse()) if (reading.threw) throw reading.thrown;
  if (parsed === undefined) throw new Error("the measured parse produced no document");
  return parsed;
}

/** The headless engine, built once: building one costs about as much as a small parse. */
let engine: Promise<HeadlessProofEditor> | undefined;

function headlessProof(): Promise<HeadlessProofEditor> {
  engine ??= createHeadlessProof();
  return engine;
}

/** `node` as its type, a footnote node's label, and its texts and children, without the block ids
 *  a parse mints: the exact output a row compares. */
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
    // With no footnote defined, no `]` can end a footnote call, so none needs the scan back over
    // the events before it that each `]` made unpatched.
    const proof = await headlessProof();
    const doc = measureThreeSizes("brackets with no footnote definition", SIZES, brackets, (body) =>
      proof.parseMarkdown(body)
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
    // With a footnote defined, each `]` scans back, and starts where the scan of the `]` before it
    // stopped (`_gfmFootnoteCallStop`).
    const proof = await headlessProof();
    const doc = measureThreeSizes(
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
  // A call that resolves rewrites the events from its opening up, so the place the last scan
  // stopped is dropped (`resolveToPotentialGfmFootnoteCall`); the call after the brackets is found
  // by a scan that starts again.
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

/**
 * How many array elements the `Array.prototype.splice` calls of `run` move: for each call, those
 * from its start to the end of its array, which an insertion or a removal there shifts. It is a
 * count of work, which no machine's speed changes. Bun moves an array's elements fast enough that
 * the unpatched `prepareList` costs a parse of a flat list tens of per cent more CPU time at these
 * sizes, not the multiple a growth check reads (n=16,000: 1,500 ms against 1,090 ms patched, in
 * this pod), while the elements it moves grow with the square of the list: 3,586 million at
 * n=16,000, 254 times the count at n=1,000, against 1.6 million and 16 times patched.
 */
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
    // remark-parse's parser is mdast-util-from-markdown's `fromMarkdown`, here with no extension,
    // so the cost read is that package's and micromark's alone, with no ProseMirror document.
    // Unpatched, `prepareList` splices each item's two events into the document's events, moving
    // every event after them each time.
    const processor = unified().use(remarkParse);
    const body = (size: number) => "- x\n".repeat(size);
    const root = measureThreeSizes(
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
    // Each larger size against the smallest, the largest first, as `measureThreeSizes` holds them.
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
  // A list inside an item is prepared before the list around it, so the patch adds every item's
  // events at once, sorted by place; the sort is stable, which keeps an inner item's exit before
  // the outer item's exit at the same place.
  const proof = await headlessProof();
  const doc = proof.parseMarkdown("- a\n  - b\n    - c\n  - d\n- e\n");
  expect(outline(doc)).toBe(
    'doc(bullet_list(list_item(paragraph("a"), bullet_list(list_item(paragraph("b"), ' +
      'bullet_list(list_item(paragraph("c")))), list_item(paragraph("d")))), list_item(paragraph("e"))))'
  );
});
