/**
 * A strong, emphasis or strikethrough mark whose words start or end with Unicode whitespace other
 * than a space - a tab (U+0009), a no-break space (U+00A0), an ideographic space (U+3000), a
 * byte-order mark (U+FEFF) - puts its delimiter run beside that whitespace, where CommonMark's
 * flanking rules open or close no run. Written as it is, the run reads back as literal delimiters
 * and the mark is lost; written as a character reference, which the flanking rules read as
 * punctuation, with the letter outside the run a reference too where the run needs one, it reads
 * back as the mark.
 *
 * `tests/fixtures/inline-unicode-boundaries.json` is the inventory: each mark, each of the four
 * characters, at the marked words' start, end or both, or alone as the marked text, beside letters
 * (`Alpha`, `Omega`), at the paragraph's edges, right after a hard break (`Alpha`, a hard break,
 * `Omega`), or beside a symbol outside the Basic Multilingual Plane (`Alpha` and U+1F600, U+1F600
 * and `Omega`). A reading counts the hard break as one line feed. The row holds the inventory to
 * the rule that prescribes it, reads each fixture's seed - every character a numeric character
 * reference, the hard break a backslash before a line feed - with the engine, which must read it
 * as the fixture, and then holds the headless writer's Markdown of each fixture to the same
 * reading. Go's `TestRenderInlineUnicodeBoundaryFixtures` (`pmdoc/render_readback_test.go`)
 * reads the same inventory and reads this writer's Markdown, the live editor's and Go's own with
 * Go's reader and the engine's; `packages/dispatch/e2e/inline-writer-boundaries.e2e.ts` drives the
 * live editor and a priority's save in a browser over it.
 *
 * A run whose words start or end with U+000B or U+0085, or that stands right beside either or
 * beside a noncharacter outside the Basic Multilingual Plane such as U+1FFFE or U+10FFFF, is the
 * other case: both readers decode a numeric reference to any of them as U+FFFD, so the writer
 * writes the character itself, and the text survives where the mark cannot. The row `characters
 * that decode as U+FFFD are written raw` holds this writer to writing no reference that either
 * reader decodes as U+FFFD, and the browser row of the same name reads its Markdown, and the live
 * editor's, with Go's reader too.
 *
 * That row and `touching underscore marks keep both marks` take their paragraphs from
 * `tests/fixtures/inline-writer-trees.json`, each the tree the editor holds and the reading both
 * readers must give back, which Go's `TestRenderWritesNoReplacementReference` and the browser
 * rows of `packages/dispatch/e2e/inline-writer-boundaries.e2e.ts` read too.
 */

import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { decodeNumericCharacterReference } from "micromark-util-decode-numeric-character-reference";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

type MarkName = "strong" | "emphasis" | "strikethrough";
type Edge = "leading" | "trailing" | "both" | "only";
type Context = "adjacent-letters" | "paragraph-edges" | "after-break" | "astral-neighbours";

/** A member of the inventory: its name, its mark, character, edge and context, the paragraph as
 *  a ProseMirror document, the paragraph's text with its hard break as a line feed, the mark's
 *  range [from, to) over that text in code points, and its seed, the paragraph as Markdown with
 *  every character a numeric character reference and the hard break a backslash before a line
 *  feed. */
interface Fixture {
  readonly name: string;
  readonly mark: MarkName;
  readonly character: string;
  readonly edge: Edge;
  readonly context: Context;
  readonly input: DocumentJSON;
  readonly text: string;
  readonly range: readonly [number, number];
  readonly seed: string;
}

/** A paragraph as a reader reads it: its text, a hard break a line feed, and each mark's ranges
 *  over it in code points, adjacent runs of one mark joined. */
interface Reading {
  readonly text: string;
  readonly marks: readonly (readonly [string, number, number])[];
}

