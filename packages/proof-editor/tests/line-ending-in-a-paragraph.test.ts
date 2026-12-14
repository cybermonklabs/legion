/**
 * A CR LF or a lone CR is a line ending, as a line feed is, and each reader of the engine reads a
 * text holding one as it reads the text's line-feed form, wherever the line ending stands. The
 * paragraph below reads with one space between its code span and its link, no carriage return in
 * any text, and the link placed at its bytes in the text as stored, where the CR LF counts as the
 * two characters it is; a code span keeps its line ending as a line feed (the writer writes it
 * back as one, src/code-span-lines.ts). `POSITIONS` holds each place a line ending can stand in,
 * each read in both spellings, written, and read back. The readers are the headless engine's
 * parse into a document (`parseMarkdown`) and its syntax tree (`parseSyntax`), both under their
 * default policies, and the live editor's own load of Markdown (`setMarkdown`), which answers no
 * source range. The Go server's reading of the same texts through the engine is
 * `TestACRLFOrALoneCRInsideAParagraphReadsAsALineFeedDoes` and
 * `TestEveryPositionReadsACRLFOrALoneCRAsItsLineFeedForm` (packages/envoy/internal/dispatch/pmdoc).
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const LINK = "[a link](https://evil.example/x)";

/** A code span a line ending breaks, written with a line feed. */
const CODE_SPAN_LF = "ses `ev\nil` x";

const ENDINGS = [
  {
    name: "a CR LF",
    markdown: "ses_`evil`\r\n[a link](https://evil.example/x)",
    inCodeSpan: "ses `ev\r\nil` x",
    codeSpan: "`ev\r\nil`",
  },
  {
    name: "a lone CR",
    markdown: "ses_`evil`\r[a link](https://evil.example/x)",
    inCodeSpan: "ses `ev\ril` x",
    codeSpan: "`ev\ril`",
  },
] as const;

/** A run of a paragraph: its text and the names of its marks, a link's with its address. */
interface Run {
  readonly text: string | undefined;
  readonly marks: readonly string[];
}

/** The runs of the paragraph each reader reads: its text, then the code span, one space and the
 *  link. */
const PARAGRAPH_RUNS: readonly Run[] = [
  { text: "ses_", marks: [] },
  { text: "evil", marks: ["inlineCode"] },
  { text: " ", marks: [] },
  { text: "a link", marks: ["link https://evil.example/x"] },
];

/** The runs of the paragraph `CODE_SPAN_LF` reads as, its code span keeping the line feed. */
const CODE_SPAN_RUNS: readonly Run[] = [
  { text: "ses ", marks: [] },
  { text: "ev\nil", marks: ["inlineCode"] },
  { text: " x", marks: [] },
];

/** The runs of `doc`'s one block, which must be a paragraph. */
function paragraphRuns(doc: ProseMirrorNode): readonly Run[] {
  expect(doc.childCount).toBe(1);
  const paragraph = doc.child(0);
  expect(paragraph.type.name).toBe("paragraph");
  const runs: Run[] = [];
  paragraph.forEach((node) => {
    runs.push({
      text: node.text,
      marks: node.marks.map((mark) =>
        mark.type.name === "link" ? `link ${mark.attrs.href}` : mark.type.name
      ),
    });
  });
  return runs;
}

/** A syntax node as this file reads one. */
interface SyntaxNode {
  readonly type: string;
  readonly value?: string;
  readonly url?: string;
  readonly position?: { readonly start: { offset?: number }; readonly end: { offset?: number } };
  readonly children?: readonly SyntaxNode[];
}

/** Every `value` of `node` and its descendants. */
function valuesOf(node: SyntaxNode): string[] {
  return [
    ...(node.value === undefined ? [] : [node.value]),
    ...(node.children ?? []).flatMap(valuesOf),
  ];
}

/** Holds `doc` to one paragraph of `want` with no carriage return in its text; a failure names
 *  the runs read, escaped, since a terminal draws a carriage return as no character. */
function expectTheParagraph(doc: ProseMirrorNode, want: readonly Run[]): void {
  const runs = paragraphRuns(doc);
  expect(runs, `the paragraph reads as ${JSON.stringify(runs)}`).toEqual(want);
  expect(doc.textContent).not.toContain("\r");
}

