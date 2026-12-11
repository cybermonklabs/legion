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
 * A run whose words start or end with U+000B or U+0085 is the other case: both readers decode a
 * numeric reference to either as U+FFFD, so the writer writes the character itself, and the text
 * survives where the mark cannot. The row `characters that decode as U+FFFD are written raw`
 * holds this writer to that, and the browser row of the same name reads its Markdown, and the
 * live editor's, with Go's reader too.
 */

import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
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

/** Each code point of `text` as its hexadecimal numeric character reference, and each line feed,
 *  a hard break, as a backslash before a line feed. */
function references(text: string): string {
  return [...text]
    .map((char) =>
      char === "\n" ? "\\\n" : `&#x${char.codePointAt(0)?.toString(16).toUpperCase()};`
    )
    .join("");
}

/** The inventory the plan prescribes: every mark, character, edge and context, in that order. */
function prescribed(): Fixture[] {
  const out: Fixture[] = [];
  for (const mark of Object.keys(MARKS) as MarkName[]) {
    const { mark: schemaMark, leftWord, delimiter } = MARKS[mark];
    for (const point of CHARACTERS) {
      const space = String.fromCodePoint(point);
      const character = `U+${point.toString(16).toUpperCase().padStart(4, "0")}`;
      for (const edge of Object.keys(MARKED) as Edge[]) {
        for (const context of Object.keys(CONTEXTS) as Context[]) {
          const marked = MARKED[edge](space, leftWord);
          const [before, after] = CONTEXTS[context];
          const content: DocumentJSON[] = [
            ...plainNodes(before),
            { type: "text", text: marked, marks: [schemaMark] },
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
            text: before + marked + after,
            range: [start, start + [...marked].length],
            seed:
              references(before) + delimiter + references(marked) + delimiter + references(after),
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
  expect(fixtures, "the inventory the plan prescribes").toEqual(prescribed());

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

/** The characters whose numeric character reference both readers decode as U+FFFD
 *  (micromark-util-decode-numeric-character-reference, and Go's reader alike): a vertical tab and
 *  the next-line control. */
const REPLACED = [0xb, 0x85];

test("characters that decode as U+FFFD are written raw", () => {
  // Plain `Alpha`, the mark over the character and `text` (leading) or over the mark's word and
  // the character (trailing), and plain `Omega`, built as the document: no Markdown spelling of
  // such a run reads as this tree in both readers.
  const rows = (Object.keys(MARKS) as MarkName[]).flatMap((mark) =>
    REPLACED.flatMap((point) =>
      (["leading", "trailing"] as const).map((edge) => {
        const char = String.fromCodePoint(point);
        const marked = MARKED[edge](char, MARKS[mark].leftWord);
        const content: DocumentJSON[] = [
          { type: "text", text: "Alpha" },
          { type: "text", text: marked, marks: [MARKS[mark].mark] },
          { type: "text", text: "Omega" },
        ];
        return {
          name: `${mark} U+${point.toString(16).toUpperCase().padStart(4, "0")} ${edge}`,
          char,
          point,
          doc: documentFromJSON(engine.schema, {
            type: "doc",
            content: [{ type: "paragraph", content }],
          }),
          declared: {
            text: `Alpha${marked}Omega`,
            marks: [[MARKS[mark].mark.type, 5, 5 + [...marked].length]],
          } satisfies Reading,
        };
      })
    )
  );

  // Each input tree first reads as declared, so the writer is held only to the paragraph it is
  // given.
  const inputs = rows.flatMap(({ name, doc, declared }) => {
    const reading = readingOf(doc);
    return Bun.deepEquals(reading, declared, true) ? [] : [{ name, reading }];
  });
  expect(inputs, "the input trees that are not their declared paragraphs").toEqual([]);

  // The mark may be lost: no run beside such a character opens or closes for both readers.
  const changed = rows.flatMap(({ name, char, point, doc }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written));
    const text = typeof reading === "string" ? "" : reading.text;
    const held = {
      reference: new RegExp(`&#(?:x0*${point.toString(16)}|0*${point});`, "i").test(written),
      character: [...text].filter((one) => one === char).length,
      replacement: text.includes("\uFFFD"),
    };
    return Bun.deepEquals(held, { reference: false, character: 1, replacement: false }, true)
      ? []
      : [{ name, written, reading, held }];
  });
  expect(
    changed,
    "the headless writings that spell the character as a reference, or that the engine reads without it once or with U+FFFD"
  ).toEqual([]);
});

test("touching underscore marks keep both marks", () => {
  // Words under strong or emphasis held with the marker `_` or `*`, built as the document: `Zed`
  // under a first mark directly followed by `More` under a second, two marks of one kind and one
  // marker being one mark over `ZedMore`; and `b` alone under a mark held with `_`, between the
  // letters `a` and `c`. The writer writes each mark with the marker it holds, and with `*` where a
  // run of `_` could not open or close where it stands.
  type Kind = "strong" | "emphasis";
  const marked = (text: string, type: Kind, marker: string): DocumentJSON => ({
    type: "text",
    text,
    marks: [{ type, attrs: { marker } }],
  });
  const touching: [Kind, string, Kind, string][] = [
    ["strong", "_", "emphasis", "_"],
    ["emphasis", "_", "strong", "_"],
    ["strong", "_", "strong", "_"],
    ["emphasis", "_", "emphasis", "_"],
    ["strong", "_", "strong", "*"],
    ["strong", "*", "strong", "_"],
    ["emphasis", "_", "emphasis", "*"],
    ["emphasis", "*", "emphasis", "_"],
  ];
  const rows = [
    ...touching.map(([first, firstMarker, second, secondMarker]) => ({
      name: `${first} ${firstMarker} then ${second} ${secondMarker}`,
      content: [marked("Zed", first, firstMarker), marked("More", second, secondMarker)],
      declared: {
        text: "ZedMore",
        marks:
          first === second
            ? [[first, 0, 7]]
            : [
                [first, 0, 3],
                [second, 3, 7],
              ],
      } satisfies Reading,
    })),
    ...(["strong", "emphasis"] as const).map((kind) => ({
      name: `${kind} _ alone`,
      content: [{ type: "text", text: "a" }, marked("b", kind, "_"), { type: "text", text: "c" }],
      declared: { text: "abc", marks: [[kind, 1, 2]] } satisfies Reading,
    })),
  ].map(({ name, content, declared }) => ({
    name,
    declared,
    doc: documentFromJSON(engine.schema, {
      type: "doc",
      content: [{ type: "paragraph", content }],
    }),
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
