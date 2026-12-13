/**
 * A hard break right before inline HTML, as both of this package's writers write it
 * (`src/hard-break-before-html.ts`): a backslash, a line ending, then the HTML, four spaces in
 * where either reader would open a block of HTML of types 1 to 6 at the start of the line, as the
 * Go renderer writes it. After text that ends in a backslash, the break is two spaces and a line
 * ending, as the Go renderer writes it, before HTML and before plain text.
 *
 * The trees: a paragraph of the text `x`, a hard break and inline HTML, at the top level, in a
 * bullet list item and in a quote, and of the text `x\`, a hard break and inline HTML or the text
 * `y`, at the top level. With `<i>a</i>` (a complete tag, type 7) or `y` the tree is what the
 * headless engine reads the text, its break and `<i>a</i>` or `y` on the next line as; with
 * `<!-- c -->` (type 2), `<div>` (type 6), the `meta` tags `<meta>` and, at the top level,
 * `<META>` and `<meta name="a">` (type 7 to the headless engine, type 6 to the Go reader, whose
 * goldmark lists `meta` among its block-level names), and the self-closing raw tags `<script/>`,
 * `<pre/>`, `<style/>`, `<textarea/>` and, at the top level, `<SCRIPT/>` (type 7 to the headless
 * engine, type 1 to the Go reader, whose goldmark takes `/>` after a raw name) it is the tree with
 * `<i>a</i>` with its first HTML node's value replaced and the nodes after it removed. Each writer
 * must write exactly the markdown of its row, the two the same bytes, and the headless engine must
 * read that back as the tree. A bullet list writes back with remark's `*`.
 *
 * Then the paragraph of the text `x`, a hard break and `<meta\ta="b">` or `<div>`, each of them
 * under one mark: emphasis, strong, strikethrough or a link. Only a person's mark command puts a
 * mark on an html node, in the live editor: Go's reader and the headless engine put none there,
 * and every import takes it off (`src/editor/schema/leaf-marks.ts`), so Go's grid holds no such
 * tree. The mark's closing follows the HTML on its line, where goldmark opens no block on
 * `<meta\ta="b">` (its type 7 takes nothing but spaces after the tag), so both writers write it at
 * the line's start, and `<div>`, on which micromark opens a block whatever follows it, four spaces
 * in. Each writer must write exactly the markdown of its row, and the headless engine must read
 * that back as the tree with the marks off its leaves.
 *
 * Then a paragraph of the text `x`, a hard break and, on the line it opens, inline HTML whose
 * second line is a table's delimiter row, after text under emphasis, strong, strikethrough, a link
 * or inline code, after a pipe written as it is or opening the line, inside one of those marks
 * after other text, and inside one of them over `x` and the hard break, at the top level, in a
 * bullet list item and in a quote. Each writer must write exactly the markdown of its row, the
 * delimiter row four columns in where it would make a table of the line above as written, and the
 * headless engine must read that back as the tree with that line's one space and the marks off its
 * leaves; it must read Go's writing of the rows under a mark on text back too. And inline HTML
 * holding a line feed on a line no hard break node opens, after text, after a soft line break and
 * after a line feed in text, which each writer must write as it is.
 *
 * Then a heading of level 1 and one of level 2, each holding the text `x`, a hard break and
 * `<div>`, `<meta\ta="b">` or HTML whose second line is `- y`: remark writes such a heading setext,
 * its lines as a paragraph's, so both writers judge the line the break opens and each later line of
 * the HTML as in a paragraph. Each must write exactly the markdown of its row, and the headless
 * engine must read that and Go's writing back as the tree, the HTML's later line with its one space.
 * Then a heading of level 3 at the top level and in a quote, and a table cell, each holding the
 * text `x`, a hard break and `<div>` or HTML whose second line is `- y`: there neither writer
 * judges the line the break opens or a later line of the HTML, and each must write exactly the
 * markdown of its row, the HTML as it is.
 *
 * Then a heading of level 1, 2 and 3 holding the text `Zed` and then one, two or three hard breaks,
 * which each writer must write as `#`, `##` or `###` and `Zed`, the breaks as nothing, and the
 * headless engine must read back as that heading holding `Zed` alone; and such a heading of hard
 * breaks alone, which each writer must write as the empty heading. And a paragraph of the text
 * `Zed`, a hard break and a space or a tab, at the top level, in a bullet list item and in a
 * quote, which the live editor must write as the headless engine does, the space as `&#x20;` and
 * the tab as `&#x9;`, and the engine must read back as the tree.
 *
 * The last tests hold both writers to Go's writing of every row of the grid Go's test of the rule
 * writes (`TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine`, in
 * packages/envoy/internal/dispatch/pmdoc), or to the writing that test gives for them where they
 * spell the row otherwise than Go (a soft line break, a line feed in text, a later line of the
 * HTML, a delimiter row after HTML four spaces in), the headless engine to reading each writing
 * back as that test gives, and each writer's second writing of a value holding a line feed to its
 * first where that test's golden says so (`fixedPoint`), but in a container where a later line no
 * text keeps in the paragraph (`asHeld`), whose rows hold only each writer's writing.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { toMarkdown } from "mdast-util-to-markdown";
import { ySyncPluginKey } from "y-prosemirror";
import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { markdownWriterOptions } from "../src/markdown-writer-options";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";

/** The phrasing content of a paragraph, as `toMarkdown` takes it. */
type PhrasingContent = Extract<
  Parameters<typeof toMarkdown>[0],
  { type: "paragraph" }
>["children"][number];

/** `node` without fresh block ids, with both spellings of no code language compared as empty. */
function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  if (node.type === "code_block" && attrs.language == null) attrs.language = "";
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

/** The inline nodes of the paragraph `node` holds, at any depth, each as its type and its text or
 *  HTML value. */
function inlines(node: DocumentJSON): string[] {
  if (node.type === "paragraph") {
    return (node.content ?? []).map((child) =>
      [child.type, child.text ?? child.attrs?.value].filter((part) => part !== undefined).join(" ")
    );
  }
  return (node.content ?? []).flatMap(inlines);
}

/** `node` with its paragraph's first inline HTML node holding `value`, and no node after it. */
function withHtml(node: DocumentJSON, value: string): DocumentJSON {
  const content = node.content ?? [];
  const at = content.findIndex((child) => child.type === "html");
  if (at === -1) return { ...node, content: content.map((child) => withHtml(child, value)) };
  const html = content[at];
  return {
    ...node,
    content: [...content.slice(0, at), { ...html, attrs: { ...html.attrs, value } }],
  };
}

/** Where the paragraph stands, and whether its text ends in a backslash: the text before the
 *  break, and the markdown up to the line after it, whose reading with `<i>a</i>` or plain text on
 *  that line is the paragraph's tree. */
const containers = {
  "at the top level": ["x", "x\\\n"],
  "in a bullet list item": ["x", "- x\\\n  "],
  "in a quote": ["x", "> x\\\n> "],
  "after a backslash at the top level": ["x\\", "x\\  \n"],
} as const;

/** Each row: the HTML or plain text after the break, where the paragraph stands, and what both
 *  writers write. */
