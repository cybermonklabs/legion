/**
 * The rows that hold the markdown parsers' patches (packages/proof-editor/docs/upstream.md,
 * "Editor and parser patches"): `patches/micromark-extension-gfm-footnote@2.1.0.patch`,
 * `patches/mdast-util-from-markdown@2.0.3.patch`, `patches/micromark@4.0.2.patch`,
 * `patches/micromark-util-subtokenize@2.1.0.patch`,
 * `patches/micromark-extension-gfm-autolink-literal@2.1.0.patch` and
 * `patches/mdast-util-gfm-autolink-literal@2.0.1.patch`.
 *
 * Each patch has rows of two kinds. A cost row reads a shape the unpatched package parses in time
 * that grows with the square of its size, at three sizes, in CPU time
 * (`parsedWithinCostBoundsAtThreeSizes` in tests/cpu-time.ts): it prints the three readings, and
 * holds each of the two larger sizes to `parseCpuBudgetMs` and to the growth check of
 * `costGrewTooFast` across the step from the smallest size to it, and then holds the largest size's
 * parse to its exact output. The largest step is 16, so its bound is 64 times, against about 256
 * times for a cost that grows with the square of the size; the middle step is 4, whose bound of 16
 * such a cost only equals, so it is the largest step that tells the two apart. The flat list's row
 * also counts the array elements its parse's splices move, and holds that count to the same growth
 * checks (`splicedElementsOf`). A correctness row parses a small body whose output the patch's
 * rewrite must keep exactly as the unpatched package gives it: the patch is a cache, or a deferred
 * write, and a fault in either is a wrong tree, not a slow one. A context row holds each compiler
 * handler to a fresh object with the fields `Object.assign` used to copy.
 *
 * The second patch also adds a measured inline bound and a cap on nested emphasis, strong and
 * strikethrough marks. Only the Go server's strict read sets them, and three engine-host rows test
 * them: within the bound the strict read matches an assembly without either; past it, every depth
 * gets the same refusal, including marks inside an image's label; and the refusal grows linearly
 * from an eighth of its full size to the full size (`refusalWithinCostBounds`). The cost row also
 * tests the hunk of `patches/micromark-core-commonmark@2.0.3.patch` that builds nested emphasis
 * events once rather than once per level.
 *
 * The autolink-literal rows each read a line of rejected bare-address candidates that overlap:
 * the unpatched tokenizer scanned each rejected domain, or walked back to an open label, from
 * every start, and the unpatched transform ran its URL pattern to the end of the run from every
 * rejected candidate.
 */

import { expect, test } from "bun:test";
import process from "node:process";
import { setImmediate as nextTurn } from "node:timers/promises";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { ParserState } from "@milkdown/transformer";
import { list, thematicBreak } from "micromark-core-commonmark";
import type { Code, Construct, Effects, Point, State, TokenizeContext } from "micromark-util-types";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { createEngineHost, type EngineAnswer, type EngineHost } from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  costGrewTooFast,
  linearSlack,
  measuredRowCeilingMs,
  parsedWithinCostBoundsAtThreeSizes,
  refusalWithinCostBounds,
} from "./cpu-time";

/** The three sizes a cost row reads its shape at: the largest is 16 times the smallest. */
const SIZES = [1_000, 4_000, 16_000] as const;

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
    // With a footnote defined, each `]` scans back, and starts where the scan of the `]` before it
    // stopped (`_gfmFootnoteCallStop`).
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
    // Each larger size against the smallest, the largest first, as
    // `parsedWithinCostBoundsAtThreeSizes` holds them.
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

test("mdast-util-from-markdown: every handler keeps a fresh context with the same fields", () => {
  const contexts: object[] = [];
  const processor = unified()
    .use(remarkParse)
    .use(function () {
      const data = this.data();
      data.fromMarkdownExtensions ??= [];
      data.fromMarkdownExtensions.push({
        enter: {
          codeTextSequence() {
            expect(Object.keys(this)).toEqual([
              "sliceSerialize",
              "stack",
              "tokenStack",
              "config",
              "enter",
              "exit",
              "buffer",
              "resume",
              "data",
            ]);
            contexts.push(this);
            Object.assign(this, { scratch: true });
          },
        },
      });
    });
  const root = processor.parse("`one` and ``two``") as unknown as MdastNode;
  expect(contexts).toHaveLength(4);
  expect(new Set(contexts).size).toBe(4);
  expect(mdastText(root)).toBe("one and two");
});