const { fixtures }: { readonly fixtures: readonly Fixture[] } = JSON.parse(
  readFileSync(new URL("./fixtures/inline-unicode-boundaries.json", import.meta.url), "utf8")
);

/** A run of a paragraph of `tests/fixtures/inline-writer-trees.json`: its text, and its marks,
 *  each by its schema type and, for strong and emphasis, the marker it is held with. */
interface TreeRun {
  readonly text: string;
  readonly marks: readonly { readonly type: string; readonly marker?: string }[];
}

/** A paragraph of `tests/fixtures/inline-writer-trees.json`: its name, its runs as the editor
 *  holds them, in order, and the reading both readers must give back. */
interface WriterTree {
  readonly name: string;
  readonly runs: readonly TreeRun[];
  readonly reading: Reading;
}

/** The shared trees this file reads: the paragraphs of `characters that decode as U+FFFD are
 *  written raw`, each with the character it must hold once, and of `touching underscore marks
 *  keep both marks`. */
const trees: {
  readonly replaced: readonly (WriterTree & { readonly character: string })[];
  readonly touching: readonly WriterTree[];
} = JSON.parse(
  readFileSync(new URL("./fixtures/inline-writer-trees.json", import.meta.url), "utf8")
);

/** Each mark's schema mark, the word its trailing case marks, and its delimiter. */
const MARKS: Record<
  MarkName,
  { readonly mark: DocumentMarkJSON; readonly leftWord: string; readonly delimiter: string }
> = {
  strong: { mark: { type: "strong", attrs: { marker: "*" } }, leftWord: "Bold", delimiter: "**" },
  emphasis: { mark: { type: "emphasis", attrs: { marker: "*" } }, leftWord: "em", delimiter: "*" },
  strikethrough: { mark: { type: "strike_through" }, leftWord: "del", delimiter: "~~" },
};
const CHARACTERS = [0x9, 0xa0, 0x3000, 0xfeff];
/** The marked text of each edge, from the character and the mark's word. */
const MARKED: Record<Edge, (space: string, leftWord: string) => string> = {
  leading: (space) => `${space}text`,
  trailing: (space, leftWord) => `${leftWord}${space}`,
  both: (space) => `${space}text${space}`,
  only: (space) => space,
};
/** The plain text before and after the marked words, a line feed standing for a hard break. */
const CONTEXTS: Record<Context, readonly [string, string]> = {
  "adjacent-letters": ["Alpha", "Omega"],
  "paragraph-edges": ["", ""],
  "after-break": ["Alpha\n", "Omega"],
  "astral-neighbours": ["Alpha\u{1F600}", "\u{1F600}Omega"],
};
/** The hard break a backslash before a line feed reads as, in both readers. */
const HARD_BREAK: DocumentJSON = { type: "hardbreak", attrs: { isInline: false } };

/** The inline nodes of the plain text `text`: each of its lines as a text node, with a hard break
 *  between each two. */
function plainNodes(text: string): DocumentJSON[] {
  return text
    .split("\n")
    .flatMap((line, at): DocumentJSON[] => [
      ...(at > 0 ? [HARD_BREAK] : []),
      ...(line ? [{ type: "text", text: line }] : []),
    ]);
}

/** `runs` as a document of one paragraph: each run a text node under its marks, a strong or
 *  emphasis mark held with its marker. */
function paragraphDocument(runs: readonly TreeRun[]): DocumentJSON {
  const content = runs.map(
    ({ text, marks }): DocumentJSON =>
      marks.length === 0
        ? { type: "text", text }
        : {
            type: "text",
            text,
            marks: marks.map(({ type, marker }) =>
              marker === undefined ? { type } : { type, attrs: { marker } }
            ),
          }
  );
  return { type: "doc", content: [{ type: "paragraph", content }] };
}

/** Each code point of `text` as its hexadecimal numeric character reference, and each line feed,
 *  a hard break, as a backslash before a line feed. */