const rows: readonly (readonly [after: string, where: keyof typeof containers, written: string])[] =
  [
    ["<i>a</i>", "at the top level", "x\\\n<i>a</i>\n"],
    ["<!-- c -->", "at the top level", "x\\\n    <!-- c -->\n"],
    ["<div>", "at the top level", "x\\\n    <div>\n"],
    ["<meta>", "at the top level", "x\\\n    <meta>\n"],
    ["<META>", "at the top level", "x\\\n    <META>\n"],
    ['<meta name="a">', "at the top level", 'x\\\n    <meta name="a">\n'],
    ["<i>a</i>", "in a bullet list item", "* x\\\n  <i>a</i>\n"],
    ["<!-- c -->", "in a bullet list item", "* x\\\n      <!-- c -->\n"],
    ["<div>", "in a bullet list item", "* x\\\n      <div>\n"],
    ["<meta>", "in a bullet list item", "* x\\\n      <meta>\n"],
    ["<i>a</i>", "in a quote", "> x\\\n> <i>a</i>\n"],
    ["<!-- c -->", "in a quote", "> x\\\n>     <!-- c -->\n"],
    ["<div>", "in a quote", "> x\\\n>     <div>\n"],
    ["<meta>", "in a quote", "> x\\\n>     <meta>\n"],
    ["<i>a</i>", "after a backslash at the top level", "x\\\\  \n<i>a</i>\n"],
    ["<!-- c -->", "after a backslash at the top level", "x\\\\  \n    <!-- c -->\n"],
    ["<div>", "after a backslash at the top level", "x\\\\  \n    <div>\n"],
    ["y", "after a backslash at the top level", "x\\\\  \ny\n"],
    ["<script/>", "at the top level", "x\\\n    <script/>\n"],
    ["<pre/>", "at the top level", "x\\\n    <pre/>\n"],
    ["<style/>", "at the top level", "x\\\n    <style/>\n"],
    ["<textarea/>", "at the top level", "x\\\n    <textarea/>\n"],
    ["<SCRIPT/>", "at the top level", "x\\\n    <SCRIPT/>\n"],
    ["<script/>", "in a bullet list item", "* x\\\n      <script/>\n"],
    ["<pre/>", "in a bullet list item", "* x\\\n      <pre/>\n"],
    ["<style/>", "in a bullet list item", "* x\\\n      <style/>\n"],
    ["<textarea/>", "in a bullet list item", "* x\\\n      <textarea/>\n"],
    ["<script/>", "in a quote", "> x\\\n>     <script/>\n"],
    ["<pre/>", "in a quote", "> x\\\n>     <pre/>\n"],
    ["<style/>", "in a quote", "> x\\\n>     <style/>\n"],
    ["<textarea/>", "in a quote", "> x\\\n>     <textarea/>\n"],
  ];

for (const [after, where, written] of rows) {
  test(`both writers keep a hard break before ${after} ${where}`, async () => {
    const engine = await createHeadlessProof();
    const [text, markdown] = containers[where];
    const html = after.startsWith("<");
    const read = engine
      .parseMarkdown(`${markdown}${html ? "<i>a</i>" : after}\n`)
      .toJSON() as DocumentJSON;
    expect(inlines(read)).toEqual([
      `text ${text}`,
      "hardbreak",
      ...(html ? ["html <i>", "text a", "html </i>"] : [`text ${after}`]),
    ]);
    const tree = html && after !== "<i>a</i>" ? withHtml(read, after) : read;
    const doc = engine.schema.nodeFromJSON(tree);

    // The headless engine's writer, then the live editor's.
    const headless = engine.serializeMarkdown(doc);
    expect(headless).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc.toJSON());
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(tree)
    );
  });
}

/** Each row: the mark on the text `x`, on the hard break after it and on the HTML after that, the
 *  HTML, and what both writers write. */
const markedRows: readonly (readonly [mark: DocumentMarkJSON, html: string, written: string])[] = [
  [{ type: "emphasis" }, '<meta\ta="b">', '*x\\\n<meta\ta="b">*\n'],
  [{ type: "strong" }, '<meta\ta="b">', '**x\\\n<meta\ta="b">**\n'],
  [{ type: "strike_through" }, '<meta\ta="b">', '~~x\\\n<meta\ta="b">~~\n'],
  [
    { type: "link", attrs: { href: "https://a.b" } },
    '<meta\ta="b">',
    '[x\\\n<meta\ta="b">](https://a.b)\n',
  ],
  [{ type: "emphasis" }, "<div>", "*x\\\n    <div>*\n"],
];

for (const [mark, html, written] of markedRows) {
  test(`both writers keep a hard break before ${JSON.stringify(html)} under ${mark.type}`, async () => {
    const engine = await createHeadlessProof();
    const tree: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "x", marks: [mark] },
            { type: "hardbreak", marks: [mark] },
            { type: "html", attrs: { value: html }, marks: [mark] },
          ],
        },
      ],
    };
    const doc = documentFromJSON(engine.schema, tree);

    // The headless engine's writer, then the live editor's, which takes the tree as `putTree`
    // puts it there, with the marks on its inline leaves.
    expect(engine.serializeMarkdown(doc)).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        putTree(view, tree);
        live = handle.getMarkdown();
      },
      { proofMarks: false }
    );
    expect(live).toBe(written);

    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(withoutLeafMarks(doc).toJSON() as DocumentJSON)
    );
  });
}

/** `node` with the content of its first paragraph, down each first child, mapped by `map`. */
function withParagraph(
  node: DocumentJSON,
  map: (content: readonly DocumentJSON[]) => DocumentJSON[]
): DocumentJSON {
  if (node.type === "paragraph") return { ...node, content: map(node.content ?? []) };
  const [first, ...rest] = node.content ?? [];
  if (first === undefined) throw new Error(`the ${node.type} holds no paragraph`);
  return { ...node, content: [withParagraph(first, map), ...rest] };
}

/** The headless engine's reading of the text `x`, a hard break and `<i>a</i>` where the paragraph
 *  stands (`containers`), its paragraph holding `content` instead, as Go's `hardBreakRowTree`
 *  builds it. */
function rowTree(
  engine: HeadlessProofEditor,
  where: keyof typeof containers,
  content: readonly DocumentJSON[]
): DocumentJSON {
  const read = engine.parseMarkdown(`${containers[where][1]}<i>a</i>\n`).toJSON() as DocumentJSON;
  return withParagraph(read, () => [...content]);
}

/** `markdown`, a writing at the top level, as both writers write it where its paragraph stands:
 *  remark's bullet list puts `* ` before the first line and two spaces before each later one, a
 *  quote `> ` before every line. */
function writtenIn(where: keyof typeof containers, markdown: string): string {
  const lines = markdown.slice(0, -1).split("\n");
  if (where === "in a bullet list item") {
    return `${lines.map((line, index) => (index === 0 ? "* " : "  ") + line).join("\n")}\n`;
  }
  if (where === "in a quote") return `${lines.map((line) => `> ${line}`).join("\n")}\n`;
  return markdown;
}

/** Puts `tree` in `view` as its whole document, marks on inline leaves included: in a transaction
 *  the editor takes for a y-prosemirror sync's (`isChangeOrigin`). `setDocumentJSON` takes those
 *  marks off, as every import does, and so does the editor after a person's transaction
 *  (src/typed-leaf-marks.ts), which passes a sync over. */
function putTree(view: EditorView, tree: DocumentJSON): void {
  const { state } = view;
  const content = documentFromJSON(state.schema, tree).content;
  view.dispatch(
    state.tr
      .replaceWith(0, state.doc.content.size, content)
      .setMeta(ySyncPluginKey, { isChangeOrigin: true })
  );
}

/** Both writers' writing of `tree` in the headless engine and in the live editor, which takes the
 *  tree as `putTree` puts it there. */
async function bothWritings(
  engine: HeadlessProofEditor,
  tree: DocumentJSON
): Promise<readonly [headless: string, live: string | undefined]> {
  const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, tree));
  let live: string | undefined;
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      putTree(view, tree);
      live = handle.getMarkdown();
    },
    { proofMarks: false }
  );
  return [headless, live];
}

/** The marks of the rows below, each with how it spells the text `a`. */
const marks: readonly (readonly [mark: DocumentMarkJSON, a: string])[] = [
  [{ type: "emphasis" }, "*a*"],
  [{ type: "strong" }, "**a**"],
  [{ type: "strike_through" }, "~~a~~"],
  [{ type: "link", attrs: { href: "u" } }, "[a](u)"],
  [{ type: "inlineCode" }, "`a`"],
];

/** The HTML value of the rows below whose first line ends a head row: a table's delimiter row of
 *  two cells stands on its second line. */
const delimiterHtml = '<span a="b\n|-|-|\nc">';

const breakNode: DocumentJSON = { type: "hardbreak" };
const textNode = (text: string, mark?: DocumentMarkJSON): DocumentJSON =>
  mark === undefined ? { type: "text", text } : { type: "text", text, marks: [mark] };
const htmlNode = (value: string, mark?: DocumentMarkJSON): DocumentJSON =>
  mark === undefined
    ? { type: "html", attrs: { value } }
    : { type: "html", attrs: { value }, marks: [mark] };