test(
  "micromark: many hard breaks scale linearly across 3 sizes",
  () => {
    // Each trailing-space suffix once inserted two events into the middle of the list, moving
    // everything after it. The suffix resolver now inserts them in one backward pass.
    const processor = unified().use(remarkParse);
    const root = parsedWithinCostBoundsAtThreeSizes(
      "a paragraph of hard breaks",
      SIZES,
      (size) => "a  \n".repeat(size),
      (markdown) => processor.parse(markdown) as unknown as MdastNode
    );
    const count = SIZES[2];
    const paragraph = root.children?.[0];
    expect(root.children?.length).toBe(1);
    expect(paragraph?.type).toBe("paragraph");
    expect(paragraph?.children?.filter((node) => node.type === "break").length).toBe(count - 1);
    expect(mdastText(root)).toBe("a".repeat(count));
  },
  measuredRowCeilingMs
);

/** The Go server's strict read (`ReadPolicy` of src/engine-host.ts), minting no id. */
const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

/** The engine host the Go server reads through, built once. */
let strictHost: Promise<EngineHost> | undefined;

function engineHost(): Promise<EngineHost> {
  strictHost ??= (async () => {
    const host = createEngineHost(serverBlockSchema);
    await host.ready;
    return host;
  })();
  return strictHost;
}

function strictRead(host: EngineHost, markdown: string): EngineAnswer {
  return host.call({ op: "read", markdown, policy: strict });
}

/** `marks` strong marks around `x`: two `*` either side open one. */
function nestedMarks(marks: number): string {
  const run = "**".repeat(marks);
  return `${run}x${run}`;
}

/** Text nested `depth` marks deep as the inline bound counts them: strong, emphasis and
 *  strikethrough in turn, a link halfway down, and innermost a code span beside an image. */
function mixedNesting(depth: number): string {
  const delimiters = ["**", "_", "~~", "*"];
  const levels = depth - 1;
  let inner = "`code` ![a b](i)";
  for (let level = levels - 1; level >= 0; level--) {
    if (level === Math.floor(levels / 2)) {
      inner = `[w${level} ${inner} w${level}](u${level})`;
    } else {
      const delimiter = delimiters[level % delimiters.length];
      inner = `${delimiter}w${level} ${inner} w${level}${delimiter}`;
    }
  }
  return inner;
}

/** `marks` strong marks inside an image's label inside a link: `marks + 2` marks deep. */
function imageInLink(marks: number): string {
  return `[![${nestedMarks(marks)}](u)](v)`;
}

test("mdast-util-from-markdown: a strict read's cap on nested marks builds every tree it keeps as without it", async () => {
  // A strict read counts links, images, code and the three delimiter marks while it compiles, and
  // leaves an emphasis, a strong or a strikethrough opened inside 101 others unbuilt
  // (`capInlineNesting`, src/server-checks.ts); an assembly with no server checks does neither.
  // Within the bound they read the same document.
  const host = await engineHost();
  const uncapped = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  const bodies = [
    ...Array.from({ length: 100 }, (_, index) => mixedNesting(index + 1)),
    imageInLink(98),
  ];
  for (const markdown of bodies) {
    const answer = strictRead(host, markdown);
    expect({ markdown, doc: "doc" in answer ? answer.doc : answer }).toEqual({
      markdown,
      doc: uncapped.parseMarkdown(markdown).toJSON(),
    });
  }
});

