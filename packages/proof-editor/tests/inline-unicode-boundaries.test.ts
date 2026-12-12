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
 * editor's, with Go's reader too. The same row holds the writer to writing literal text that
 * spells the references to both halves of a surrogate pair, `&#xD834;&#xDD1E;` in a code span, as
 * it is: the writer joins a pair one half of which it wrote as a reference into the whole
 * character, and must leave that text, which reads as those sixteen characters, alone.
 *
 * That row, `touching underscore marks keep both marks` and `astral symbol run edges keep their
 * marks` take their paragraphs from `tests/fixtures/inline-writer-trees.json`, each the tree the
 * editor holds and the reading both readers must give back; the browser rows of
 * `packages/dispatch/e2e/inline-writer-boundaries.e2e.ts` read every set of it too, and Go's
 * `TestRenderWritesNoReplacementReference` its `replaced` set. The inventory's row reads its
 * `unicode` set, a tab under strong before an emphasis nested in the strong. The row of characters
 * that decode as U+FFFD reads its `replaced` set and its `literal` set: inline code holding
 * `&#xD834;&#xDD1E;` with no mark, right after a strong, between two strong or two emphasis runs,
 * or inside a strong. A paragraph a row marks `"block": "list_item"` stands in a bullet list's one
 * list item, and one it marks `"block": "blockquote"` in a quote.
 *
 * `touching and nested marks keep their marks at any junction` reads
 * `tests/fixtures/inline-touching-edges.json`: two marks of strong, emphasis held with `*` or `_`,
 * and strikethrough, of two kinds, touching or one nested in the other, with an edge character
 * (none, `!`, U+00A0, a tab, U+1F600 or U+3000) at the start or end of the second mark's words; and
 * a mark whose only text is `*`, `_`, `~`, `**`, a backslash or a backtick, touching another mark,
 * alone between letters, or in a list item; and marks that differ only in their stored marker,
 * with a space or a tab in a mark that also holds words, each in a paragraph, a quote and a list
 * item; and chains of three and four touching strong and emphasis marks held with `*` or `_`; a
 * literal backslash before a letter at a junction or right before a run; a symbol outside the
 * Basic Multilingual Plane, a flag or a ZWJ sequence alone between two runs; a strong or emphasis
 * nested at the edge of another, whose only character stands beside a joined run; a byte-order
 * mark at a junction; and five touching marks whose first strong closes after a literal tilde
 * before U+0085, held by its `readsBack` to its reading without the emphasis that opens on
 * U+0085. Where two runs of `*` touch, the readers join them, and the writer must write the
 * characters beside the joined run so that it closes the first mark and opens the second for both
 * readers. Milkdown's writer moves a U+0020 at a mark's edge out of the mark, so a row whose mark
 * holds one there reads back with the space outside it.
 *
 * `marks whose run cannot open or close beside U+000B or U+0085 are written as no mark` holds the
 * writer to the rule of `src/undelimitable-marks.ts`: neither character can be written as a
 * reference, so a strong, emphasis or strikethrough whose run would stand where a reader cannot
 * open or close it beside one is written as no mark, its text kept and every other mark kept. Its
 * rows are five generated trees that hold such a mark, the same trees Go's
 * `TestAMarkWhoseRunCannotOpenOrCloseBesideU000BOrU0085IsWrittenAsNoMark`
 * (`pmdoc/render_readback_test.go`) holds Go's writer to; one row for each of the rule's four
 * conditions (the words start or end with the character, or U+0085 stands right before words that
 * start, or right after words that end, with whitespace or punctuation) and each of the two
 * characters it applies to, and a control for each condition where the mark is kept; and nine
 * more generated trees in which the browser writers write a run otherwise than Go's writer: two
 * touching marks of one type with two markers, a mark the writer must open outside a link or
 * outside another mark so that no junction of its runs stands beside the character, a run of `*`
 * closing after an escaped `_` or opening before a strikethrough's `~~` right beside U+0085, and
 * marks that go where the runs the writer writes beside U+0085 fail.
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