/**
 * Each row: its name, the paragraph's content, what the headless engine writes at the top level,
 * the HTML value the engine reads that back with, and what the live editor writes where that is
 * otherwise. Each holds the text `x`, a hard break and, on the line it opens, inline HTML whose
 * second line is a table's delimiter row, which goes four columns in where it would make a table
 * of the line above as written, the text and the marks before the HTML included: under emphasis,
 * strong, strikethrough, a link or inline code that stands before the HTML, and after a pipe that
 * stands as it is or opens the line. The headless engine escapes a pipe opening the line and the
 * live editor writes it as it is, and a pipe opening a head row divides no cells either way. Where a
 * mark holds the HTML after other text on its line, the writers are not shown that line, so the
 * delimiter row right after the value's first line goes four columns in whatever stands before the
 * HTML. And where a mark holds the text `x`, the hard break and the HTML, the HTML's first line ends
 * a head row of two cells.
 */
const markRows: (readonly [
  name: string,
  content: readonly DocumentJSON[],
  written: string,
  read: string,
  live?: string,
])[] = [];
for (const [mark, a] of marks) {
  markRows.push(
    [
      `after ${mark.type} on a head row of two cells`,
      [textNode("x"), breakNode, textNode("a", mark), textNode(" | b "), htmlNode(delimiterHtml)],
      `x\\\n${a} | b <span a="b\n    |-|-|\nc">\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `after ${mark.type} on a head row of one cell`,
      [textNode("x"), breakNode, textNode("a", mark), textNode(" b "), htmlNode(delimiterHtml)],
      `x\\\n${a} b <span a="b\n|-|-|\nc">\n`,
      delimiterHtml,
    ]
  );
}
markRows.push(
  [
    "after a pipe written as it is",
    [textNode("x"), breakNode, textNode("a | b "), htmlNode(delimiterHtml)],
    'x\\\na | b <span a="b\n    |-|-|\nc">\n',
    '<span a="b\n |-|-|\nc">',
  ],
  [
    "after a pipe opening the line, on a head row of one cell",
    [textNode("x"), breakNode, textNode("| b "), htmlNode(delimiterHtml)],
    'x\\\n\\| b <span a="b\n|-|-|\nc">\n',
    delimiterHtml,
    'x\\\n| b <span a="b\n|-|-|\nc">\n',
  ],
  [
    "after a pipe opening the line, on a head row of two cells",
    [textNode("x"), breakNode, textNode("| a | b "), htmlNode(delimiterHtml)],
    'x\\\n\\| a | b <span a="b\n    |-|-|\nc">\n',
    '<span a="b\n |-|-|\nc">',
    'x\\\n| a | b <span a="b\n    |-|-|\nc">\n',
  ]
);
for (const [mark, a] of marks.filter(([mark]) => mark.type !== "inlineCode")) {
  const [open, close] = a.split("a");
  markRows.push(
    [
      `in ${mark.type} after a head row's text of two cells`,
      [textNode("x"), breakNode, textNode("a | b "), htmlNode(delimiterHtml, mark)],
      `x\\\na | b ${open}<span a="b\n    |-|-|\nc">${close}\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `in ${mark.type} after a head row's text of one cell`,
      [textNode("x"), breakNode, textNode("a "), htmlNode(delimiterHtml, mark)],
      `x\\\na ${open}<span a="b\n    |-|-|\nc">${close}\n`,
      '<span a="b\n |-|-|\nc">',
    ],
    [
      `in ${mark.type} over the hard break`,
      [
        textNode("x", mark),
        { ...breakNode, marks: [mark] },
        htmlNode('<span a="|b|\n|-|-|\nc">', mark),
      ],
      `${open}x\\\n<span a="|b|\n    |-|-|\nc">${close}\n`,
      '<span a="|b|\n |-|-|\nc">',
    ]
  );
}

for (const [name, content, written, read, liveWritten = written] of markRows) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers judge a delimiter row in HTML on a hard break's line ${name} ${where}`, async () => {
      const engine = await createHeadlessProof();
      const tree = rowTree(engine, where, content);
      const [headless, live] = await bothWritings(engine, tree);
      expect(headless).toBe(writtenIn(where, written));
      expect(live).toBe(writtenIn(where, liveWritten));
      const wanted = withoutBlockIds(
        withoutLeafMarks(
          documentFromJSON(engine.schema, withHtml(tree, read))
        ).toJSON() as DocumentJSON
      );
      for (const markdown of new Set([written, liveWritten])) {
        expect(
          withoutBlockIds(engine.parseMarkdown(writtenIn(where, markdown)).toJSON() as DocumentJSON)
        ).toEqual(wanted);
      }
    });
  }
}

// Go's writing of the rows above whose marks stand on text alone, in a bullet list item and in a
// quote, which `TestADelimiterRowInHTMLOnAHardBreaksLineIsJudgedAfterTheMarkedTextAsWritten` in
// packages/envoy/internal/dispatch/pmdoc pins: each later line bare, which continues the paragraph
// lazily, where no delimiter row stands. At the top level Go writes the headless engine's bytes.
// The engine must read it back as the tree.
for (const [mark, a] of marks) {
  for (const after of [" | b ", " b "]) {
    for (const where of ["in a bullet list item", "in a quote"] as const) {
      test(`the engine reads Go's writing of a delimiter row in HTML after ${mark.type} and ${JSON.stringify(after)} ${where}`, async () => {
        const engine = await createHeadlessProof();
        const tree = rowTree(engine, where, [
          textNode("x"),
          breakNode,
          textNode("a", mark),
          textNode(after),
          htmlNode(delimiterHtml),
        ]);
        const markdown = `${containers[where][1]}${a}${after}<span a="b\n|-|-|\nc">\n`;
        expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
          withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON)
        );
      });
    }
  }
}

/**
 * Each row: inline HTML holding a line feed on a line no hard break node opens, which both writers
 * write as it is, each later line as the value holds it: after the text `x ` on the paragraph's
 * first line, after a soft line break (a hard break with isInline, which Milkdown writes as a line
 * feed), after the text `x` and a line feed, and after the text `x`, a hard break and inline code
 * holding a line feed, which ends the break's line in the tree: remark writes that line feed as it
 * is, or, before `#`, as a space, there before HTML that emphasis holds. A later line keeps its
 * leading whitespace, and remark puts a space for a line ending right before the HTML.
 */
const offBreakRows: readonly (readonly [
  name: string,
  content: readonly DocumentJSON[],
  written: string,
])[] = [
  ["after text", [textNode("x "), htmlNode('<span a="\nfoo \n">')], 'x <span a="\nfoo \n">\n'],
  [
    "after a soft line break",
    [
      textNode("x"),
      { type: "hardbreak", attrs: { isInline: true } },
      htmlNode('<span a="\n  foo\n">'),
    ],
    'x <span a="\n  foo\n">\n',
  ],
  [
    "after a line feed in text",
    [textNode("x\n"), htmlNode('<span a="\n  foo\n">')],
    'x <span a="\n  foo\n">\n',
  ],
  [
    "after a hard break and inline code holding a line feed",
    [
      textNode("x"),
      breakNode,
      textNode("a\nb", { type: "inlineCode" }),
      htmlNode('<span a="\n-- \n">'),
    ],
    'x\\\n`a\nb`<span a="\n-- \n">\n',
  ],
  [
    "in emphasis after a hard break and inline code whose line feed remark writes as a space",
    [
      textNode("x"),
      breakNode,
      textNode("a\n# b", { type: "inlineCode" }),
      htmlNode('<span a="\n-- \n">', { type: "emphasis" }),
    ],
    'x\\\n`a # b`*<span a="\n-- \n">*\n',
  ],
];