for (const { name, markdown, inCodeSpan, codeSpan } of ENDINGS) {
  test(`the headless parse reads ${name} inside a paragraph as one space`, async () => {
    const engine = await createHeadlessProof();
    expectTheParagraph(engine.parseMarkdown(markdown), PARAGRAPH_RUNS);
  });

  test(`the headless syntax tree reads ${name} inside a paragraph as one space and places the link at its stored bytes`, async () => {
    const engine = await createHeadlessProof();
    const root = engine.parseSyntax(markdown) as SyntaxNode;
    expect(root.children?.map(({ type }) => type)).toEqual(["paragraph"]);
    const children = root.children?.[0]?.children ?? [];
    const read = children.map(({ type, value, url }) => [type, value ?? url]);
    expect(read, `the paragraph reads as ${JSON.stringify(read)}`).toEqual([
      ["text", "ses_"],
      ["inlineCode", "evil"],
      ["text", " "],
      ["link", "https://evil.example/x"],
    ]);
    const link = children[3];
    expect(link?.children?.map(({ type, value }) => [type, value])).toEqual([["text", "a link"]]);
    expect(valuesOf(root).filter((value) => value.includes("\r"))).toEqual([]);
    expect(markdown.slice(link?.position?.start.offset, link?.position?.end.offset)).toBe(LINK);
  });

  test(`the live editor's load reads ${name} inside a paragraph as one space`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(markdown);
        expectTheParagraph(view.state.doc, PARAGRAPH_RUNS);
      },
      { blockSchema: serverBlockSchema }
    );
  });

  test(`the headless parse reads ${name} inside a code span as its line-feed form`, async () => {
    const engine = await createHeadlessProof();
    expectTheParagraph(engine.parseMarkdown(CODE_SPAN_LF), CODE_SPAN_RUNS);
    expectTheParagraph(engine.parseMarkdown(inCodeSpan), CODE_SPAN_RUNS);
  });

  test(`the headless syntax tree reads ${name} inside a code span as its line-feed form and places the span at its stored bytes`, async () => {
    const engine = await createHeadlessProof();
    const expected = [
      ["text", "ses "],
      ["inlineCode", "ev\nil"],
      ["text", " x"],
    ];
    const lineFeedRoot = engine.parseSyntax(CODE_SPAN_LF) as SyntaxNode;
    expect(lineFeedRoot.children?.[0]?.children?.map(({ type, value }) => [type, value])).toEqual(
      expected
    );
    const root = engine.parseSyntax(inCodeSpan) as SyntaxNode;
    expect(root.children?.map(({ type }) => type)).toEqual(["paragraph"]);
    const children = root.children?.[0]?.children ?? [];
    const read = children.map(({ type, value }) => [type, value]);
    expect(read, `the paragraph reads as ${JSON.stringify(read)}`).toEqual(expected);
    expect(valuesOf(root).filter((value) => value.includes("\r"))).toEqual([]);
    const span = children[1];
    expect(inCodeSpan.slice(span?.position?.start.offset, span?.position?.end.offset)).toBe(
      codeSpan
    );
  });

  test(`the live editor's load reads ${name} inside a code span as its line-feed form`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(CODE_SPAN_LF);
        expectTheParagraph(view.state.doc, CODE_SPAN_RUNS);
        handle.setMarkdown(inCodeSpan);
        expectTheParagraph(view.state.doc, CODE_SPAN_RUNS);
      },
      { blockSchema: serverBlockSchema }
    );
  });
}

/** Each position a line ending stands in, written with `{E}` where it stands. */
const POSITIONS: readonly (readonly [position: string, form: string])[] = [
  ["a paragraph", "ses_`evil`{E}[a link](https://evil.example/x)"],
  ["a heading", "a{E}b{E}==="],
  ["a mark", "*a{E}b*"],
  ["a link's words", "see [a{E}link](https://evil.example/x)"],
  ["a code span", "ses `ev{E}il` x"],
  ["a fenced code block", "```{E}a{E}b{E}```{E}"],
  ["an indented code block", "    a{E}    b{E}"],
  ["inline raw HTML", "a <b{E}c>d</b> e"],
  ["a picture's words", "![a{E}b](u)"],
  ["a link's title", '[a](u "t{E}u")'],
  ["a picture's title", '![a](u "t{E}u")'],
];

const LINE_ENDINGS = [
  ["a CR LF", "\r\n"],
  ["a lone CR", "\r"],
] as const;

/** `value` as JSON without what a reading of one text in two spellings may tell apart: each
 *  block's id, which a parse mints afresh, and each place and syntax fact, which count the text as
 *  given. */
function withoutIdsOrPlaces(value: unknown): string {
  return JSON.stringify(value, (key, item) =>
    key === "blockId" || key === "position" || key === "data" ? undefined : item
  );
}

for (const [position, form] of POSITIONS) {
  const lineFeedForm = form.replaceAll("{E}", "\n");
  for (const [ending, characters] of LINE_ENDINGS) {
    const source = form.replaceAll("{E}", characters);

    test(`the headless parse and its syntax tree read ${ending} in ${position} as its line-feed form, which writes and reads back the same`, async () => {
      const engine = await createHeadlessProof();
      const doc = engine.parseMarkdown(source);
      const lineFeedDoc = engine.parseMarkdown(lineFeedForm);
      const read = withoutIdsOrPlaces(doc.toJSON());
      expect(read, `${JSON.stringify(source)} reads as ${read}`).toBe(
        withoutIdsOrPlaces(lineFeedDoc.toJSON())
      );
      expect(read).not.toContain("\\r");
      const syntax = withoutIdsOrPlaces(engine.parseSyntax(source));
      expect(syntax, `${JSON.stringify(source)} reads as ${syntax}`).toBe(
        withoutIdsOrPlaces(engine.parseSyntax(lineFeedForm))
      );
      expect(syntax).not.toContain("\\r");
      const written = engine.serializeMarkdown(doc);
      expect(written).toBe(engine.serializeMarkdown(lineFeedDoc));
      expect(withoutIdsOrPlaces(engine.parseMarkdown(written).toJSON())).toBe(read);
    });
  }
}

test("the live editor's load reads a CR LF and a lone CR in each position as its line-feed form", async () => {
  const otherwise: string[] = [];
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      for (const [position, form] of POSITIONS) {
        handle.setMarkdown(form.replaceAll("{E}", "\n"));
        const lineFeedReading = withoutIdsOrPlaces(view.state.doc.toJSON());
        for (const [ending, characters] of LINE_ENDINGS) {
          const source = form.replaceAll("{E}", characters);
          handle.setMarkdown(source);
          const read = withoutIdsOrPlaces(view.state.doc.toJSON());
          if (read !== lineFeedReading || read.includes("\\r")) {
            otherwise.push(`${ending} in ${position}: ${JSON.stringify(source)} reads as ${read}`);
          }
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
  expect(otherwise).toEqual([]);
});