function references(text: string): string {
  return [...text]
    .map((char) =>
      char === "\n" ? "\\\n" : `&#x${char.codePointAt(0)?.toString(16).toUpperCase()};`
    )
    .join("");
}

/** The inventory: every mark, character, edge and context, in that order. */
function inventory(): Fixture[] {
  const out: Fixture[] = [];
  for (const mark of Object.keys(MARKS) as MarkName[]) {
    const { mark: schemaMark, leftWord, delimiter } = MARKS[mark];
    for (const point of CHARACTERS) {
      const space = String.fromCodePoint(point);
      const character = codePointName(point);
      for (const edge of Object.keys(MARKED) as Edge[]) {
        for (const context of Object.keys(CONTEXTS) as Context[]) {
          const words = MARKED[edge](space, leftWord);
          const [before, after] = CONTEXTS[context];
          const content: DocumentJSON[] = [
            ...plainNodes(before),
            { type: "text", text: words, marks: [schemaMark] },
            ...plainNodes(after),
          ];
          const start = [...before].length;
          out.push({
            name: `${mark} ${character} ${edge} ${context}`,
            mark,
            character,
            edge,
            context,
            input: { type: "doc", content: [{ type: "paragraph", content }] },
            text: before + words + after,
            range: [start, start + [...words].length],
            seed:
              references(before) + delimiter + references(words) + delimiter + references(after),
          });
        }
      }
    }
  }
  return out;
}

/** The reading a fixture declares: its text, with its one mark over its range. */
function declared(fixture: Fixture): Reading {
  return {
    text: fixture.text,
    marks: [[MARKS[fixture.mark].mark.type, fixture.range[0], fixture.range[1]]],
  };
}

/** `doc`'s reading where it is one paragraph, else what it holds instead. A hard break reads as
 *  one line feed. */
function readingOf(doc: ProseMirrorNode): Reading | string {
  if (doc.childCount !== 1 || doc.firstChild?.type.name !== "paragraph") {
    return `${doc.childCount} blocks: ${doc.content.content.map((child) => child.type.name)}`;
  }
  let text = "";
  const marks: [string, number, number][] = [];
  doc.firstChild.forEach((child) => {
    const value = child.type.name === "hardbreak" ? "\n" : (child.text ?? "");
    const from = [...text].length;
    const to = from + [...value].length;
    for (const mark of child.marks) {
      const open = marks.find(([name, , end]) => name === mark.type.name && end === from);
      if (open) open[2] = to;
      else marks.push([mark.type.name, from, to]);
    }
    text += value;
  });
  return { text, marks };
}

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

test("headless Unicode boundary fixtures retain text and marks", () => {
  expect(fixtures, "the inventory of every mark, character, edge and context").toEqual(inventory());

  // Each seed first reads as its fixture, so a writer is held only to a paragraph the engine can
  // read back at all.
  const seeds = fixtures.flatMap((fixture) => {
    const reading = readingOf(engine.parseMarkdown(fixture.seed));
    return Bun.deepEquals(reading, declared(fixture), true)
      ? []
      : [{ name: fixture.name, reading }];
  });
  expect(seeds, "the seeds the engine reads otherwise than their fixtures").toEqual([]);

  const misread = fixtures.flatMap((fixture) => {
    const written = engine.serializeMarkdown(documentFromJSON(engine.schema, fixture.input));
    const reading = readingOf(engine.parseMarkdown(written));
    return Bun.deepEquals(reading, declared(fixture), true)
      ? []
      : [{ name: fixture.name, written, reading }];
  });
  expect(misread, "the headless writings the engine reads otherwise than their fixtures").toEqual(
    []
  );
});

/** `point` as `U+` and at least four upper-case hexadecimal digits. */
function codePointName(point: number): string {
  return `U+${point.toString(16).toUpperCase().padStart(4, "0")}`;
}