for (const [name, content, written] of offBreakRows) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers write inline HTML ${name} as it is ${where}`, async () => {
      const engine = await createHeadlessProof();
      const markdown = writtenIn(where, written);
      const [headless, live] = await bothWritings(engine, rowTree(engine, where, content));
      expect(headless).toBe(markdown);
      expect(live).toBe(markdown);
    });
  }
}

/**
 * Each row: the level of a heading holding the text `x`, a hard break and inline HTML, the HTML,
 * what both writers write, the HTML the headless engine reads that back with, and what Go writes.
 * remark writes a heading of level 1 or 2 holding a break setext, its lines as a paragraph's, so
 * both writers judge the line the break opens and each later line of the HTML as in a paragraph
 * (`htmlOnBreakLines` in src/hard-break-before-html.ts): the break is a backslash and a line
 * ending; `<div>`, on which both readers open a block of HTML at the start of a line, goes four
 * columns in, and so does `<meta\ta="b">`, on which goldmark opens one where nothing follows the
 * tag on its line, as the underline on the next line does not; and the second line of HTML whose
 * second line, `- y`, opens a list at a line's start goes four columns in, the line after it bare.
 * remark's underline is as long as the heading's last line, Go's `===` or `---`. The engine reads
 * both writings back as the tree, the span's second line with the one space it keeps of the four.
 * `TestBothWritersKeepAHardBreakBeforeInlineHTMLInASetextHeadingAsInAParagraph` in
 * packages/envoy/internal/dispatch/pmdoc pins the same bytes and has Go's reader read both back.
 */
const setextRows: readonly (readonly [
  level: 1 | 2,
  html: string,
  written: string,
  read: string,
  goWritten: string,
])[] = [
  [1, "<div>", "x\\\n    <div>\n=========\n", "<div>", "x\\\n    <div>\n===\n"],
  [
    1,
    '<span a="\n- y\n">',
    'x\\\n<span a="\n    - y\n">\n==\n',
    '<span a="\n - y\n">',
    'x\\\n<span a="\n    - y\n">\n===\n',
  ],
  [
    1,
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n================\n',
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n===\n',
  ],
  [2, "<div>", "x\\\n    <div>\n---------\n", "<div>", "x\\\n    <div>\n---\n"],
  [
    2,
    '<span a="\n- y\n">',
    'x\\\n<span a="\n    - y\n">\n--\n',
    '<span a="\n - y\n">',
    'x\\\n<span a="\n    - y\n">\n---\n',
  ],
  [
    2,
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n----------------\n',
    '<meta\ta="b">',
    'x\\\n    <meta\ta="b">\n---\n',
  ],
];

for (const [level, html, written, read, goWritten] of setextRows) {
  test(`both writers keep a hard break before ${JSON.stringify(html)} in a heading of level ${level} as in a paragraph`, async () => {
    const engine = await createHeadlessProof();
    const heading = (value: string): DocumentJSON => ({
      type: "doc",
      content: [
        { type: "heading", attrs: { level }, content: [textNode("x"), breakNode, htmlNode(value)] },
      ],
    });
    expect(await bothWritings(engine, heading(html))).toEqual([written, written]);
    const wanted = withoutBlockIds(
      documentFromJSON(engine.schema, heading(read)).toJSON() as DocumentJSON
    );
    for (const markdown of [written, goWritten]) {
      expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
        wanted
      );
    }
  });
}

/** The HTML values of the rows below: `<div>`, on which both readers open a block of HTML at the
 *  start of a line, and HTML whose second line, `- y`, opens a list there. */
const blockHtml = ["<div>", '<span a="\n- y\n">'] as const;

/**
 * Each row: a heading of level 3 or a table cell, the block holding the text `x`, a hard break and
 * inline HTML (`blockHtml`), and what both writers write for each HTML value. Neither writer
 * judges the line the break opens there or a later line of the HTML (`htmlOnBreakLines` in
 * src/hard-break-before-html.ts), so the break and the HTML are written as the defaults write
 * them, the HTML as it is. A heading of level 3 is written ATX, on one line, and a table cell as a
 * cell, where the break is a space; in a quote, the quote's marker opens each later line of the
 * HTML. `TestInlineHTMLAfterAHardBreakInAnATXHeadingOrATableCellIsWrittenAsItIs` in
 * packages/envoy/internal/dispatch/pmdoc holds Go's writer to the same rule.
 */
const blockRows: readonly (readonly [
  name: string,
  block: (content: DocumentJSON[]) => DocumentJSON,
  written: readonly [div: string, span: string],
])[] = [
  [
    "a heading of level 3",
    (content) => ({ type: "heading", attrs: { level: 3 }, content }),
    ["### x <div>\n", '### x <span a="\n- y\n">\n'],
  ],
  [
    "a heading of level 3 in a quote",
    (content) => ({
      type: "blockquote",
      content: [{ type: "heading", attrs: { level: 3 }, content }],
    }),
    ["> ### x <div>\n", '> ### x <span a="\n> - y\n> ">\n'],
  ],
  [
    "a table cell",
    (content) => ({
      type: "table",
      content: [
        {
          type: "table_header_row",
          content: [
            {
              type: "table_header",
              attrs: { alignment: null },
              content: [{ type: "paragraph", content: [textNode("a")] }],
            },
          ],
        },
        {
          type: "table_row",
          content: [
            {
              type: "table_cell",
              attrs: { alignment: null },
              content: [{ type: "paragraph", content }],
            },
          ],
        },
      ],
    }),
    [
      "| a       |\n| ------- |\n| x <div> |\n",
      '| a                  |\n| ------------------ |\n| x <span a="\n- y\n"> |\n',
    ],
  ],
];

for (const [name, block, written] of blockRows) {
  for (const [index, html] of blockHtml.entries()) {
    test(`both writers write ${JSON.stringify(html)} after a hard break in ${name} as it is`, async () => {
      const engine = await createHeadlessProof();
      const tree: DocumentJSON = {
        type: "doc",
        content: [block([textNode("x"), breakNode, htmlNode(html)])],
      };
      expect(await bothWritings(engine, tree)).toEqual([written[index], written[index]]);
    });
  }
}

/** A doc of one heading of level `level`, holding `content`, or nothing where it is undefined. */
function headingDoc(level: number, content?: readonly DocumentJSON[]): DocumentJSON {
  return {
    type: "doc",
    content: [
      {
        type: "heading",
        attrs: { level },
        ...(content === undefined ? {} : { content: [...content] }),
      },
    ],
  };
}

// A heading's final run of hard breaks is written as nothing: the root handler's pass in
// src/hard-break-before-html.ts takes them off before any block is written, so the heading is
// written ATX at its level and reads back as a heading holding its words alone. Each break is
// `breakNode`, whose `isInline` is false, as Shift+Enter makes it. Milkdown's heading writer drops
// the heading's last break itself, so a run of one needs no removal by the pass; with a run of two
// or more left to remark, it writes a heading of level 1 or 2 setext, a backslash after `Zed` that
// both readers read as a paragraph's text, and one of level 3 with a trailing space.
for (const level of [1, 2, 3]) {
  for (const count of [1, 2, 3]) {
    test(`both writers write nothing for a final run of ${count} hard breaks in a heading of level ${level}`, async () => {
      const engine = await createHeadlessProof();
      const written = `${"#".repeat(level)} Zed\n`;
      const breaks = Array.from({ length: count }, () => breakNode);
      const tree = headingDoc(level, [textNode("Zed"), ...breaks]);
      expect(await bothWritings(engine, tree)).toEqual([written, written]);
      expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
        withoutBlockIds(
          documentFromJSON(
            engine.schema,
            headingDoc(level, [textNode("Zed")])
          ).toJSON() as DocumentJSON
        )
      );
    });
  }
}

// A heading of hard breaks alone, all of them its final run, is written as the empty heading.
for (const level of [1, 2, 3]) {
  const empty = `${"#".repeat(level)}\n`;
  test(`both writers write a heading of level ${level} holding nothing as the empty heading`, async () => {
    const engine = await createHeadlessProof();
    expect(await bothWritings(engine, headingDoc(level))).toEqual([empty, empty]);
  });
  for (const count of [1, 2, 3]) {
    test(`both writers write a heading of level ${level} holding ${count} hard breaks alone as the empty heading`, async () => {
      const engine = await createHeadlessProof();
      const breaks = Array.from({ length: count }, () => breakNode);
      expect(await bothWritings(engine, headingDoc(level, breaks))).toEqual([empty, empty]);
    });
  }
}

// The shared writer options encode a text of U+0020 spaces or U+0009 tabs alone as remark's
// default does (src/markdown-writer-options.ts), so a space or a tab on a hard break's line keeps
// that line nonblank. Both writers keep the break and the space or the tab; any hard breaks after
// it are their paragraph's final run and are written as nothing.
for (const [what, text, reference] of [
  ["a space", " ", "&#x20;"],
  ["a tab", "\t", "&#x9;"],
] as const) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers keep a hard break that only ${what} follows ${where}`, async () => {
      const engine = await createHeadlessProof();
      const held = rowTree(engine, where, [textNode("Zed"), breakNode, textNode(text)]);
      const wanted = withoutBlockIds(
        documentFromJSON(engine.schema, held).toJSON() as DocumentJSON
      );
      for (const count of [0, 1, 2]) {
        const tree = withParagraph(held, (content) => [
          ...content,
          ...Array.from({ length: count }, () => breakNode),
        ]);
        const [headless, live] = await bothWritings(engine, tree);
        expect(headless).toBe(writtenIn(where, `Zed\\\n${reference}\n`));
        expect(live).toBe(headless);
        for (const markdown of [headless, live ?? ""]) {
          expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
            wanted
          );
        }
      }
    });
  }
}