/** A run of a paragraph of `tests/fixtures/inline-writer-trees.json` or
 *  `tests/fixtures/inline-touching-edges.json`: its text, and its marks, each by its schema type
 *  and, for strong and emphasis, the marker it is held with, and, for a link, its address. */
interface TreeRun {
  readonly text: string;
  readonly marks: readonly {
    readonly type: string;
    readonly marker?: string;
    readonly href?: string;
  }[];
}

/** The block a fixture's paragraph stands in where it is not the document's own: a bullet list's
 *  one list item, or a quote. */
type Block = "list_item" | "blockquote";

/** The nodes around a `Block`'s paragraph, outermost first. */
const BLOCK_PATH: Readonly<Record<Block, readonly string[]>> = {
  list_item: ["bullet_list", "list_item"],
  blockquote: ["blockquote"],
};

/** A paragraph of `tests/fixtures/inline-writer-trees.json` or
 *  `tests/fixtures/inline-touching-edges.json`: its name, the block it stands in where that is not
 *  the document, its runs as the editor holds them, in order, and the reading both readers must
 *  give back. `readsBack`, where present, is the reading every writer's Markdown gives back
 *  instead: that reading less marks whose delimiter run stands right beside U+000B or U+0085. */
interface WriterTree {
  readonly name: string;
  readonly block?: Block;
  readonly runs: readonly TreeRun[];
  readonly reading: Reading;
  readonly readsBack?: Reading;
}

/** The shared trees this file reads: the paragraphs of `characters that decode as U+FFFD are
 *  written raw`, each with the character it must hold once (`replaced`), and those that hold
 *  `&#xD834;&#xDD1E;` as literal text (`literal`), of `touching underscore marks keep both marks`,
 *  of `astral symbol run edges keep their marks`, and of the inventory's row. */
const trees: {
  readonly replaced: readonly (WriterTree & { readonly character: string })[];
  readonly literal: readonly WriterTree[];
  readonly touching: readonly WriterTree[];
  readonly astral: readonly WriterTree[];
  readonly unicode: readonly WriterTree[];
} = JSON.parse(
  readFileSync(new URL("./fixtures/inline-writer-trees.json", import.meta.url), "utf8")
);