test("mdast-util-from-markdown: a strict read refuses marks nested past the bound in the same words at every depth", async () => {
  // Marks in an image's label count while the parse compiles, though the image keeps them only as
  // text, and so do marks a record mark's legacy code pair drops later. Each refusal names the
  // first textblock past the bound in document order.
  const host = await engineHost();
  const refusedOn = (line: number) => ({
    refusal: {
      message: `line ${line}: text nested past the inline bound`,
      line,
      kind: "inlineNesting",
    },
  });
  const run = nestedMarks(101);
  const cases: [string, number][] = [
    [mixedNesting(101), 1],
    [imageInLink(99), 1],
    [imageInLink(100), 1],
    [imageInLink(10_000), 1],
    [`a\n\n${imageInLink(10_000)}`, 3],
    [`${imageInLink(10_000)}\n\n${run}`, 1],
    [`${run}\n\n${imageInLink(10_000)}`, 1],
    [`${run}\n\n[^a]: ${imageInLink(10_000)}`, 1],
    [`${imageInLink(10_000)}\n\n[^a]: ${imageInLink(10_000)}`, 1],
    [`${"**".repeat(60)}![${nestedMarks(60)}](i)${"**".repeat(60)}`, 1],
    [
      `<span data-proof="comment" data-id="c1" data-by="ai:x"><code>a${nestedMarks(150)}b</code></span>`,
      1,
    ],
  ];
  for (const marks of [101, 201, 65_536]) {
    cases.push(
      [nestedMarks(marks), 1],
      [`Before.\n\n${nestedMarks(marks)}\n\n${nestedMarks(marks)}\n`, 3]
    );
  }
  for (const [markdown, line] of cases) {
    expect({ start: markdown.slice(0, 80), answer: strictRead(host, markdown) }).toEqual({
      start: markdown.slice(0, 80),
      answer: refusedOn(line),
    });
  }
});

test(
  "mdast-util-from-markdown: a strict read refuses 262,144 nested marks at a cost proportional to their length",
  async () => {
    // The strict read counts the run while it compiles, builds at most 101 delimiter marks, and
    // refuses the paragraph before any later recursive transform can walk the whole run.
    const host = await engineHost();
    refusalWithinCostBounds(
      "the strict read's refusal of nested marks",
      { name: "262,144 nested strong marks", grow: nestedMarks, full: 1 << 18 },
      (markdown) => {
        const answer = strictRead(host, markdown);
        if ("refusal" in answer) throw new Error(answer.refusal.message);
        return answer;
      },
      /^line 1: text nested past the inline bound$/
    );
  },
  measuredRowCeilingMs
);

test(
  "micromark-extension-gfm-autolink-literal: rejected overlapping domains scale linearly across 3 sizes",
  () => {
    // Each `www` after `_` starts a domain that reaches the final `.`, and an underscore in its
    // last two segments rejects it. A later start through that underscore is rejected without a
    // scan (`_gfmAutolinkDomainFailed`); unpatched, every start scanned to the end again.
    const processor = unified().use(remarkParse).use(remarkGfm);
    const sizes = [64, 256, 1_024] as const;
    const root = parsedWithinCostBoundsAtThreeSizes(
      "overlapping www domains with an underscore in the penultimate segment",
      sizes,
      (size) => `${"_www.a".repeat(size)}._\n`,
      (markdown) => processor.runSync(processor.parse(markdown)) as unknown as MdastNode
    );
    const emphasis = root.children?.[0]?.children?.[0];
    expect(root.children?.length).toBe(1);
    expect(root.children?.[0]?.children?.length).toBe(1);
    expect(emphasis?.type).toBe("emphasis");
    expect(emphasis?.children?.map((node) => node.type)).toEqual(["text", "link", "text"]);
    expect(emphasis?.children?.[0]?.value).toBe("www.a_".repeat(sizes[2] - 1));
    expect(mdastText(emphasis?.children?.[1] ?? { type: "" })).toBe("www.a");
    expect(emphasis?.children?.[2]?.value).toBe(".");
  },
  measuredRowCeilingMs
);

test(
  "mdast-util-gfm-autolink-literal: rejected decoded URL candidates scale linearly across 3 sizes",
  () => {
    // Decoded text nodes such as repeated `.www` or `éhttps://-a.` hold candidates `findUrl`
    // rejects by `previous` or `isCorrectDomain`; the wrapped `url.exec` skips those candidates
    // using cached domain-run boundaries instead of running `[^ \t\r\n]*` and `domain.split('.')`
    // to the end of the run from each one.
    const processor = unified().use(remarkParse).use(remarkGfm);
    const sizes = [256, 1_024, 4_096] as const;
    for (const repeat of [".www", "éhttps://-a."]) {
      const root = parsedWithinCostBoundsAtThreeSizes(
        `decoded rejected URLs: ${repeat}`,
        sizes,
        (size) => `${repeat.repeat(size)}._\n`,
        (markdown) => processor.runSync(processor.parse(markdown)) as unknown as MdastNode
      );
      expect(mdastText(root)).toBe(`${repeat.repeat(sizes[2])}._`);
      expect(root.children?.[0]?.children?.every((node) => node.type === "text")).toBe(true);
    }
  },
  measuredRowCeilingMs
);

