import { beforeAll, describe, expect, test } from "bun:test";
import { fullText, placesCases, placesOf, treeCases } from "../scripts/display-cases.js";
import { lazyDocument, mixedDocument, pick, random } from "../scripts/markdown-texts.js";
import type { DocumentJSON } from "../src/document-json.js";
import type { DisplayMode } from "../src/server-display.js";
import type { Outline } from "../src/server-outline.js";
import { createServerText, type ServerText } from "../src/server-text.js";
import { serverBlockSchema } from "./block-schema-fixture";

interface Span {
  readonly start: number;
  readonly end: number;
}

const SEEDS = Array.from({ length: 2_000 }, (_, index) => index + 1);

const MODES: readonly DisplayMode[] = ["latest", "version", "body", "answer"];

let text: ServerText;

beforeAll(async () => {
  text = await createServerText(serverBlockSchema);
});

const outlineOf = (markdown: string, mode: DisplayMode): Outline =>
  text.displayOutlines([{ markdown, mode }])[0];

const wordsOf = (words: string): string[] => words.match(/w\d+/g) ?? [];

function spansOf(outline: Outline): Readonly<Record<string, readonly Span[]>> {
  const at = (start: number) => ({ start, end: start });
  return {
    code: outline.code,
    links: outline.links.flatMap(({ open, words, close }) => [
      { start: open, end: open + 1 },
      { start: words, end: close },
    ]),
    marks: outline.marks.flatMap(({ open, close }) => [open, close]),
    addresses: outline.addresses,
    comments: outline.comments,
    prose: outline.prose,
    blocks: outline.blocks.map(at),
    images: outline.images.map(at),
    markers: outline.markers.map(at),
  };
}

function misplaced(outline: Outline, size: number): string[] {
  return Object.entries(spansOf(outline)).flatMap(([list, spans]) => {
    const sorted = [...spans].sort((a, b) => a.start - b.start || a.end - b.end);
    return sorted.every(({ start, end }, index) => {
      return start >= (sorted[index - 1]?.end ?? 0) && end >= start && end <= size;
    })
      ? []
      : [list];
  });
}

function wordsInCodeOfTree(node: DocumentJSON, inCode = false): string[] {
  const isCode = inCode || node.type === "code_block";
  if (node.type === "text") {
    const marked = node.marks?.some(({ type }) => type === "inlineCode") ?? false;
    return isCode || marked ? wordsOf(node.text ?? "") : [];
  }
  return node.content?.flatMap((child) => wordsInCodeOfTree(child, isCode)) ?? [];
}

function wordsInCode(markdown: string, code: Outline["code"]): string[] {
  const bytes = Buffer.from(markdown);
  return code.flatMap(({ start, end }) => wordsOf(bytes.toString("utf8", start, end)));
}

const numberedBlocks = [
  "W W `W W` W",
  "# W `W` W",
  "```js\nW\nW\n```",
  "~~~\nW `W`\n\nW\n~~~",
  "    W\n    W",
  "- W\n- `W`\n\n  ```\n  W\n  ```",
  "1. W\n   > W `W`",
  "> W\n> ```\n> W\n> ```",
  "| W | `W` |\n| - | - |\n| `W \\| W` | W |",
  "**W `W`** [W `W`](/u) ![W `W`](/u)",
  "<div>\nW `W`\n</div>",
  "W <!-- `W` --> `W`",
  ":::callout{}\nW `W`\n\n```\nW\n```\n:::",
  ':::callout{kind="none"}\nW `W`\n\n```\nW\n```\n:::',
  ":::nobody\nW `W`\n:::",
  "W \\`W` W`` `W``",
  "[W `W`][r]\n\n[r]: /u",
  "W[^n]\n\n[^n]: W `W`",
  "🛶 `W` é `W`",
  "```\nW",
] as const;