/** The paragraphs of `touching and nested marks keep their marks at any junction`. */
const touchingEdges: readonly WriterTree[] = JSON.parse(
  readFileSync(new URL("./fixtures/inline-touching-edges.json", import.meta.url), "utf8")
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

/** `runs` as a document of one paragraph, standing in `block` where one is given: each run a text
 *  node under its marks, a strong or emphasis mark held with its marker, a link with its
 *  address. */
function paragraphDocument(runs: readonly TreeRun[], block?: Block): DocumentJSON {
  const content = runs.map(
    ({ text, marks }): DocumentJSON =>
      marks.length === 0
        ? { type: "text", text }
        : {
            type: "text",
            text,
            marks: marks.map(({ type, marker, href }) => {
              if (marker !== undefined) return { type, attrs: { marker } };
              return href === undefined ? { type } : { type, attrs: { href } };
            }),
          }
  );
  const wrapped = (block === undefined ? [] : BLOCK_PATH[block]).reduceRight(
    (inner: DocumentJSON, type): DocumentJSON => ({ type, content: [inner] }),
    { type: "paragraph", content }
  );
  return { type: "doc", content: [wrapped] };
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

/** The paragraph `doc` holds as its one block, or as the one paragraph of `block` where one is
 *  given; undefined where it holds anything else. */
function paragraphIn(doc: ProseMirrorNode, block?: Block): ProseMirrorNode | undefined {
  const path = [...(block === undefined ? [] : BLOCK_PATH[block]), "paragraph"];
  let node: ProseMirrorNode | null = doc;
  for (const type of path) {
    node = node?.childCount === 1 ? node.firstChild : null;
    if (node?.type.name !== type) return undefined;
  }
  return node ?? undefined;
}

/** `doc`'s reading where it is one paragraph, or `block`'s paragraph where one is given, else what
 *  it holds instead. A hard break reads as one line feed, and the marks are ordered by start and
 *  then by name. */
function readingOf(doc: ProseMirrorNode, block?: Block): Reading | string {
  const paragraph = paragraphIn(doc, block);
  if (paragraph === undefined) {
    return `${doc.childCount} blocks: ${doc.content.content.map((child) => child.type.name)}`;
  }
  let text = "";
  const marks: [string, number, number][] = [];
  paragraph.forEach((child) => {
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
  marks.sort(byStartThenName);
  return { text, marks };
}

/** The order of a reading's marks: by start, then by name. */
function byStartThenName(
  [one, from]: readonly [string, number, number],
  [other, start]: readonly [string, number, number]
): number {
  return from - start || one.localeCompare(other);
}

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

/** The marks Milkdown's writer moves the spaces at the edges of out of them, before it writes the
 *  mark as a delimiter run. */
const DELIMITED: readonly string[] = ["strong", "emphasis", "strike_through"];

/** `runs` with the ASCII spaces at the edges of each run under strong, emphasis or strikethrough
 *  standing outside its marks, as Milkdown's writer moves a mark's edge spaces out of it: a
 *  paragraph whose mark holds such a space reads back with the space outside the mark. */
function spacesOutsideMarks(runs: readonly TreeRun[]): TreeRun[] {
  return runs.flatMap((run): TreeRun[] => {
    if (!run.marks.some(({ type }) => DELIMITED.includes(type))) return [run];
    const [, lead = "", words = "", trail = ""] = /^( *)(.*?)( *)$/su.exec(run.text) ?? [];
    return [
      ...(lead ? [{ text: lead, marks: [] }] : []),
      ...(words ? [{ text: words, marks: run.marks }] : []),
      ...(trail ? [{ text: trail, marks: [] }] : []),
    ];
  });
}

/** Holds each of `rows`, the paragraphs of `set`, each built as its tree, to its reading: the tree
 *  itself first, or the tree with the spaces at its marks' edges outside them
 *  (`spacesOutsideMarks`), so the writer is held only to the paragraph it is given, then the
 *  engine's reading of the headless writer's Markdown to `readsBack`, or else `reading`. Each
 *  failure names its row, with the writing and the reading. */
function expectRowsReadBack(rows: readonly WriterTree[], set: string): void {
  const built = rows.map(({ name, block, runs, reading, readsBack }) => ({
    name,
    block,
    runs,
    declared: reading,
    readBack: readsBack ?? reading,
    doc: documentFromJSON(engine.schema, paragraphDocument(runs, block)),
  }));

  const inputs = built.flatMap(({ name, block, runs, doc, declared }) => {
    const reading = readingOf(doc, block);
    if (Bun.deepEquals(reading, declared, true)) return [];
    const moved = readingOf(
      documentFromJSON(engine.schema, paragraphDocument(spacesOutsideMarks(runs), block)),
      block
    );
    return Bun.deepEquals(moved, declared, true) ? [] : [{ name, reading }];
  });
  expect(inputs, `the input trees of ${set} that are not their declared paragraphs`).toEqual([]);

  const misread = built.flatMap(({ name, block, doc, readBack }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written), block);
    return Bun.deepEquals(reading, readBack, true) ? [] : [{ name, written, reading }];
  });
  expect(
    misread,
    `the headless writings of ${set} the engine reads otherwise than their rows`
  ).toEqual([]);
}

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

  // The shared trees' `unicode` set: plain `Zed`, then strong over a tab and `Mid`, with emphasis
  // over `Mid` alone: the strong's opening run stands before the tab, which is written as a
  // reference, and the emphasis's closing run joins the strong's.
  expectRowsReadBack(trees.unicode, "the unicode set");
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
  // The paragraphs of the shared trees' `replaced` set, each built as the document. Twelve hold
  // plain `Alpha`, the mark over U+000B or U+0085 and `text` (leading) or over the mark's word and
  // the character (trailing), and plain `Omega`. Six hold the character right outside a strong run
  // whose words start or end with punctuation, where a letter would be written as a reference:
  // U+000B, U+0085, and U+1FFFE, which the writer meets one half of its surrogate pair at a time.
  // And one holds U+10FFFF right before a run whose words start with a no-break space, where both
  // would be written as references. No Markdown spelling of these nineteen reads as its tree in
  // both readers. Two more hold U+1D11E or U+1F600 alone between two strong runs whose words end
  // and start with `!`, each of which would ask for the character beside it as a reference: the
  // first asks for the high half of its surrogate pair, and the second then for nothing, so the
  // writer meets one half as a reference and joins it with the other into the whole character's.
  const rows = trees.replaced.map(({ name, character, runs, reading }) => ({
    name,
    character,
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
  const changed = rows.flatMap(({ name, character, doc }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written));
    const text = typeof reading === "string" ? "" : reading.text;
    const held = {
      reference: holdsReplacedReference(written),
      character: [...text].filter((one) => one === character).length,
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

  // The paragraphs of the shared trees' `literal` set, each built as the document: inline code
  // holding the sixteen characters `&#xD834;&#xDD1E;`, the references to both halves of U+1D11E,
  // between plain `x ` and ` y` with no mark, right after a strong over `Zed`, between a strong
  // over `Zed` and one over `More`, or inside a strong over `Zed`, the code and `More`; and inline
  // code `A&#xD834;&#xDD1E;b` between an emphasis over `Zed` and one over `More`. The writer joins
  // into one character only a pair it wrote one half of as a reference, so it writes the code as
  // it is, and the engine reads back each tree exactly, the code's text those characters and each
  // mark over its range.
  expectRowsReadBack(trees.literal, "the literal set");
});

test("touching underscore marks keep both marks", () => {
  // The paragraphs of the shared trees' `touching` set, each built as the document: words under
  // strong or emphasis held with the marker `_` or `*`, `Zed` under a first mark directly
  // followed by `More` under a second, two marks of one kind and one marker being one mark over
  // `ZedMore`; `b` alone under a mark held with `_`, between the letters `a` and `c`; a mark held
  // with `_` whose run cannot open or close where it stands, beside a literal `*` or a mark whose
  // marker is `*`; a mark held with `_` over `!More` or U+00A0 and `More` after `Zed` under a mark
  // of the other kind; and two list items holding a mark held with `_` beside a mark held with `*`
  // over delimiter characters and spaces. The writer writes each mark with the marker it holds,
  // and with `*` where a run of `_` could not open or close where it stands, save where a strong
  // or emphasis written with `*` touches it.
  expectRowsReadBack(trees.touching, "the touching set");
});

test("astral symbol run edges keep their marks", () => {
  // The paragraphs of the shared trees' `astral` set, each built as the document: a symbol outside
  // the Basic Multilingual Plane, a flag of two regional indicators or a ZWJ sequence alone under
  // strong, emphasis or strikethrough, or under strong and emphasis after a space or a strong
  // space; and an emphasis over U+1F600 or U+1D11E alone, or over U+1F600 and `Zed`, right after
  // a strong. Goldmark takes U+1F600 and U+1D11E for punctuation and the engine for a letter, so
  // the run of `*` that joins the strong's to the emphasis's is written between two references.
  expectRowsReadBack(trees.astral, "the astral set");
});

test("touching and nested marks keep their marks at any junction", () => {
  // Each tree of `tests/fixtures/inline-touching-edges.json`, built as the document: two marks of
  // different kinds from strong and emphasis held with `*` or `_` and strikethrough, touching in
  // either order or one nested in the other, with an edge character at the start or the end of
  // the second mark's words; and a mark whose only text is a delimiter character, touching another
  // mark, alone between letters, or a list item's only text; and chains of three and four touching
  // marks, backslashes, symbols alone between two runs and nested marks at a junction; and five
  // touching marks whose first strong closes before U+0085, held to its `readsBack`. Where two
  // runs of `*` touch, the readers join them into one, which must close the first mark and open
  // the second.
  expectRowsReadBack(touchingEdges, "the touching and nested marks");
});

/** A run of plain text. */
function plain(text: string): TreeRun {
  return { text, marks: [] };
}

const STRONG_STAR = { type: "strong", marker: "*" };
const STRONG_UNDERSCORE = { type: "strong", marker: "_" };
const EMPHASIS_STAR = { type: "emphasis", marker: "*" };
const EMPHASIS_UNDERSCORE = { type: "emphasis", marker: "_" };
const STRIKETHROUGH = { type: "strike_through" };
const LINK = { type: "link", href: "http://e.x" };

/** A paragraph of `marks whose run cannot open or close beside U+000B or U+0085 are written as no
 *  mark`: its name, the block it stands in where that is not the document, its runs as the editor
 *  holds them, and its marks over its text in code points, touching marks of one type as one mark:
 *  those the rule keeps, and those it drops. */
interface UndelimitableRow {
  readonly name: string;
  readonly block?: Block;
  readonly runs: readonly TreeRun[];
  readonly kept: Reading["marks"];
  readonly dropped: Reading["marks"];
}

const UNDELIMITABLE_ROWS: readonly UndelimitableRow[] = [
  // The generated trees, by their generator names. `!Zed` and U+000B, `Mid` and `*` under strong
  // held with `_`, the second part also under emphasis: the emphasis opens at U+000B (1).
  {
    name: "C end S_>E_ ['U+0021', 'none', 'U+000B', 'U+002A']",
    runs: [
      plain("x"),
      { text: "!Zed", marks: [STRONG_UNDERSCORE] },
      { text: "\u000bMid*", marks: [EMPHASIS_UNDERSCORE, STRONG_UNDERSCORE] },
      plain("y"),
    ],
    kept: [["strong", 1, 10]],
    dropped: [["emphasis", 5, 10]],
  },
  // A ZWJ sequence and `a` under emphasis, then U+00A0, `b` and U+000B under emphasis and strong,
  // then `c` and U+2003 under emphasis: the strong closes at U+000B (2).
  {
    name: "C mid E_>S* ['U+1F469U+200DU+1F4BB', 'U+00A0', 'U+000B', 'U+2003']",
    runs: [
      plain("x"),
      { text: "\u{1f469}\u200d\u{1f4bb}a", marks: [EMPHASIS_UNDERSCORE] },
      { text: "\u00a0b\u000b", marks: [EMPHASIS_UNDERSCORE, STRONG_STAR] },
      { text: "c\u2003", marks: [EMPHASIS_UNDERSCORE] },
      plain("y"),
    ],
    kept: [["emphasis", 1, 10]],
    dropped: [["strong", 5, 8]],
  },
  // The same with `~`, `b` and `7` under the strong and `c` and U+000B at the emphasis's end: the
  // emphasis closes at U+000B (2).
  {
    name: "C mid E_>S* ['U+1F469U+200DU+1F4BB', 'U+007E', 'U+0037', 'U+000B']",
    runs: [
      plain("x"),
      { text: "\u{1f469}\u200d\u{1f4bb}a", marks: [EMPHASIS_UNDERSCORE] },
      { text: "~b7", marks: [EMPHASIS_UNDERSCORE, STRONG_STAR] },
      { text: "c\u000b", marks: [EMPHASIS_UNDERSCORE] },
      plain("y"),
    ],
    kept: [["strong", 5, 8]],
    dropped: [["emphasis", 1, 10]],
  },
  // U+1F600, `Zed` and U+0085 under strong and emphasis, then U+0085, `Mid` and U+2003 under the
  // strong: the emphasis closes at U+0085 (2).
  {
    name: "C start S*>E_ ['U+1F600', 'U+0085', 'U+0085', 'U+2003']",
    runs: [
      plain("x"),
      { text: "\u{1f600}Zed\u0085", marks: [EMPHASIS_UNDERSCORE, STRONG_STAR] },
      { text: "\u0085Mid\u2003", marks: [STRONG_STAR] },
      plain("y"),
    ],
    kept: [["strong", 1, 11]],
    dropped: [["emphasis", 1, 6]],
  },
  // Plain `b`, then strikethrough over `` `Z `` under emphasis held with `*`, two tabs under
  // emphasis held with `_` and strong, U+0085 and `Z\` under strong: the emphasis, one mark over
  // `` `Z `` and the tabs, closes after a tab and right before U+0085 (4).
  {
    name: "F 5378",
    runs: [
      plain("b"),
      { text: "`Z", marks: [EMPHASIS_STAR, STRIKETHROUGH] },
      { text: "\t\t", marks: [EMPHASIS_UNDERSCORE, STRONG_STAR, STRIKETHROUGH] },
      { text: "\u0085", marks: [STRONG_STAR, STRIKETHROUGH] },
      { text: "Z\\", marks: [STRONG_STAR, STRIKETHROUGH] },
    ],
    kept: [
      ["strike_through", 1, 8],
      ["strong", 3, 8],
    ],
    dropped: [["emphasis", 1, 5]],
  },
  // Each condition with each character it applies to: (1) the words start with the character.
  {
    name: "1, U+000B: strong over U+000B and Zed",
    runs: [plain("x"), { text: "\u000bZed", marks: [STRONG_STAR] }, plain("y")],
    kept: [],
    dropped: [["strong", 1, 5]],
  },
  {
    name: "1, U+0085: emphasis over U+0085 and Zed",
    runs: [plain("x"), { text: "\u0085Zed", marks: [EMPHASIS_STAR] }, plain("y")],
    kept: [],
    dropped: [["emphasis", 1, 5]],
  },
  // (2) The words end with the character.
  {
    name: "2, U+000B: strikethrough over Zed and U+000B",
    runs: [plain("x"), { text: "Zed\u000b", marks: [STRIKETHROUGH] }, plain("y")],
    kept: [],
    dropped: [["strike_through", 1, 5]],
  },
  {
    name: "2, U+0085: strong over Zed and U+0085",
    runs: [plain("x"), { text: "Zed\u0085", marks: [STRONG_STAR] }, plain("y")],
    kept: [],
    dropped: [["strong", 1, 5]],
  },
  // (3) U+0085 right before words that start with punctuation, and (4) right after words that end
  // with whitespace.
  {
    name: "3, U+0085: emphasis over !Zed after U+0085",
    runs: [plain("x\u0085"), { text: "!Zed", marks: [EMPHASIS_STAR] }, plain("y")],
    kept: [],
    dropped: [["emphasis", 2, 6]],
  },
  {
    name: "4, U+0085: strikethrough over Zed and U+00A0 before U+0085",
    runs: [plain("x"), { text: "Zed\u00a0", marks: [STRIKETHROUGH] }, plain("\u0085y")],
    kept: [],
    dropped: [["strike_through", 1, 5]],
  },
  // The controls, each mark kept: U+000B right before the opening run (1, 3) or right after the
  // closing run (2, 4) is whitespace to both readers, and U+0085 beside a letter inside the run
  // lets micromark open (3) or close (4) it.
  {
    name: "control 1: strong over !Zed after U+000B",
    runs: [plain("x\u000b"), { text: "!Zed", marks: [STRONG_STAR] }, plain("y")],
    kept: [["strong", 2, 6]],
    dropped: [],
  },
  {
    name: "control 2: strikethrough over Zed! before U+000B",
    runs: [plain("x"), { text: "Zed!", marks: [STRIKETHROUGH] }, plain("\u000by")],
    kept: [["strike_through", 1, 5]],
    dropped: [],
  },
  {
    name: "control 3: emphasis over Zed after U+0085",
    runs: [plain("x\u0085"), { text: "Zed", marks: [EMPHASIS_STAR] }, plain("y")],
    kept: [["emphasis", 2, 5]],
    dropped: [],
  },
  {
    name: "control 4: strong over Zed before U+0085",
    runs: [plain("x"), { text: "Zed", marks: [STRONG_STAR] }, plain("\u0085y")],
    kept: [["strong", 1, 4]],
    dropped: [],
  },
  // Marks no run of which, as the writer writes it, stands where a reader cannot open or close it,
  // each kept, from the generated trees. A strong held with `*` over `Zed` touching a strong held
  // with `_` over U+000B and `Mid`: one strong to the readers, whose junction, written as two runs,
  // would stand beside U+000B, so the writer writes both with one marker.
  {
    name: "A S*|S_ none|U+000B",
    runs: [
      plain("x"),
      { text: "Zed", marks: [STRONG_STAR] },
      { text: "\u000bMid", marks: [STRONG_UNDERSCORE] },
      plain("y"),
    ],
    kept: [["strong", 1, 8]],
    dropped: [],
  },
  // A link over `Zed` and U+3000 under strong held with `*`, then U+0085 and `Mid` under strong held
  // with `_`: the strong stands outside the link, so no run of it stands at U+0085.
  {
    name: "D link-partial S*|S_ U+3000|U+0085",
    runs: [
      plain("x"),
      { text: "Zed\u3000", marks: [LINK, STRONG_STAR] },
      { text: "\u0085Mid", marks: [STRONG_UNDERSCORE] },
      plain("y"),
    ],
    kept: [
      ["link", 1, 5],
      ["strong", 1, 9],
    ],
    dropped: [],
  },
  // Emphasis over `&` and `Zed*`, strong over `Zed*`, U+000B, `Mid` and `!`: the strong stands
  // outside the emphasis, so it is not closed and opened again at U+000B.
  {
    name: "C whole-end S_>E* ['U+0026', 'U+002A', 'U+000B', 'U+0021']",
    runs: [
      plain("x"),
      { text: "&", marks: [EMPHASIS_STAR] },
      { text: "Zed*", marks: [EMPHASIS_STAR, STRONG_UNDERSCORE] },
      { text: "\u000bMid!", marks: [STRONG_UNDERSCORE] },
      plain("y"),
    ],
    kept: [
      ["emphasis", 1, 6],
      ["strong", 2, 11],
    ],
    dropped: [],
  },
  // Strong over `7Zed_` right before U+0085: its closing run of `*` stands after the escaped `_`,
  // after which micromark closes it.
  {
    name: "C whole-start E*>S* ['U+0037', 'U+005F', 'U+0085', 'U+0026']",
    runs: [
      plain("x"),
      { text: "7Zed_", marks: [EMPHASIS_STAR, STRONG_STAR] },
      { text: "\u0085Mid&", marks: [EMPHASIS_STAR] },
      { text: "&Q", marks: [STRONG_STAR] },
      plain("y"),
    ],
    kept: [
      ["emphasis", 1, 11],
      ["strong", 1, 6],
      ["strong", 11, 13],
    ],
    dropped: [],
  },
  // Strong and strikethrough opening right after U+0085 before a backslash: the strong's run of
  // `*` stands outside, before the strikethrough's `~~`, before which micromark opens it, and the
  // `~~` stands between the `*` and the escaped backslash, punctuation on both sides.
  {
    name: "F 84",
    runs: [
      plain("x!"),
      plain("\u3000\u0085"),
      { text: "\\", marks: [STRONG_STAR, STRIKETHROUGH] },
      { text: "\\", marks: [STRONG_STAR] },
      { text: "\u{1f600}b", marks: [EMPHASIS_STAR, STRONG_STAR] },
    ],
    kept: [
      ["strike_through", 4, 5],
      ["strong", 4, 8],
      ["emphasis", 6, 8],
    ],
    dropped: [],
  },
  // In a list item, strong over `q_` right before U+0085: its closing run stands after the escaped
  // `_`.
  {
    name: "F 2709",
    block: "list_item",
    runs: [plain("x!"), { text: "q_", marks: [STRONG_STAR] }, plain("\u0085\\"), plain("!y")],
    kept: [["strong", 2, 4]],
    dropped: [],
  },
  // Marks that go where the runs the writer would write fail, from the generated trees. In a
  // quote, emphasis and strong held with `_` over U+FEFF, U+000B and `a` right after U+0085, a
  // byte-order mark being whitespace to micromark: both go, and the strikethroughs stay.
  {
    name: "F 4940",
    block: "blockquote",
    runs: [
      { text: "\u00a0b", marks: [STRIKETHROUGH] },
      plain("7\u0085"),
      { text: "\ufeff\u000ba", marks: [EMPHASIS_UNDERSCORE, STRONG_UNDERSCORE] },
      { text: "Z", marks: [STRONG_UNDERSCORE] },
      { text: "\t", marks: [STRIKETHROUGH] },
      plain("?"),
    ],
    kept: [
      ["strike_through", 0, 2],
      ["strike_through", 8, 9],
    ],
    dropped: [
      ["emphasis", 4, 7],
      ["strong", 4, 8],
    ],
  },
  // In a quote, emphasis and strong over U+00A0 right before U+0085, a strikethrough opening at
  // U+0085, and emphasis over a backslash right after it: all go; the strong over U+FEFF and `a`
  // stays.
  {
    name: "F 5354",
    block: "blockquote",
    runs: [
      { text: "\u00a0", marks: [EMPHASIS_STAR, STRONG_UNDERSCORE] },
      { text: "\u0085", marks: [STRIKETHROUGH] },
      { text: "\\", marks: [EMPHASIS_STAR, STRIKETHROUGH] },
      { text: "\ufeffa", marks: [EMPHASIS_STAR, STRONG_STAR, STRIKETHROUGH] },
    ],
    kept: [["strong", 3, 5]],
    dropped: [
      ["emphasis", 0, 1],
      ["strong", 0, 1],
      ["strike_through", 1, 5],
      ["emphasis", 2, 5],
    ],
  },
  // A strikethrough over `a` and U+0085 goes; the emphasis held with `_` over `qb*` and with `*`
  // over `&c`, one emphasis to the readers, right after U+0085, stays, written with one marker.
  {
    name: "B ['D', 'E_', 'E*'] ['U+0085', 'U+0071', 'U+002A', 'U+0026']",
    runs: [
      plain("x"),
      { text: "a\u0085", marks: [STRIKETHROUGH] },
      { text: "qb*", marks: [EMPHASIS_UNDERSCORE] },
      { text: "&c", marks: [EMPHASIS_STAR] },
      plain("y"),
    ],
    kept: [["emphasis", 3, 8]],
    dropped: [["strike_through", 1, 3]],
  },
];

test("marks whose run cannot open or close beside U+000B or U+0085 are written as no mark", () => {
  // Each row built as the document. Its tree first reads as its text with every mark, kept and
  // dropped, so the writer is held only to the paragraph it is given; then the engine must read
  // the headless writer's Markdown as the text exactly, with each mark the rule keeps at its type
  // and range and no mark it drops.
  const rows = UNDELIMITABLE_ROWS.map(({ name, block, runs, kept, dropped }) => {
    const text = runs.map((run) => run.text).join("");
    return {
      name,
      block,
      doc: documentFromJSON(engine.schema, paragraphDocument(runs, block)),
      tree: { text, marks: [...kept, ...dropped].sort(byStartThenName) },
      kept: { text, marks: kept },
    };
  });

  const inputs = rows.flatMap(({ name, block, doc, tree }) => {
    const reading = readingOf(doc, block);
    return Bun.deepEquals(reading, tree, true) ? [] : [{ name, reading }];
  });
  expect(inputs, "the input trees that are not their rows' text and marks").toEqual([]);

  const misread = rows.flatMap(({ name, block, doc, kept }) => {
    const written = engine.serializeMarkdown(doc);
    const reading = readingOf(engine.parseMarkdown(written), block);
    return Bun.deepEquals(reading, kept, true) ? [] : [{ name, written, reading }];
  });
  expect(
    misread,
    "the headless writings the engine reads otherwise than their text with the marks the rule keeps"
  ).toEqual([]);
});
