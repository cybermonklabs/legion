/**
 * A hard break right before inline HTML, as this package's one writer writes it for the headless
 * engine and the live editor (`src/hard-break-before-html.ts`): a backslash, a line ending, then
 * the HTML, four spaces in where the HTML would open a block of HTML of types 1 to 6 at the start
 * of the line, in the engine or in a server build before it. After text that ends in a backslash,
 * the break is the default backslash and line ending, so the text's backslash is escaped (`x\\\`),
 * before HTML and before plain text.
 *
 * The trees: a paragraph of the text `x`, a hard break and inline HTML, at the top level, in a
 * bullet list item and in a quote, and of the text `x\`, a hard break and inline HTML or the text
 * `y`, at the top level. With `<i>a</i>` (a complete tag, type 7) or `y` the tree is what the
 * headless engine reads the text, its break and `<i>a</i>` or `y` on the next line as; with
 * `<!-- c -->` (type 2), `<div>` (type 6), the `meta` tags `<meta>` and, at the top level,
 * `<META>` and `<meta name="a">` (type 7 to the engine, type 6 to the server builds before it,
 * whose goldmark lists `meta` among its block-level names), and the self-closing raw tags
 * `<script/>`, `<pre/>`, `<style/>`, `<textarea/>` and, at the top level, `<SCRIPT/>` (type 7 to
 * the engine, type 1 to those builds, whose goldmark takes `/>` after a raw name) it is the tree
 * with `<i>a</i>` with its first HTML node's value replaced and the nodes after it removed. Each
 * writer must write exactly the markdown of its row, the two the same bytes, and the headless
 * engine must read that back as the tree. A bullet list writes back with remark's `*`.
 *
 * Then the paragraph of the text `x`, a hard break and `<meta\ta="b">` or `<div>`, each of them
 * under one mark: emphasis, strong, strikethrough or a link. Only a person's mark command puts a
 * mark on an html node, in the live editor: the headless engine puts none there, and every import
 * takes it off (`src/editor/schema/leaf-marks.ts`). The mark's closing follows the HTML on its
 * line, where neither the engine nor goldmark opens a block on `<meta\ta="b">` (goldmark's type 7
 * takes nothing but spaces after the tag), so both writers write it at the line's start, and `<div>`,
 * on which a block opens whatever follows it, four spaces in. Each writer must write exactly the
 * markdown of its row, and the headless engine must read that back as the tree with the marks off
 * its leaves.
 *
 * Then a paragraph of the text `x`, a hard break and, on the line it opens, inline HTML whose
 * second line is a table's delimiter row, after text under emphasis, strong, strikethrough, a link
 * or inline code, after a pipe written as it is or opening the line, inside one of those marks
 * after other text, and inside one of them over `x` and the hard break, at the top level, in a
 * bullet list item and in a quote. Each writer must write exactly the markdown of its row: where
 * the delimiter row would make a table of the line above as written, the pipes of that line's text
 * escaped, so the row stands bare, and where the writer is not shown that line, the row four
 * columns in. The headless engine must read that back as the tree with the marks off its leaves,
 * the row four columns in with one of its spaces; it must read the server's earlier writing of the
 * rows under a mark on text, which wrote each later line bare, back exactly. And inline HTML
 * holding a line feed on a line no hard break node opens, after text, after a soft line break and
 * after a line feed in text, which each writer must write as it is.
 *
 * Then a heading of level 1 and one of level 2, each holding the text `x`, a hard break and
 * `<div>`, `<meta\ta="b">` or HTML whose second line is `- y`: remark writes such a heading setext,
 * its lines as a paragraph's, so both writers judge the line the break opens and each later line of
 * the HTML as in a paragraph. Each must write exactly the markdown of its row, and the headless
 * engine must read that and the server's earlier writing back as the tree, the HTML's later line
 * with its one space. Then a heading of level 3 at the top level and in a quote, and a table cell,
 * each holding the text `x`, a hard break and `<div>` or HTML whose second line is `- y`: there
 * neither writer judges the line the break opens or a later line of the HTML, and each must write
 * exactly the markdown of its row, the HTML as it is.
 *
 * The last tests hold both writers to every row of pmdoc's golden grid
 * (`testdata/hard-break-before-html-grid.json`), which holds the server's earlier writer's bytes,
 * and the browser editor's earlier writers' where they differ: the two writers must write each row
 * alike, the headless engine must read that writing back as the golden's tree for it and read each
 * earlier writing back as the golden gives, and each writer's second writing of a value holding a
 * line feed must be its first where the golden says so (`fixedPoint`), but in a container where a
 * later line no text keeps in the paragraph (`asHeld`), whose rows hold the two writers only to
 * writing alike.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

/** `node` without the block ids, which each parse mints afresh. */
function withoutBlockIds(node: DocumentJSON): DocumentJSON {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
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
    ["<i>a</i>", "after a backslash at the top level", "x\\\\\\\n<i>a</i>\n"],
    ["<!-- c -->", "after a backslash at the top level", "x\\\\\\\n    <!-- c -->\n"],
    ["<div>", "after a backslash at the top level", "x\\\\\\\n    <div>\n"],
    ["y", "after a backslash at the top level", "x\\\\\\\ny\n"],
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

    // The headless engine's writer, then the live editor's. `setDocumentJSON` takes the marks off
    // each inline leaf, as every import does, so the tree reaches the live editor's view in a
    // transaction of its own, which keeps them.
    expect(engine.serializeMarkdown(doc)).toBe(written);
    let live: string | undefined;
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const { state } = view;
        const content = documentFromJSON(state.schema, tree).content;
        view.dispatch(state.tr.replaceWith(0, state.doc.content.size, content));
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

/** Both writers' writing of `tree` in the headless engine and in the live editor, which takes the
 *  tree in a transaction of its own: `setDocumentJSON` takes the marks off each inline leaf, as
 *  every import does. */
async function bothWritings(
  engine: HeadlessProofEditor,
  tree: DocumentJSON
): Promise<readonly [headless: string, live: string | undefined]> {
  const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, tree));
  let live: string | undefined;
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      const { state } = view;
      const content = documentFromJSON(state.schema, tree).content;
      view.dispatch(state.tr.replaceWith(0, state.doc.content.size, content));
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
 * Each row: its name, the paragraph's content, what both writers write at the top level, and the
 * HTML value the engine reads that back with. Each holds the text `x`, a hard break and, on the
 * line it opens, inline HTML whose second line is a table's delimiter row, judged after the line
 * above as written, the text and the marks before the HTML included: under emphasis, strong,
 * strikethrough, a link or inline code that stands before the HTML, and after a pipe that stands
 * as it is or opens the line. Where the line holds two cells, as the row does, the writers escape
 * each pipe of its text, so it holds one and the row stands bare; a pipe opening the line is
 * escaped either way, and divides no cells. Where a mark holds the HTML after other text on its
 * line, the writers are not shown that line, so the delimiter row right after the value's first
 * line goes four columns in whatever stands before the HTML. And where a mark holds the text `x`,
 * the hard break and the HTML, the HTML's first line ends a head row of two cells: at the top
 * level the delimiter row goes four columns in, and in a list item or a quote it is written
 * lazily, with no prefix (`lazy`), where it reads back as the value holds it.
 */