// A mark on spaces or tabs must survive the tree-to-mdast step, then write references inside its
// delimiters. The default strong/emphasis handlers also encode neighbouring letters when needed.
for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
  test(`both writers keep a bold space after a hard break ${where}`, async () => {
    const engine = await createHeadlessProof();
    const tree = rowTree(engine, where, [
      textNode("Zed"),
      breakNode,
      textNode(" ", { type: "strong" }),
    ]);
    const written = writtenIn(where, "Zed\\\n**&#x20;**\n");
    expect(await bothWritings(engine, tree)).toEqual([written, written]);
    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON)
    );
  });
}

for (const [name, content, written] of [
  ["a bold space alone", [textNode(" ", { type: "strong" })], "**&#x20;**\n"],
  [
    "a bold space between Zed and More",
    [textNode("Zed"), textNode(" ", { type: "strong" }), textNode("More")],
    "Ze&#x64;**&#x20;**&#x4D;ore\n",
  ],
  [
    "a bold tab between Zed and More",
    [textNode("Zed"), textNode("\t", { type: "strong" }), textNode("More")],
    "Ze&#x64;**&#x9;**&#x4D;ore\n",
  ],
  [
    "a bold space and tab between Zed and More",
    [textNode("Zed"), textNode(" \t", { type: "strong" }), textNode("More")],
    "Ze&#x64;**&#x20;&#x9;**&#x4D;ore\n",
  ],
  [
    "an italic space after Zed",
    [textNode("Zed"), textNode(" ", { type: "emphasis" })],
    "Ze&#x64;*&#x20;*\n",
  ],
  [
    "a strikethrough space between Zed and More",
    [textNode("Zed"), textNode(" ", { type: "strike_through" }), textNode("More")],
    "Ze&#x64;~~&#x20;~~&#x4D;ore\n",
  ],
  [
    "a space under bold and italic",
    [
      textNode("Zed"),
      { type: "text", text: " ", marks: [{ type: "strong" }, { type: "emphasis" }] },
      textNode("More"),
    ],
    "Ze&#x64;***&#x20;***&#x4D;ore\n",
  ],
] as const) {
  test(`both writers keep ${name}`, async () => {
    const engine = await createHeadlessProof();
    const tree = rowTree(engine, "at the top level", content);
    expect(await bothWritings(engine, tree)).toEqual([written, written]);
    expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON)
    );
  });
}