test(
  "micromark-extension-gfm-autolink-literal: an open label before many email starts scales linearly across 3 sizes",
  () => {
    // Inside an open `[`, every word start checks `previousUnbalanced`. Without the clean-suffix
    // stack on `events`, each word walks back over every earlier event to `[`.
    const processor = unified().use(remarkParse).use(remarkGfm);
    const sizes = [512, 2_048, 8_192] as const;
    const root = parsedWithinCostBoundsAtThreeSizes(
      "email starts inside an unmatched link label",
      sizes,
      (size) => `[${"a *b* ".repeat(size)}`,
      (markdown) => processor.runSync(processor.parse(markdown)) as unknown as MdastNode
    );
    expect(mdastText(root)).toBe(`[${"a b ".repeat(sizes[2]).trimEnd()}`);
    expect(root.children?.[0]?.children?.filter((node) => node.type === "emphasis")).toHaveLength(
      sizes[2]
    );
  },
  measuredRowCeilingMs
);

test("@milkdown/transformer: a parse lists the schema's node and mark types once, not once for each node it matches", async () => {
  const proof = await createHeadlessProof();
  let listings = 0;
  proof.schema.nodes = new Proxy(proof.schema.nodes, {
    ownKeys(target) {
      listings++;
      return Reflect.ownKeys(target);
    },
  });
  proof.parseMarkdown("a\n");
  const before = listings;
  const doc = proof.parseMarkdown("a\n\n".repeat(2000));
  expect(doc.childCount).toBe(2000);
  expect(listings - before).toBe(0);
});

test("@milkdown/transformer: a parse visits its children without flattening a new array per node", async () => {
  const proof = await createHeadlessProof();
  const state = new ParserState(proof.schema as never);
  const children = Array.from({ length: 2000 }, () => ({
    type: "paragraph",
    children: [{ type: "text", value: "x" }],
  }));
  const flatten = Array.prototype.flat;
  let copies = 0;
  Array.prototype.flat = function (this: unknown[], depth?: number) {
    copies++;
    return flatten.call(this, depth);
  } as typeof Array.prototype.flat;
  let doc: ProseMirrorNode;
  try {
    state.next({ type: "root", children } as never);
    doc = state.toDoc() as unknown as ProseMirrorNode;
  } finally {
    Array.prototype.flat = flatten;
  }
  expect(doc.childCount).toBe(2000);
  expect(doc.textContent).toBe("x".repeat(2000));
  expect(copies).toBe(0);
  expect(() => new ParserState(proof.schema as never).next({ type: "unknown" } as never)).toThrow();
});

test("@milkdown/transformer: a write lists the schema's node and mark types once, not once for each node it writes", async () => {
  const proof = await createHeadlessProof();
  let listings = 0;
  proof.schema.nodes = new Proxy(proof.schema.nodes, {
    ownKeys(target) {
      listings++;
      return Reflect.ownKeys(target);
    },
  });
  const doc = proof.parseMarkdown("a\n\n".repeat(2000));
  proof.serializeMarkdown(proof.parseMarkdown("a\n"));
  const before = listings;
  expect(proof.parseMarkdown(proof.serializeMarkdown(doc)).childCount).toBe(2000);
  expect(listings - before).toBe(0);
});

test("micromark-core-commonmark: rejected thematic breaks skip tokenizer consumption", () => {
  const tokenize = thematicBreak.tokenize;
  let consumed = 0;
  thematicBreak.tokenize = function (effects, ok, nok) {
    return tokenize.call(
      this,
      {
        ...effects,
        consume(code) {
          if (code !== null) consumed++;
          effects.consume(code);
        },
      },
      ok,
      nok
    );
  };
  try {
    const processor = unified().use(remarkParse);
    const count = 512;
    processor.parse(`${"- ".repeat(count)}x`);
    expect(consumed).toBeLessThan(count);
    consumed = 0;
    const valid = processor.parse("***\n");
    expect(consumed).toBeGreaterThanOrEqual(3);
    expect(valid.children[0]?.type).toBe("thematicBreak");
  } finally {
    thematicBreak.tokenize = tokenize;
  }
});