function numberedDocument(seed: number): string {
  const next = random(seed);
  const blocks = Array.from({ length: 1 + Math.floor(next() * 5) }, () =>
    pick(next, numberedBlocks)
  );
  let word = 0;
  const markdown = blocks.join(next() < 0.8 ? "\n\n" : "\n").replace(/W/g, () => `w${word++}`);
  return next() < 0.2 ? `\ufeff${markdown.replaceAll("\n", "\r\n")}` : markdown;
}

describe("displayOutlines", () => {
  for (const row of placesCases()) {
    test(`${row.name}, ${row.mode}`, () => {
      expect(placesOf(text, row)).toEqual(row.places);
    });
  }

  test("counts bytes", () => {
    const rows = placesCases().filter(({ name }) => name.startsWith("bytes"));
    expect(rows.length).toBeGreaterThan(3);
    for (const { markdown, mode } of rows) {
      const outline = outlineOf(markdown, mode);
      const bytes = Buffer.from(markdown);
      const from = (start: number, size: number) => bytes.toString("utf8", start, start + size);
      for (const { open, close } of outline.marks) {
        const sign = from(open.start, open.end - open.start);
        expect(sign).toMatch(/^(?:[*_]{1,2}|~{1,2})$/);
        expect(from(close.start, close.end - close.start)).toBe(sign);
      }
      for (const { open, words } of outline.links) {
        expect(from(open, 1) + from(words, 1)).toMatch(/^[[!]\]$/);
      }
      for (const { start } of outline.code) expect(from(start, 1)).toMatch(/[`~]/);
      for (const { start, end } of outline.comments)
        expect(from(start, end - start)).toBe("<!-- -->");
      for (const start of outline.images) expect(from(start, 2)).toBe("![");
      for (const start of outline.markers) expect(from(start, 1)).toMatch(/[-*+.)]/);
      for (const start of outline.blocks) expect(from(start, 1)).toMatch(/\S/);
    }
  });

  test("each range lies in the text, and the ranges of one list do not overlap", () => {
    const wrong = SEEDS.flatMap((seed) => {
      const markdown = seed % 2 === 0 ? mixedDocument(seed) : lazyDocument(seed);
      const outline = outlineOf(markdown, MODES[seed % MODES.length]);
      return misplaced(outline, Buffer.byteLength(markdown)).map((list) => ({ seed, list }));
    });
    expect(wrong).toEqual([]);
  });

  test("a word in code is code in each reading", () => {
    let codeWords = 0;
    const wrong = SEEDS.flatMap((seed) => {
      const markdown = numberedDocument(seed);
      const mode = MODES[seed % MODES.length];
      const [tree] = text.displayTrees([{ markdown, mode }]);
      const shown = wordsInCodeOfTree(JSON.parse(tree));
      const { code } = outlineOf(markdown, mode);
      codeWords += shown.length;
      const readings = [wordsInCode(markdown, code)];
      if (mode === "latest" || mode === "version") {
        const [strict] = text.readPieces([{ markdown, place: "whole", source: "stored" }]);
        if (strict.kind === "answered") {
          readings.push(strict.blocks.flatMap((block) => wordsInCodeOfTree(block.toJSON())));
        }
      }
      return readings.every((words) => Bun.deepEquals(words, shown)) ? [] : [{ seed, markdown }];
    });
    expect(wrong).toEqual([]);
    expect(codeWords).toBeGreaterThan(SEEDS.length);
  });

  test("a range that is missing from code is a word that the tree alone shows as code", () => {
    const markdown = "w0 `w1` w2 `w3`";
    const { code } = outlineOf(markdown, "latest");
    const [tree] = text.displayTrees([{ markdown, mode: "latest" }]);
    expect(wordsInCode(markdown, code)).toEqual(wordsInCodeOfTree(JSON.parse(tree)));
    expect(wordsInCode(markdown, code.slice(0, -1))).toEqual(["w1"]);
  });

  test("a text past a limit has no entry", () => {
    const row = treeCases().find(({ name }) => name === "past-the-element-limit");
    if (row === undefined) throw new Error("the table has no text past the element limit");
    const outline = outlineOf(fullText(row, row.markdown), row.mode);
    expect(Object.values(outline).flat()).toEqual([]);
  });
});
