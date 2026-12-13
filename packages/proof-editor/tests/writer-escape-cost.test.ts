import { expect, test } from "bun:test";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { remarkWithoutEmptyTexts } from "../src/without-empty-texts.js";
import { parsedWithinCostBoundsAtThreeSizes } from "./cpu-time";

/** The run lengths the write is read at: the largest is 16 times the smallest, so a cost that
 *  grows with the square of the run reads about 256 times against the bound of 64. */
const RUN_LENGTHS = [4_000, 16_000, 64_000] as const;

const engine = await createHeadlessProof({ blockId: null });

type EmptyParagraphs = { type: "root"; children: { type: "paragraph"; children: [] }[] };

function emptyParagraphs(count: number): EmptyParagraphs {
  return {
    type: "root",
    children: Array.from({ length: count }, () => ({ type: "paragraph", children: [] })),
  };
}

test("a run of empty paragraphs is written in time that grows linearly with its length", () => {
  // The engine's writer runs remarkWithoutEmptyTexts right after remark-stringify
  // (src/lib-headless.ts); it reads a writing back only where it holds U+0085.
  const unread = (): never => {
    throw new Error("a writing without U+0085 is never read back");
  };
  const staged = unified().use(remarkStringify).use(remarkWithoutEmptyTexts, unread);
  const roots = new Map<string, EmptyParagraphs>();
  // The cost helper builds each body before timing it; a write's input is a tree, so the body
  // names a root built here.
  const written = parsedWithinCostBoundsAtThreeSizes(
    "a run of empty paragraphs",
    RUN_LENGTHS,
    (count) => {
      roots.set(String(count), emptyParagraphs(count));
      return String(count);
    },
    (key) => staged.stringify(roots.get(key) as EmptyParagraphs)
  );
  // No list stands beside the run, so the stage keeps every paragraph: the writing is
  // remark-stringify's own.
  expect(written).toBe(unified().use(remarkStringify).stringify(emptyParagraphs(RUN_LENGTHS[2])));
});

test("dense punctuation escapes inspect only a linear number of numeric membership candidates", () => {
  const text = "a_b&".repeat(4096);
  const tree = documentFromJSON(engine.schema, {
    type: "doc",
    content: [{ type: "paragraph", content: [{ type: "text", text }] }],
  });
  const includes = Array.prototype.includes;
  let candidates = 0;
  // Native array scans in the JavaScript writer are invisible to the server's work counters.
  Array.prototype.includes = function <T>(this: T[], value: T, from?: number): boolean {
    if (typeof value === "number") candidates += this.length;
    return includes.call(this, value, from);
  };
  let written: string;
  try {
    written = engine.serializeMarkdown(tree);
  } finally {
    Array.prototype.includes = includes;
  }
  expect(engine.parseMarkdown(written).textContent).toBe(text);
  expect(candidates).toBeLessThan(16 * text.length);
});