test("micromark-extension-gfm-autolink-literal: rejected email words skip tokenizer attempts", () => {
  const processor = unified().use(remarkParse).use(remarkGfm).freeze();
  const targets = new Set<Construct>();
  for (const extension of (processor.data().micromarkExtensions ?? []).flat()) {
    for (const constructs of Object.values(extension.text ?? {})) {
      for (const construct of [constructs].flat()) {
        if (construct?.name === "emailAutolink") targets.add(construct);
      }
    }
  }
  expect(targets.size).toBeGreaterThan(0);
  let attempts = 0;
  const original = new Map(
    [...targets].map((construct) => [construct, construct.tokenize] as const)
  );
  for (const construct of targets) {
    const tokenize = construct.tokenize;
    construct.tokenize = function (effects, ok, nok) {
      attempts++;
      return tokenize.call(this, effects, ok, nok);
    };
  }
  try {
    const count = 512;
    processor.parse(`${"<a b='".repeat(count)}\n\n'>`);
    expect(attempts).toBeLessThan(count);
    attempts = 0;
    const address = processor.parse("a@b.test");
    expect(attempts).toBeGreaterThan(0);
    expect(address.children[0]).toMatchObject({
      type: "paragraph",
      children: [{ type: "link", url: "mailto:a@b.test" }],
    });
  } finally {
    for (const [construct, tokenize] of original) construct.tokenize = tokenize;
  }
});

test(
  "mdast-util-find-and-replace: a mebibyte paragraph of bare links replaces in place without spreading arguments",
  () => {
    // Unpatched, `parent.children.splice(index, 1, ...nodes)` passes ~299,590 replacement nodes as
    // call arguments and overflows V8's call stack on ~65k bare links. Counting the arguments each
    // `Array.prototype.splice` call takes catches the spread on any runtime: micromark's own
    // chunked splice passes at most 10,000 items and its 2 positions. Parsing the 1 MiB paragraph
    // holds the exact tree.
    const repeats = Math.floor((1 << 20) / "www\\.a ".length) - 1;
    const markdown = `${"www\\.a ".repeat(repeats)}._\n`;
    const processor = unified().use(remarkParse).use(remarkGfm);
    const splice = Array.prototype.splice;
    let maxSpliceArgs = 0;
    Array.prototype.splice = function (this: unknown[], ...args: unknown[]) {
      if (args.length > maxSpliceArgs) maxSpliceArgs = args.length;
      return Reflect.apply(splice, this, args);
    } as typeof splice;
    let root: MdastNode;
    try {
      root = processor.runSync(processor.parse(markdown)) as unknown as MdastNode;
    } finally {
      Array.prototype.splice = splice;
    }
    expect(maxSpliceArgs).toBeLessThanOrEqual(10_002);
    const children = root.children?.[0]?.children ?? [];
    expect(children.length).toBe(2 * repeats);
    expect(children.filter((node) => node.type === "link").length).toBe(repeats);
  },
  measuredRowCeilingMs
);

test.each([640, 2_560])(
  "micromark: finished tokenizer contexts release their effects for %i list items",
  async (items) => {
    const contexts = new Map<TokenizeContext, { effects: WeakRef<Effects>; start: Point }>();
    const processor = unified()
      .use(remarkParse)
      .use(function () {
        const data = this.data();
        data.micromarkExtensions ??= [];
        data.micromarkExtensions.push({
          text: {
            120: {
              tokenize(effects, _ok, nok) {
                contexts.set(this, { effects: new WeakRef(effects), start: this.now() });
                return nok;
              },
            },
          },
        });
      });
    const tree = processor.parse("- x\n".repeat(items));
    expect(tree.children).toHaveLength(1);
    expect(contexts.size).toBe(items);
    // WeakRef keeps its target through this job even after the last strong reference is gone.
    await nextTurn();
    Bun.gc(true);
    let retained = 0;
    const serializers = new Set<TokenizeContext["sliceSerialize"]>();
    const slicers = new Set<TokenizeContext["sliceStream"]>();
    const points = new Set<TokenizeContext["now"]>();
    const finalOffsets = new Set<number>();
    for (const [context, { effects, start }] of contexts) {
      if (effects.deref() !== undefined) retained++;
      serializers.add(context.sliceSerialize);
      slicers.add(context.sliceStream);
      points.add(context.now);
      finalOffsets.add(context.now().offset);
      const end = { ...start, _bufferIndex: start._bufferIndex + 1 };
      expect(context.sliceSerialize({ start, end })).toBe("x");
      expect(context.sliceStream({ start, end })).toEqual(["x"]);
      expect(context.now().offset).toBeGreaterThanOrEqual(start.offset + 1);
      expect(context.now()).not.toBe(context.now());
    }
    expect(serializers.size).toBe(1);
    expect(slicers.size).toBe(1);
    expect(points.size).toBe(items);
    expect(finalOffsets.size).toBe(items);
    console.log(
      `micromark: ${items} retained contexts keep ${retained} effects; heap ${process.memoryUsage().heapUsed} bytes`
    );
    expect(retained).toBeLessThan(items / 4);
  }
);