const markRows: (readonly [
  name: string,
  content: readonly DocumentJSON[],
  written: string,
  read: string,
  lazy?: string,
])[] = [];
for (const [mark, a] of marks) {
  markRows.push(
    [
      `after ${mark.type} on a head row of two cells`,
      [textNode("x"), breakNode, textNode("a", mark), textNode(" | b "), htmlNode(delimiterHtml)],
      `x\\\n${a} \\| b <span a="b\n|-|-|\nc">\n`,
      delimiterHtml,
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
    'x\\\na \\| b <span a="b\n|-|-|\nc">\n',
    delimiterHtml,
  ],
  [
    "after a pipe opening the line, on a head row of one cell",
    [textNode("x"), breakNode, textNode("| b "), htmlNode(delimiterHtml)],
    'x\\\n\\| b <span a="b\n|-|-|\nc">\n',
    delimiterHtml,
  ],
  [
    "after a pipe opening the line, on a head row of two cells",
    [textNode("x"), breakNode, textNode("| a | b "), htmlNode(delimiterHtml)],
    'x\\\n\\| a \\| b <span a="b\n|-|-|\nc">\n',
    delimiterHtml,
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
      '<span a="|b|\n|-|-|\nc">',
    ]
  );
}

for (const [name, content, written, read, lazy] of markRows) {
  for (const where of ["at the top level", "in a bullet list item", "in a quote"] as const) {
    test(`both writers judge a delimiter row in HTML on a hard break's line ${name} ${where}`, async () => {
      const engine = await createHeadlessProof();
      const tree = rowTree(engine, where, content);
      const [headless, live] = await bothWritings(engine, tree);
      const contained = where === "at the top level" ? undefined : lazy;
      // A lazy line stands with no container's prefix: the top-level writing's line four columns
      // in, written bare.
      const want =
        contained === undefined
          ? writtenIn(where, written)
          : writtenIn(where, written).replace(/^(?:\* |> | {2})? {4}(\S)/m, "$1");
      expect(headless).toBe(want);
      expect(live).toBe(want);
      const wanted = withoutBlockIds(
        withoutLeafMarks(
          documentFromJSON(engine.schema, withHtml(tree, contained ?? read))
        ).toJSON() as DocumentJSON
      );
      expect(withoutBlockIds(engine.parseMarkdown(want).toJSON() as DocumentJSON)).toEqual(wanted);
    });
  }
}