// Space-only marks keep their text and ordered marks without changing spaces inside word marks.
for (const [name, content, written, read = content, live = written] of [
  [
    "both spaces when an outer bold mark also holds words",
    [
      textNode("Zed"),
      textNode(" ", { type: "strong" }),
      { type: "text", text: " ", marks: [{ type: "strong" }, { type: "emphasis" }] },
      textNode("More", { type: "strong" }),
    ],
    "Zed ***&#x20;*&#x4D;ore**\n",
    [
      textNode("Zed "),
      { type: "text", text: " ", marks: [{ type: "strong" }, { type: "emphasis" }] },
      textNode("More", { type: "strong" }),
    ],
  ],
  [
    "a link over a space",
    [textNode("Zed"), textNode(" ", { type: "link", attrs: { href: "u" } }), textNode("More")],
    "Zed[ ](u)More\n",
  ],
  [
    "italic Zed then a bold space",
    [textNode("Zed", { type: "emphasis" }), textNode(" ", { type: "strong" })],
    "*Zed*__&#x20;__\n",
  ],
  [
    "bold Zed then an italic space and More",
    [textNode("Zed", { type: "strong" }), textNode(" ", { type: "emphasis" }), textNode("More")],
    "**Zed**_&#x20;_&#x4D;ore\n",
  ],
  [
    "a bold space before italic More",
    [textNode(" ", { type: "strong" }), textNode("More", { type: "emphasis" })],
    "__&#x20;__*More*\n",
  ],
  [
    "a bold space between italic words",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
    "*Zed*__&#x20;__*More*\n",
  ],
  [
    "an italic space before bold More",
    [textNode(" ", { type: "emphasis" }), textNode("More", { type: "strong" })],
    "_&#x20;_**More**\n",
  ],
  [
    "an italic space after bold Zed",
    [textNode("Zed", { type: "strong" }), textNode(" ", { type: "emphasis" })],
    "**Zed**_&#x20;_\n",
  ],
  [
    "italic Zed with an underscore marker then a bold space",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
    ],
    "*Zed*__&#x20;__\n",
    [textNode("Zed", { type: "emphasis" }), textNode(" ", { type: "strong" })],
    "_Zed_**&#x20;**\n",
  ],
  [
    "bold Zed with an underscore marker then an italic space and More",
    [
      textNode("Zed", { type: "strong", attrs: { marker: "_" } }),
      textNode(" ", { type: "emphasis" }),
      textNode("More"),
    ],
    "**Zed**_&#x20;_&#x4D;ore\n",
    [textNode("Zed", { type: "strong" }), textNode(" ", { type: "emphasis" }), textNode("More")],
    "__Zed__*&#x20;*&#x4D;ore\n",
  ],
  [
    "a bold space before italic More with an underscore marker",
    [
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis", attrs: { marker: "_" } }),
    ],
    "__&#x20;__*More*\n",
    [textNode(" ", { type: "strong" }), textNode("More", { type: "emphasis" })],
    "**&#x20;**_More_\n",
  ],
  [
    "an italic space before bold More with an underscore marker",
    [
      textNode(" ", { type: "emphasis" }),
      textNode("More", { type: "strong", attrs: { marker: "_" } }),
    ],
    "_&#x20;_**More**\n",
    [textNode(" ", { type: "emphasis" }), textNode("More", { type: "strong" })],
    "*&#x20;*__More__\n",
  ],
  [
    "italic word bytes with an underscore marker",
    [textNode("Zed", { type: "emphasis", attrs: { marker: "_" } })],
    "*Zed*\n",
    [textNode("Zed", { type: "emphasis" })],
    "_Zed_\n",
  ],
  [
    "bold word bytes with an underscore marker",
    [textNode("Zed", { type: "strong", attrs: { marker: "_" } })],
    "**Zed**\n",
    [textNode("Zed", { type: "strong" })],
    "__Zed__\n",
  ],
  [
    "a bold space then an italic tab",
    [textNode(" ", { type: "strong" }), textNode("\t", { type: "emphasis" })],
    "**&#x20;***&#x9;*\n",
  ],
  [
    "an italic space then a bold tab",
    [textNode(" ", { type: "emphasis" }), textNode("\t", { type: "strong" })],
    "*&#x20;***&#x9;**\n",
  ],
  [
    "italic Zed, a bold space and italic More with an underscore marker",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("More", { type: "emphasis", attrs: { marker: "_" } }),
    ],
    "*Zed*__&#x20;__*More*\n",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "italic Zed with an underscore marker, a bold space and italic More",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("More", { type: "emphasis", attrs: { marker: "*" } }),
    ],
    "*Zed*__&#x20;__*More*\n",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "bold Zed, an italic space and bold More with an underscore marker",
    [
      textNode("Zed", { type: "strong", attrs: { marker: "*" } }),
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("More", { type: "strong", attrs: { marker: "_" } }),
    ],
    "**Zed**_&#x20;_**More**\n",
    [
      textNode("Zed", { type: "strong" }),
      textNode(" ", { type: "emphasis" }),
      textNode("More", { type: "strong" }),
    ],
  ],
  [
    "italic words joined by bold spaces, the later two with underscore markers",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode(" ", { type: "strong" }),
      textNode("Mid", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis", attrs: { marker: "_" } }),
    ],
    "*Zed*__&#x20;__*Mid*__&#x20;__*More*\n",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("Mid", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "an italic space and a bold space between bold Zed and italic More",
    [
      textNode("Zed", { type: "strong" }),
      textNode(" ", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
    "**Zed**_&#x20;___&#x20;__*More*\n",
  ],
  [
    "a bold space and a bold tab with different markers between italic words",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("\t", { type: "strong", attrs: { marker: "_" } }),
      textNode("More", { type: "emphasis", attrs: { marker: "*" } }),
    ],
    "*Zed*__&#x20;&#x9;__*More*\n",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" \t", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "italic Zed, italic Mid with an underscore marker, a bold space and italic More",
    [
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("Mid", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("More", { type: "emphasis", attrs: { marker: "*" } }),
    ],
    "*ZedMid*__&#x20;__*More*\n",
    [
      textNode("ZedMid", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "italic Zed. before a normalized bold word, an italic space and bold More",
    [
      textNode("Zed.", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("Mid", { type: "strong", attrs: { marker: "_" } }),
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("More", { type: "strong", attrs: { marker: "*" } }),
    ],
    "*Zed.*__Mid__*&#x20;*__More__\n",
    [
      textNode("Zed.", { type: "emphasis" }),
      textNode("Mid", { type: "strong" }),
      textNode(" ", { type: "emphasis" }),
      textNode("More", { type: "strong" }),
    ],
  ],
] as const) {
  test(`both writers preserve ${name}`, async () => {
    const engine = await createHeadlessProof();
    const tree = rowTree(engine, "at the top level", content);
    const writings = await bothWritings(engine, tree);
    expect(writings).toEqual([written, live]);
    const wanted = withoutBlockIds(
      documentFromJSON(engine.schema, rowTree(engine, "at the top level", read)).toJSON()
    );
    for (const markdown of writings) {
      expect(
        withoutBlockIds(engine.parseMarkdown(markdown ?? "").toJSON() as DocumentJSON)
      ).toEqual(wanted);
    }
  });
}

// An underscore cannot open or close inside a word. Regions with a space-only mark must choose
// usable word delimiters too, including at either end, across touching chains and at punctuation,
// and keep an astral character whole at the inner edge of a word mark whose delimiter needs
// flanking encoding. Compare the read-back trees, not the writers' choice of character references.
for (const [name, content] of [
  [
    "italic d inside Zed before a bold space and More",
    [
      textNode("Ze"),
      textNode("d", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("More"),
    ],
  ],
  [
    "bold case inside snakecase before an italic space and x",
    [
      textNode("snake"),
      textNode("case", { type: "strong", attrs: { marker: "_" } }),
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("x"),
    ],
  ],
  [
    "italic d inside dore after a bold space",
    [
      textNode("A"),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("d", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("ore"),
    ],
  ],
  [
    "bold d inside db after an italic space",
    [
      textNode("a"),
      textNode(" ", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("d", { type: "strong", attrs: { marker: "_" } }),
      textNode("b"),
    ],
  ],
  [
    "italic word fragments on both sides of a bold space",
    [
      textNode("x"),
      textNode("d", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("e", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("y"),
    ],
  ],
  [
    "italic punctuation inside a word before a bold space",
    [
      textNode("a"),
      textNode(".b", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("x"),
    ],
  ],
  [
    "italic punctuation inside a word after a bold space",
    [
      textNode("a"),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("b.", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("x"),
    ],
  ],
  [
    "an emoji before italic punctuation and a bold space",
    [
      textNode("😀"),
      textNode(".b", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("x"),
    ],
  ],
  [
    "touching italic and bold letters after an italic space",
    [
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("a", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("b", { type: "strong", attrs: { marker: "_" } }),
      textNode("c"),
    ],
  ],
  [
    "touching italic Zed. and bold Mid before an italic space",
    [
      textNode("Zed.", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("Mid", { type: "strong", attrs: { marker: "_" } }),
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("x"),
    ],
  ],
  [
    "touching italic Zed. and bold Mid inside a word after an italic space",
    [
      textNode(" ", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("Zed.", { type: "emphasis", attrs: { marker: "_" } }),
      textNode("Mid", { type: "strong", attrs: { marker: "_" } }),
      textNode("x"),
    ],
  ],
  [
    "touching bold Zed and italic .Mid inside a word before a bold space",
    [
      textNode("x"),
      textNode("Zed", { type: "strong", attrs: { marker: "_" } }),
      textNode(".Mid", { type: "emphasis", attrs: { marker: "_" } }),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
    ],
  ],
  [
    "an emoji ending bold Mid after italic Zed and a bold space",
    [
      textNode("A"),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("Mid😀", { type: "strong", attrs: { marker: "_" } }),
      textNode("x"),
    ],
  ],
  [
    "an emoji starting bold Mid after italic Zed and a bold space",
    [
      textNode("A"),
      textNode(" ", { type: "strong", attrs: { marker: "*" } }),
      textNode("Zed", { type: "emphasis", attrs: { marker: "*" } }),
      textNode("😀Mid", { type: "strong", attrs: { marker: "_" } }),
      textNode("x"),
    ],
  ],
] as const) {
  test(`both writers preserve ${name} with underscore word markers`, async () => {
    const engine = await createHeadlessProof();
    const tree = rowTree(engine, "at the top level", content);
    const read = content.map((node) => ({
      ...node,
      marks: node.marks?.map(({ type }) => ({ type })),
    }));
    const wanted = withoutBlockIds(
      documentFromJSON(engine.schema, rowTree(engine, "at the top level", read)).toJSON()
    );
    for (const markdown of await bothWritings(engine, tree)) {
      expect(
        withoutBlockIds(engine.parseMarkdown(markdown ?? "").toJSON() as DocumentJSON)
      ).toEqual(wanted);
    }
  });
}

// Different stored markers split the outer emphasis into siblings, even though the default
// handler writes both with `*`. The nested space-only strong must make the outer siblings part of
// the delimiter-selection region too, or their delimiter runs can merge and lose both marks.
for (const [first, second] of [
  ["*", "_"],
  ["_", "*"],
] as const) {
  for (const space of [" ", "\t"]) {
    for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
      test(`both writers preserve a nested ${JSON.stringify(space)} with mixed ${first}/${second} markers ${where}`, async () => {
        const engine = await createHeadlessProof();
        const content: DocumentJSON[] = [
          {
            type: "text",
            text: "d",
            marks: [
              { type: "strong", attrs: { marker: first } },
              { type: "emphasis", attrs: { marker: first } },
            ],
          },
          textNode("x", { type: "emphasis", attrs: { marker: first } }),
          {
            type: "text",
            text: space,
            marks: [
              { type: "strong", attrs: { marker: second } },
              { type: "emphasis", attrs: { marker: second } },
            ],
          },
          textNode("!", { type: "emphasis", attrs: { marker: second } }),
        ];
        const read = content.map((node) => ({
          ...node,
          marks: node.marks?.map(({ type }) => ({ type })),
        }));
        const wanted = withoutBlockIds(
          documentFromJSON(engine.schema, rowTree(engine, where, read)).toJSON()
        );
        for (const markdown of await bothWritings(engine, rowTree(engine, where, content))) {
          expect(
            withoutBlockIds(engine.parseMarkdown(markdown ?? "").toJSON() as DocumentJSON)
          ).toEqual(wanted);
        }
      });
    }
  }
}

// Emoji at either edge of a word mark must allow that delimiter in both readers, including flags
// and ZWJ sequences. The Go reader treats them as punctuation; the browser sees a surrogate as a
// letter. These marks use the standard handler's encoding when a letter stands on the other side.
for (const [name, content] of [
  ...[
    ["an emoji", "😀"],
    ["a flag", "🇺🇸"],
    ["a ZWJ sequence", "👩‍💻"],
  ].map(
    ([name, character]) =>
      [
        `${name} starting italic Mid before a bold space`,
        [
          textNode("A"),
          textNode(`${character}Mid`, { type: "emphasis" }),
          textNode(" ", { type: "strong" }),
          textNode("x"),
        ],
      ] as const
  ),
  [
    "a bold emoji after an italic space",
    [
      textNode("A"),
      textNode(" ", { type: "emphasis" }),
      textNode("😀", { type: "strong" }),
      textNode("x"),
    ],
  ],
] as const) {
  test(`both writers preserve the emoji edge with ${name}`, async () => {
    const engine = await createHeadlessProof();
    const tree = rowTree(engine, "at the top level", content);
    const wanted = withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON);
    for (const markdown of await bothWritings(engine, tree)) {
      expect(
        withoutBlockIds(engine.parseMarkdown(markdown ?? "").toJSON() as DocumentJSON)
      ).toEqual(wanted);
    }
  });
}

// The default handlers read their delimiter from options rather than a stored marker attribute.
for (const [wordMark, spaceMark, wordDelimiter, spaceDelimiter] of [
  ["emphasis", "strong", "_", "**"],
  ["strong", "emphasis", "__", "*"],
] as const) {
  for (const before of [true, false]) {
    test(`underscore options keep a ${spaceMark} space ${before ? "after" : "before"} ${wordMark} words`, async () => {
      const engine = await createHeadlessProof();
      const word = before ? "Zed" : "More";
      const children: PhrasingContent[] = [
        { type: wordMark, children: [{ type: "text", value: word }] },
        { type: spaceMark, children: [{ type: "text", value: " " }] },
      ];
      const read = [textNode(word, { type: wordMark }), textNode(" ", { type: spaceMark })];
      if (!before) {
        children.reverse();
        read.reverse();
      }
      const written = before
        ? `${wordDelimiter}${word}${wordDelimiter}${spaceDelimiter}&#x20;${spaceDelimiter}\n`
        : `${spaceDelimiter}&#x20;${spaceDelimiter}${wordDelimiter}${word}${wordDelimiter}\n`;
      const markdown = toMarkdown(
        { type: "root", children: [{ type: "paragraph", children }] },
        markdownWriterOptions({ emphasis: "_", strong: "_" })
      );
      expect(markdown).toBe(written);
      expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
        withoutBlockIds(
          documentFromJSON(engine.schema, rowTree(engine, "at the top level", read)).toJSON()
        )
      );
    });
  }
}

/** A strong or emphasis node holding `value`, with the `marker` Milkdown's tree gives such a
 *  node where one is given; the standard handlers read no marker. */
function markNode(type: "strong" | "emphasis", value: string, marker?: "*" | "_"): PhrasingContent {
  const node: PhrasingContent = { type, children: [{ type: "text", value }] };
  return marker === undefined ? node : Object.assign(node, { marker });
}

// A paragraph written on its own has no root handler: the first strong or emphasis call under it
// regroups its children, and the handlers there peek their next sibling again.
const paragraphRows: readonly (readonly [
  name: string,
  children: PhrasingContent[],
  written: string,
  read: readonly DocumentJSON[],
])[] = [
  [
    "italic Zed with an underscore marker then a bold space",
    [markNode("emphasis", "Zed", "_"), markNode("strong", " ", "*")],
    "*Zed*__&#x20;__\n",
    [textNode("Zed", { type: "emphasis" }), textNode(" ", { type: "strong" })],
  ],
  [
    "a bold space, an empty text and italic More",
    [markNode("strong", " "), { type: "text", value: "" }, markNode("emphasis", "More")],
    "__&#x20;__*More*\n",
    [textNode(" ", { type: "strong" }), textNode("More", { type: "emphasis" })],
  ],
  [
    "italic Zed, italic Mid with an underscore marker, a bold space and italic More",
    [
      markNode("emphasis", "Zed"),
      markNode("emphasis", "Mid", "_"),
      markNode("strong", " "),
      markNode("emphasis", "More"),
    ],
    "*ZedMid*__&#x20;__*More*\n",
    [
      textNode("ZedMid", { type: "emphasis" }),
      textNode(" ", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
  [
    "italic Zed, a bold space, a bold tab with an underscore marker and italic More",
    [
      markNode("emphasis", "Zed"),
      markNode("strong", " "),
      markNode("strong", "\t", "_"),
      markNode("emphasis", "More"),
    ],
    "*Zed*__&#x20;&#x9;__*More*\n",
    [
      textNode("Zed", { type: "emphasis" }),
      textNode(" \t", { type: "strong" }),
      textNode("More", { type: "emphasis" }),
    ],
  ],
];

for (const [name, children, written, read] of paragraphRows) {
  test(`a paragraph written without a root keeps ${name}`, async () => {
    const engine = await createHeadlessProof();
    const markdown = toMarkdown({ type: "paragraph", children }, markdownWriterOptions());
    expect(markdown).toBe(written);
    expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
      withoutBlockIds(
        documentFromJSON(engine.schema, rowTree(engine, "at the top level", read)).toJSON()
      )
    );
  });
}

test("a reused non-root tree and writer options select delimiters for each writing", async () => {
  const engine = await createHeadlessProof();
  const paragraph = {
    type: "paragraph" as const,
    children: [markNode("emphasis", "Zed", "_"), markNode("strong", " ", "*")],
  };
  const options = markdownWriterOptions();
  const first = toMarkdown(paragraph, options);
  options.emphasis = "_";
  options.strong = "_";
  const second = toMarkdown(paragraph, options);
  expect([first, second]).toEqual(["*Zed*__&#x20;__\n", "_Zed_**&#x20;**\n"]);
  const wanted = withoutBlockIds(
    documentFromJSON(
      engine.schema,
      rowTree(engine, "at the top level", [
        textNode("Zed", { type: "emphasis" }),
        textNode(" ", { type: "strong" }),
      ])
    ).toJSON()
  );
  for (const markdown of [first, second]) {
    expect(withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON)).toEqual(
      wanted
    );
  }
});

for (const [name, character, reference] of [
  ["an emoji", "😀", "&#x1F600;"],
  ["an astral letter", "𝐀", "&#x1D400;"],
] as const) {
  for (const [mark, delimiter] of [
    ["strong", "**"],
    ["emphasis", "*"],
    ["strike_through", "~~"],
  ] as const) {
    for (const before of [true, false]) {
      test(`both writers preserve ${name} ${before ? "before" : "after"} a ${mark} space`, async () => {
        const engine = await createHeadlessProof();
        const content = before
          ? [textNode(character), textNode(" ", { type: mark }), textNode("More")]
          : [textNode("Zed"), textNode(" ", { type: mark }), textNode(character)];
        const tree = rowTree(engine, "at the top level", content);
        const written = before
          ? `${reference}${delimiter}&#x20;${delimiter}&#x4D;ore\n`
          : `Ze&#x64;${delimiter}&#x20;${delimiter}${reference}\n`;
        expect(await bothWritings(engine, tree)).toEqual([written, written]);
        expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
          withoutBlockIds(documentFromJSON(engine.schema, tree).toJSON() as DocumentJSON)
        );
      });
    }
  }
}

for (const markdown of ["*Use **Ctrl** **C** to copy*\n", "*`a` `b`*\n", "~~`a` `b`~~\n"]) {
  test(`both writers preserve word-mark bytes ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const tree = engine.parseMarkdown(markdown).toJSON() as DocumentJSON;
    expect(await bothWritings(engine, tree)).toEqual([markdown, markdown]);
  });
}

const taskRows = [
  ["alone", "", ""],
  ["before a code block", "  ```\n  c\n  ```\n", "  ```\n  c\n  ```\n"],
  ["before a sublist", "  - k\n", "  * k\n"],
] as const;
for (const [what, text, reference, tasks] of [
  ["a space", " ", "&#x20;", taskRows],
  ["a tab", "\t", "&#x9;", taskRows.slice(0, 2)],
] as const) {
  for (const [name, suffix, writtenSuffix] of tasks) {
    test(`both writers keep a task whose words are replaced by ${what} ${name}`, async () => {
      const engine = await createHeadlessProof();
      await withMarksEditor(
        `- [ ] foo\n${suffix}`,
        ({ handle, view }) => {
          let at = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.isText && node.text === "foo") at = pos;
          });
          expect(at).toBeGreaterThanOrEqual(0);
          view.dispatch(
            view.state.tr.setSelection(TextSelection.create(view.state.doc, at, at + 3))
          );
          typeText(view, text);
          const tree = view.state.doc.toJSON() as DocumentJSON;
          const written = `* [ ] ${reference}\n${writtenSuffix}`;
          expect(handle.getMarkdown()).toBe(written);
          expect(engine.serializeMarkdown(documentFromJSON(engine.schema, tree))).toBe(written);
          expect(withoutBlockIds(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toEqual(
            withoutBlockIds(tree)
          );
        },
        { proofMarks: false }
      );
    });
  }
}

/** Inline nodes of the grid, as Go's test writes them. */
type GridNodes = readonly DocumentJSON[];

/** The grid as Go's test writes it: each container's tree, whose first paragraph holds the text
 *  `x` and a hard break; the html node, whose value each value's HTML replaces; each ending's
 *  nodes, which follow the HTML, with the nodes both readers read Go's writing of them back as
 *  where those are otherwise (`read`), and this package's writers' where those are not `read`'s
 *  (`editorRead`), an html node among them holding the value's HTML again; and each value's HTML
 *  and ending (an index of `endings`), which follow the break there to make a row's tree, with
 *  Go's writing of that tree in each container, in the order of `containers`, and this package's
 *  writers' where they write it otherwise in one of them (`editor`, with Go's `-` for a bullet
 *  list's `*`). `engineHTML` is the HTML the engine reads Go's writing back as where that is not
 *  the value's, and `editorEngineHTML` the one it reads this package's writers' back as where that
 *  is not `engineHTML`'s, each once for every container or one in each (`GridHTML`): a later
 *  line the writer wrote without its leading whitespace reads without it, and one it wrote four
 *  columns in reads with one space. `asHeld` marks where a later line of the value no text keeps
 *  in the paragraph, in every container or in each, whose rows hold only each writer's writing,
 *  and `fixedPoint` a value whose rows elsewhere hold each writer's second writing of what the
 *  engine reads back to its first: Go's test writes both. */
type Grid = {
  readonly containers: readonly { readonly name: string; readonly tree: DocumentJSON }[];
  readonly html: DocumentJSON;
  readonly endings: readonly {
    readonly name: string;
    readonly after: GridNodes;
    readonly read?: GridNodes;
    readonly editorRead?: GridNodes;
  }[];
  readonly values: readonly {
    readonly html: string;
    readonly ending?: number;
    readonly markdown: readonly string[];
    readonly editor?: readonly string[];
    readonly engineHTML?: GridHTML;
    readonly editorEngineHTML?: GridHTML;
    readonly asHeld?: true | readonly boolean[];
    readonly fixedPoint?: true;
  }[];
};

/** An HTML value of the grid, once for every container or one in each, in their order. */
type GridHTML = string | readonly string[];

/** A row: its name, container, input tree, each writer's bytes and their engine readings, whether
 *  each writer's second writing must be its first (`fixedPoint`, which the golden's `fixedPoint`
 *  gives where the row's value is not held), and whether a later line no text holds keeps the row
 *  from being read back (`asHeld`). */
type GridRow = {
  readonly name: string;
  readonly bulleted: boolean;
  readonly tree: DocumentJSON;
  readonly markdown: string;
  readonly read: DocumentJSON;
  readonly editor: string;
  readonly editorRead: DocumentJSON;
  readonly fixedPoint: boolean;
  readonly asHeld: boolean;
};

const {
  containers: gridContainers,
  html: gridHtml,
  endings: gridEndings,
  values: gridValues,
}: Grid = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/hard-break-before-html-grid.json",
      import.meta.url
    ),
    "utf8"
  )
);
const grid: readonly GridRow[] = gridValues.flatMap((value) => {
  const ending = gridEndings[value.ending ?? 0];
  if (ending === undefined) throw new Error(`the grid holds no ending ${value.ending}`);
  const html = { ...gridHtml, attrs: { ...gridHtml.attrs, value: value.html } };
  const withValue = (nodes: GridNodes, reading = html): GridNodes =>
    nodes.map((node) => (node.type === "html" ? reading : node));
  const after = withValue(ending.after);
  return gridContainers.map((container, index) => {
    const markdown = value.markdown[index] ?? "";
    const engine =
      (typeof value.engineHTML === "string" ? value.engineHTML : value.engineHTML?.[index]) ??
      value.html;
    const editorEngine =
      (typeof value.editorEngineHTML === "string"
        ? value.editorEngineHTML
        : value.editorEngineHTML?.[index]) ?? engine;
    const engineHtml = { ...html, attrs: { ...html.attrs, value: engine } };
    const editorEngineHtml = { ...html, attrs: { ...html.attrs, value: editorEngine } };
    const read = withValue(ending.read ?? ending.after, engineHtml);
    const editorRead = withValue(
      ending.editorRead ?? ending.read ?? ending.after,
      editorEngineHtml
    );
    const held =
      typeof value.asHeld === "object" ? value.asHeld[index] === true : value.asHeld === true;
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      bulleted: container.name === "in a bullet list item",
      tree: withParagraph(container.tree, (content) => [...content, html, ...after]),
      markdown,
      read: withParagraph(container.tree, (content) => [...content, engineHtml, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorRead: withParagraph(container.tree, (content) => [
        ...content,
        editorEngineHtml,
        ...editorRead,
      ]),
      fixedPoint: value.fixedPoint === true && !held,
      asHeld: held,
    };
  });
});

/** How many of the grid's rows each test below writes: the chunks keep each test well under the
 *  command's `--timeout`, where the whole grid in one test would not be. */
const GRID_CHUNK = 500;

describe("Go's grid", () => {
  // One engine and one live editor write every row; the editor stays open from the first test of
  // the grid to the last.
  let engine: HeadlessProofEditor;
  let live: MarksEditor["handle"];
  const held = Promise.withResolvers<void>();
  let closed: Promise<void> = Promise.resolve();
  beforeAll(async () => {
    engine = await createHeadlessProof();
    const opened = Promise.withResolvers<void>();
    closed = withMarksEditor(
      "",
      ({ handle }) => {
        live = handle;
        opened.resolve();
        return held.promise;
      },
      { proofMarks: false }
    );
    await Promise.race([opened.promise, closed]);
  });
  afterAll(async () => {
    held.resolve();
    await closed;
  });

  test("holds every row Go's test writes", () => {
    expect(grid.length).toBeGreaterThanOrEqual(11000);
  });

  for (let start = 0; start < grid.length; start += GRID_CHUNK) {
    const rows = grid.slice(start, start + GRID_CHUNK);
    test(`both writers write rows ${start + 1} to ${start + rows.length} as Go's test says, and the engine reads that back`, () => {
      const mismatches: string[] = [];
      for (const row of rows) {
        // Go writes a bullet list's marker `-`, remark `*`.
        const written = row.bulleted ? `*${row.editor.slice(1)}` : row.editor;
        const tree = documentFromJSON(engine.schema, row.tree);
        live.setDocumentJSON(row.tree);
        for (const [writer, markdown] of [
          ["the headless engine", engine.serializeMarkdown(tree)],
          ["the live editor", live.getMarkdown()],
        ] as const) {
          if (markdown !== written) {
            mismatches.push(
              `${row.name}: ${writer} writes ${JSON.stringify(markdown)}, want ${JSON.stringify(written)}`
            );
          }
          if (row.fixedPoint) {
            const reread = engine.parseMarkdown(markdown);
            let again: string;
            if (writer === "the headless engine") {
              again = engine.serializeMarkdown(reread);
            } else {
              live.setDocumentJSON(reread.toJSON() as DocumentJSON);
              again = live.getMarkdown();
              live.setDocumentJSON(row.tree);
            }
            if (again !== markdown) {
              mismatches.push(
                `${row.name}: ${writer}'s second output is ${JSON.stringify(again)}, first ${JSON.stringify(markdown)}`
              );
            }
          }
        }
        // Go's writing, and this package's writers' where it is otherwise: none of a value no text
        // holds, which no reader reads back.
        const readings: (readonly [markdown: string, want: DocumentJSON])[] = [];
        if (!row.asHeld) readings.push([row.markdown, row.read]);
        if (!row.asHeld && row.editor !== row.markdown) readings.push([written, row.editorRead]);
        for (const [markdown, want] of readings) {
          const read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
          const wanted = documentFromJSON(engine.schema, want).toJSON() as DocumentJSON;
          if (!Bun.deepEquals(read, withoutBlockIds(wanted))) {
            mismatches.push(
              `${row.name}: the engine reads ${JSON.stringify(markdown)} as ${JSON.stringify(read)}`
            );
          }
        }
      }
      expect(mismatches).toEqual([]);
    });
  }
});