/** Whether `markdown` holds a numeric character reference, hexadecimal or decimal, that the
 *  readers decode as U+FFFD (micromark-util-decode-numeric-character-reference). */
function holdsReplacedReference(markdown: string): boolean {
  return [...markdown.matchAll(/&#(?:[xX]([0-9A-Fa-f]{1,6})|([0-9]{1,7}));/g)].some(
    ([, hex, decimal]) =>
      decodeNumericCharacterReference(hex ?? decimal ?? "", hex === undefined ? 10 : 16) ===
      "\uFFFD"
  );
}

test("characters that decode as U+FFFD are written raw", () => {
  // The paragraphs of the shared trees' `replaced` set, each built as the document: no Markdown
  // spelling of such a run reads as its tree in both readers. Twelve hold plain `Alpha`, the mark
  // over U+000B or U+0085 and `text` (leading) or over the mark's word and the character
  // (trailing), and plain `Omega`. Six hold the character right outside a strong run whose words
  // start or end with punctuation, where a letter would be written as a reference: U+000B, U+0085,
  // and U+1FFFE, which the writer meets one half of its surrogate pair at a time. And one holds
  // U+10FFFF right before a run whose words start with a no-break space, where both would be
  // written as references.
  const rows = trees.replaced.map(({ name, character, runs, reading }) => ({
    name,
    char: character,
    declared: reading,
    doc: documentFromJSON(engine.schema, paragraphDocument(runs)),
  }));

  // Each input tree first reads as declared, so the writer is held only to the paragraph it is
  // given.
  const inputs = rows.flatMap(({ name, doc, declared }) => {
    const reading = readingOf(doc);
    return Bun.deepEquals(reading, declared, true) ? [] : [{ name, reading }];
  });
  expect(inputs, "the input trees that are not their declared paragraphs").toEqual([]);

  // The mark may be lost: beside such a character as it is, a run may open or close for neither
  // reader, or for one alone.
  const changed = rows.flatMap(({ name, char, doc }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written));
    const text = typeof reading === "string" ? "" : reading.text;
    const held = {
      reference: holdsReplacedReference(written),
      character: [...text].filter((one) => one === char).length,
      replacement: text.includes("\uFFFD"),
    };
    return Bun.deepEquals(held, { reference: false, character: 1, replacement: false }, true)
      ? []
      : [{ name, written, reading, held }];
  });
  expect(
    changed,
    "the headless writings that hold a reference a reader decodes as U+FFFD, or that the engine reads without the character once or with U+FFFD"
  ).toEqual([]);
});

test("touching underscore marks keep both marks", () => {
  // The paragraphs of the shared trees' `touching` set, each built as the document: words under
  // strong or emphasis held with the marker `_` or `*`, `Zed` under a first mark directly
  // followed by `More` under a second, two marks of one kind and one marker being one mark over
  // `ZedMore`; `b` alone under a mark held with `_`, between the letters `a` and `c`; and a mark
  // held with `_` whose run cannot open or close where it stands, beside a literal `*` or a mark
  // whose marker is `*`. The writer writes each mark with the marker it holds, and with `*` where
  // a run of `_` could not open or close where it stands, save beside a mark of its own kind whose
  // marker is `*`.
  const rows = trees.touching.map(({ name, runs, reading }) => ({
    name,
    declared: reading,
    doc: documentFromJSON(engine.schema, paragraphDocument(runs)),
  }));

  const inputs = rows.flatMap(({ name, doc, declared }) => {
    const reading = readingOf(doc);
    return Bun.deepEquals(reading, declared, true) ? [] : [{ name, reading }];
  });
  expect(inputs, "the input trees that are not their declared paragraphs").toEqual([]);

  const misread = rows.flatMap(({ name, doc, declared }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written));
    return Bun.deepEquals(reading, declared, true) ? [] : [{ name, written, reading }];
  });
  expect(misread, "the headless writings the engine reads otherwise than their rows").toEqual([]);
});