// The server's earlier writing of the rows above whose marks stand on text alone, in a bullet list
// item and in a quote, which `TestADelimiterRowInHTMLOnAHardBreaksLineIsJudgedAfterTheMarkedTextAsWritten`
// in packages/envoy/internal/dispatch/pmdoc pins: each later line bare, which continues the
// paragraph lazily, where no delimiter row stands. The engine must read it back as the tree.
for (const [mark, a] of marks) {
  for (const after of [" | b ", " b "]) {
    for (const where of ["in a bullet list item", "in a quote"] as const) {
      test(`the engine reads the earlier writing of a delimiter row in HTML after ${mark.type} and ${JSON.stringify(after)} ${where}`, async () => {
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
 * what both writers write, the HTML the headless engine reads that back with, and what the server
 * stored before. remark writes a heading of level 1 or 2 holding a break setext, its lines as a
 * paragraph's, so both writers judge the line the break opens and each later line of the HTML as
 * in a paragraph (`htmlOnBreakLines` in src/hard-break-before-html.ts): the break is a backslash
 * and a line ending; `<div>`, which opens a block of HTML at the start of a line, goes four columns
 * in; `<meta\ta="b">`, a complete tag, stays at the line's start; and the second line of HTML
 * whose second line, `- y`, opens a list at a line's start goes four columns in, the line after it
 * bare. remark's underline is as long as the heading's last line. The engine reads both writings
 * back as the tree, the span's second line with the one space it keeps of the four.
 * `TestBothWritersKeepAHardBreakBeforeInlineHTMLInASetextHeadingAsInAParagraph` in
 * packages/envoy/internal/dispatch/pmdoc pins the same bytes.
 */
const setextRows: readonly (readonly [
  level: 1 | 2,
  html: string,
  written: string,
  read: string,
  stored: string,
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

for (const [level, html, written, read, stored] of setextRows) {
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
    for (const markdown of [written, stored]) {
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

/** Inline nodes of the grid, as its golden holds them. */
type GridNodes = readonly DocumentJSON[];

/** pmdoc's golden grid: each container's tree, whose first paragraph holds the text `x` and a hard
 *  break; the html node, whose value each value's HTML replaces; each ending's nodes, which follow
 *  the HTML, with the nodes the engine reads the server's earlier writing of them back as where
 *  those are otherwise (`read`), and the browser editor's earlier writing where those are not
 *  `read`'s (`editorRead`), an html node among them holding the value's HTML again; and each
 *  value's HTML and ending (an index of `endings`), which follow the break there to make a row's
 *  tree, with the server's earlier writing of that tree in each container, in the order of
 *  `containers`, and the browser editor's earlier writing where it differs in one of them
 *  (`editor`), each writing a bullet list's marker as `-`. `engineHTML` is the HTML the engine
 *  reads the server's earlier writing back as where that is not the value's, and
 *  `editorEngineHTML` the HTML it reads the browser editor's earlier writing back as where that is
 *  not `engineHTML`'s, each once for every container or one in each (`GridHTML`): a later line
 *  written without its leading whitespace reads without it, and one written four columns in reads
 *  with one space. `asHeld` marks where a later line of the value no text keeps in the paragraph,
 *  in every container or in each; `unresolved` where a writing reads back with a space the value
 *  does not hold; and `fixedPoint` a value whose rows elsewhere hold each writer's second writing
 *  of what the engine reads back to its first. */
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
    readonly unresolved?: true | readonly boolean[];
    readonly fixedPoint?: true;
  }[];
};

/** An HTML value of the grid, once for every container or one in each, in their order. */
type GridHTML = string | readonly string[];

/** A row: its name, input tree, the golden's earlier writings with the trees the engine reads them
 *  back as (`markdown` and `read`, `editor` and `editorBytesRead`), the tree each writer's writing
 *  must read back as (`editorRead`: the HTML the row's tree holds, and what follows it as the
 *  browser editor writes it), or where the golden records that main's server writing lost some of
 *  the HTML, that loss (`mainLost`: the HTML as main read it back, which no writer is held to
 *  improve on), whether each writer's second writing must be its first (`fixedPoint`, which the
 *  golden's `fixedPoint` gives where the row's value is not held), and whether the row is not read
 *  back: a later line no text holds (`asHeld`), or a space its HTML does not hold (`unresolved`). */
type GridRow = {
  readonly name: string;
  readonly tree: DocumentJSON;
  readonly markdown: string;
  readonly read: DocumentJSON;
  readonly editor: string;
  readonly editorBytesRead: DocumentJSON;
  readonly editorRead: DocumentJSON;
  readonly mainLost: DocumentJSON | undefined;
  readonly fixedPoint: boolean;
  readonly unread: boolean;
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
    const inContainer = (values: GridHTML | undefined): string | undefined =>
      typeof values === "string" ? values : values?.[index];
    const engine = inContainer(value.engineHTML) ?? value.html;
    const engineHtml = { ...html, attrs: { ...html.attrs, value: engine } };
    const editorEngineHtml = {
      ...html,
      attrs: { ...html.attrs, value: inContainer(value.editorEngineHTML) ?? engine },
    };
    const read = withValue(ending.read ?? ending.after, engineHtml);
    const editorAfter = ending.editorRead ?? ending.read ?? ending.after;
    const flag = (marked: true | readonly boolean[] | undefined): boolean =>
      typeof marked === "object" ? marked[index] === true : marked === true;
    const held = flag(value.asHeld);
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      tree: withParagraph(container.tree, (content) => [...content, html, ...after]),
      markdown,
      read: withParagraph(container.tree, (content) => [...content, engineHtml, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorBytesRead: withParagraph(container.tree, (content) => [
        ...content,
        editorEngineHtml,
        ...withValue(editorAfter, editorEngineHtml),
      ]),
      editorRead: withParagraph(container.tree, (content) => [
        ...content,
        html,
        ...withValue(editorAfter, html),
      ]),
      mainLost:
        engine === value.html
          ? undefined
          : withParagraph(container.tree, (content) => [
              ...content,
              engineHtml,
              ...withValue(editorAfter, engineHtml),
            ]),
      fixedPoint: value.fixedPoint === true && !held,
      unread: held || flag(value.unresolved),
    };
  });
});

/** A quote's paragraph whose HTML after a hard break holds, on a later line, a line the strict
 *  read refuses as a directive there (`refusedAsDirective`), which the writer indents past any
 *  block, then a line it judges after that indented line. */
const QUOTED_DIRECTIVE_LINE: DocumentJSON = {
  type: "doc",
  content: [
    {
      type: "blockquote",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: "a" },
            { type: "hardbreak" },
            { type: "html", attrs: { value: "<b>\n:::x\ny</b>" } },
          ],
        },
      ],
    },
  ],
};

test("a strict engine writes HTML whose later line follows a line read as a directive, as an engine with no block schema writes it", async () => {
  // The writer asks where the paragraph ends after `    :::x`: the strict typed-block step would
  // refuse that line, but it decides no paragraph's end, so the writer's probe reads without it.
  const strict = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const plain = await createHeadlessProof();
  const written = plain.serializeMarkdown(documentFromJSON(plain.schema, QUOTED_DIRECTIVE_LINE));
  expect(written).toBe("> a\\\n> <b>\n>     :::x\n> y</b>\n");
  expect(strict.serializeMarkdown(documentFromJSON(strict.schema, QUOTED_DIRECTIVE_LINE))).toBe(
    written
  );
});

/** How many of the grid's rows each test below writes: the chunks keep each test well under the
 *  command's `--timeout`, where the whole grid in one test would not be. */
const GRID_CHUNK = 500;

describe("the hard break grid", () => {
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

  for (let start = 0; start < grid.length; start += GRID_CHUNK) {
    const rows = grid.slice(start, start + GRID_CHUNK);
    test(`both writers agree on rows ${start + 1} to ${start + rows.length}, and the engine keeps their readings and the golden's readings`, () => {
      const mismatches: string[] = [];
      for (const row of rows) {
        const tree = documentFromJSON(engine.schema, row.tree);
        live.setDocumentJSON(row.tree);
        const headless = engine.serializeMarkdown(tree);
        const liveMarkdown = live.getMarkdown();
        if (headless !== liveMarkdown) {
          mismatches.push(
            `${row.name}: the headless engine writes ${JSON.stringify(headless)}, the live editor writes ${JSON.stringify(liveMarkdown)}`
          );
        }
        const readings: (readonly [source: string, markdown: string, ...want: DocumentJSON[]])[] =
          [];
        if (!row.unread) {
          readings.push(["the golden's server bytes", row.markdown, row.read]);
          if (row.editor !== row.markdown) {
            readings.push(["the golden's editor bytes", row.editor, row.editorBytesRead]);
          }
          const wanted =
            row.mainLost === undefined ? [row.editorRead] : [row.editorRead, row.mainLost];
          readings.push(["the headless engine's writing", headless, ...wanted]);
          if (liveMarkdown !== headless) {
            readings.push(["the live editor's writing", liveMarkdown, ...wanted]);
          }
        }
        for (const [writer, markdown] of [
          ["the headless engine", headless],
          ["the live editor", liveMarkdown],
        ] as const) {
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
        for (const [source, markdown, ...wants] of readings) {
          const read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
          const matches = wants.some((want) =>
            Bun.deepEquals(
              read,
              withoutBlockIds(documentFromJSON(engine.schema, want).toJSON() as DocumentJSON)
            )
          );
          if (!matches) {
            mismatches.push(
              `${row.name}: the engine reads ${source} ${JSON.stringify(markdown)} as ${JSON.stringify(read)}`
            );
          }
        }
      }
      expect(mismatches).toEqual([]);
    });
  }
});