test("micromark: a deep list reuses one continuation attempt across blank lines", () => {
  const continuation = list.continuation;
  if (continuation === undefined) throw new Error("native list construct has no continuation");
  const tokenize = continuation.tokenize;
  const blankOks = new Set<State>();
  let blankCalls = 0;
  continuation.tokenize = function (effects, ok, nok) {
    const inner = tokenize.call(this, effects, ok, nok);
    return (code: Code) => {
      if (code === null || code === -5 || code === -4 || code === -3) {
        blankCalls++;
        blankOks.add(ok);
      }
      return inner(code);
    };
  };
  try {
    let markdown = "";
    for (let level = 0; level < 10; level++) markdown += `${"  ".repeat(level)}- a\n`;
    markdown += `${"\n".repeat(200)}${"  ".repeat(9)}- b\n`;
    const root = unified().use(remarkParse).parse(markdown) as unknown as MdastNode;
    expect(blankCalls).toBeGreaterThanOrEqual(2_000);
    expect(blankOks.size).toBe(1);
    let deepest: MdastNode | undefined = root.children?.[0];
    for (let level = 1; level < 10; level++) deepest = deepest?.children?.[0]?.children?.[1];
    expect(deepest?.type).toBe("list");
    expect(deepest?.children?.length).toBe(2);
  } finally {
    continuation.tokenize = tokenize;
  }
});

/** `depth` list markers on one line, then `lines` blank lines: `depth` items open over every line. */
function markersThenBlankLines(depth: number, lines: number): string {
  return `${"- ".repeat(depth)}x\n${"\n".repeat(lines)}`;
}

/**
 * Holds `root` to `depth` lists nested on its first line around the paragraph `x`, each list and
 * item ending where that line ends, before the blank lines below it, as the unpatched packages
 * read it.
 */
function expectMarkersOnOneLine(root: MdastNode, depth: number): void {
  const lineEnd = 2 * depth + 1;
  let node: MdastNode | undefined = root;
  for (let level = 0; level < depth; level++) {
    const list: MdastNode | undefined = node?.children?.[0];
    expect(node?.children?.length).toBe(1);
    expect(list).toMatchObject({ type: "list", position: { end: { offset: lineEnd } } });
    expect(list?.children?.length).toBe(1);
    node = list?.children?.[0];
    expect(node).toMatchObject({ type: "listItem", position: { end: { offset: lineEnd } } });
  }
  expect(node?.children).toMatchObject([
    { type: "paragraph", children: [{ type: "text", value: "x" }] },
  ]);
}

/** How many array elements the `Array.from` calls of `run` copy out of arrays. */
function arrayElementsCopiedOf(run: () => unknown): number {
  const from = Array.from;
  let copied = 0;
  Array.from = ((items: ArrayLike<unknown>, ...rest: unknown[]) => {
    if (Array.isArray(items)) copied += items.length;
    return Reflect.apply(from, Array, [items, ...rest]);
  }) as typeof from;
  try {
    run();
  } finally {
    Array.from = from;
  }
  return copied;
}

test("micromark-util-subtokenize: the exits of items open together cross the blank lines below them once", () => {
  // The end of the document exits every open item at once. Unpatched, each exit walked back over
  // the blank lines before it and moved them: 16.6 times the elements at a depth of 40 as at 1.
  const processor = unified().use(remarkParse);
  const lines = 4_000;
  const shallow = splicedElementsOf(() => processor.parse(markersThenBlankLines(1, lines)));
  let root: MdastNode | undefined;
  const deep = splicedElementsOf(() => {
    root = processor.parse(markersThenBlankLines(40, lines)) as unknown as MdastNode;
  });
  console.log(
    `[splice-moves] 1 and 40 open items over ${lines} blank lines: ${shallow} and ${deep}`
  );
  expect(deep).toBeLessThan(2 * shallow);
  if (root === undefined) throw new Error("the deep body read no tree");
  expectMarkersOnOneLine(root, 40);
});

test("micromark: an attempt keeps the open tokens without copying them", () => {
  // The document tokenizer holds the token of every open item, and tries every item's
  // continuation on every line. Unpatched, each attempt copied all those tokens: at a depth of
  // 40, 545 times the elements copied at a depth of 1.
  const processor = unified().use(remarkParse);
  const lines = 4_000;
  const shallow = arrayElementsCopiedOf(() => processor.parse(markersThenBlankLines(1, lines)));
  let root: MdastNode | undefined;
  const deep = arrayElementsCopiedOf(() => {
    root = processor.parse(markersThenBlankLines(40, lines)) as unknown as MdastNode;
  });
  console.log(
    `[array-copies] 1 and 40 open items over ${lines} blank lines: ${shallow} and ${deep}`
  );
  expect(deep).toBeLessThan(2 * shallow);
  if (root === undefined) throw new Error("the deep body read no tree");
  expectMarkersOnOneLine(root, 40);
});

test("micromark: an open item goes on through a blank line outside any attempt", () => {
  // Each attempt that succeeds hands its construct's resolvers its events (`resolveTo` among
  // them), so the reads of that field count the continuation's attempts. Unpatched, every open
  // item went on through every blank line inside one, whose store of the state guarded a failure
  // that cannot come there.
  const continuation = list.continuation;
  if (continuation === undefined) throw new Error("native list construct has no continuation");
  let attempts = 0;
  Object.defineProperty(continuation, "resolveTo", {
    configurable: true,
    get() {
      attempts++;
      return undefined;
    },
  });
  try {
    const lines = 200;
    const root = unified().use(remarkParse).parse(markersThenBlankLines(10, lines));
    expect(attempts).toBeLessThan(lines);
    expectMarkersOnOneLine(root as unknown as MdastNode, 10);
  } finally {
    Reflect.deleteProperty(continuation, "resolveTo");
  }
});

function expectAllocationList(tree: unknown, items: number): void {
  expect(tree).toMatchObject({
    type: "root",
    children: [
      {
        type: "list",
        ordered: false,
        children: Array.from({ length: items }, () => ({
          type: "listItem",
          children: [{ type: "paragraph", children: [{ type: "text", value: "x" }] }],
        })),
      },
    ],
  });
}

test("unist-util-visit-parents: visiting ordinary lists does not name a new function for every node", () => {
  const processor = unified().use(remarkParse).use(remarkGfm).freeze();
  const items = 2_048;
  const define = Object.defineProperty;
  let names = 0;
  let tree: unknown;
  Object.defineProperty = (target, key, descriptor) => {
    if (typeof target === "function" && key === "name") names++;
    return define(target, key, descriptor);
  };
  try {
    tree = processor.parse("- x\n".repeat(items));
  } finally {
    Object.defineProperty = define;
  }
  expectAllocationList(tree, items);
  expect(names).toBeLessThan(items / 4);
});

test("mdast-util-find-and-replace: singleton content does not need one sibling-index map per node", () => {
  const processor = unified().use(remarkParse).use(remarkGfm).freeze();
  const items = 2_048;
  const set = Map.prototype.set;
  const seen = new WeakSet<object>();
  let maps = 0;
  let tree: unknown;
  Map.prototype.set = function (key, value) {
    if (
      typeof key === "object" &&
      key !== null &&
      typeof key.type === "string" &&
      typeof value === "number" &&
      !seen.has(this)
    ) {
      seen.add(this);
      maps++;
    }
    return set.call(this, key, value);
  };
  try {
    tree = processor.parse("- x\n".repeat(items));
  } finally {
    Map.prototype.set = set;
  }
  expectAllocationList(tree, items);
  expect(maps).toBeLessThan(items / 4);
});
