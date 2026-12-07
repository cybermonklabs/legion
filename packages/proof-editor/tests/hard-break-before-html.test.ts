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
 * The last tests hold both writers to Go's writing of every row of the grid Go's test of the rule
 * writes (`TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine`, in
 * packages/envoy/internal/dispatch/pmdoc), or to the writing that test gives for them where they
 * spell the row otherwise than Go (a soft line break, a line feed in text, a later line of the
 * HTML, a delimiter row after HTML four spaces in), the headless engine to reading each writing
 * back as that test gives, and each writer's second writing of a value holding a line feed to its
 * first, but for a value no text keeps in the paragraph, whose rows hold only each writer's
 * writing.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "../src/document-json";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { BLOCK_ID_ATTR, createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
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

/** Each row: what stands before the HTML `<span a="` + `|-|-|` + `c">` on its line, the HTML the
 *  engine reads back, and what both writers write. The line the HTML starts on is the head row of
 *  the delimiter row under it, text before the HTML and the marks around that text included, so
 *  the delimiter row goes four columns in where that line holds two cells and stays where it
 *  holds one. */
const headRowRows: readonly (readonly [
  before: readonly DocumentJSON[],
  read: string,
  written: string,
])[] = [
  [[{ type: "text", text: "a|b " }], '<span a="\n |-|-|\nc">', 'a|b <span a="\n    |-|-|\nc">\n'],
  [[{ type: "text", text: "a " }], '<span a="\n|-|-|\nc">', 'a <span a="\n|-|-|\nc">\n'],
  [
    [
      { type: "text", text: "x" },
      { type: "text", text: "a|b", marks: [{ type: "emphasis" }] },
      { type: "text", text: " " },
    ],
    '<span a="\n |-|-|\nc">',
    'x*a|b* <span a="\n    |-|-|\nc">\n',
  ],
];

for (const [before, read, written] of headRowRows) {
  test(`both writers judge a delimiter row in HTML after ${JSON.stringify(written.split("<")[0])} on its first line`, async () => {
    const engine = await createHeadlessProof();
    const tree: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [...before, { type: "html", attrs: { value: '<span a="\n|-|-|\nc">' } }],
        },
      ],
    };

    // The headless engine's writer, then the live editor's, given the tree in a transaction of its
    // own, as above.
    expect(engine.serializeMarkdown(documentFromJSON(engine.schema, tree))).toBe(written);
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
      withoutBlockIds(
        documentFromJSON(engine.schema, withHtml(tree, read)).toJSON() as DocumentJSON
      )
    );
  });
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
 *  columns in reads with one space. `asHeld` marks a value a later line of which no text keeps in
 *  the paragraph, whose rows hold only each writer's writing. */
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
    readonly asHeld?: true;
  }[];
};

/** An HTML value of the grid, once for every container or one in each, in their order. */
type GridHTML = string | readonly string[];

/** A row: its name, container, input tree, each writer's bytes and their engine readings.
 *  Fixed-point rows exclude soft breaks and text line feeds, whose spellings differ for reasons
 *  unrelated to HTML, and values no text holds (`asHeld`), which no reader reads back. */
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

/** `node` with `after` following the content of its first paragraph, which each container's first
 *  child holds. */
function withAfter(node: DocumentJSON, after: GridNodes): DocumentJSON {
  if (node.type === "paragraph") return { ...node, content: [...(node.content ?? []), ...after] };
  const [first, ...rest] = node.content ?? [];
  if (first === undefined) throw new Error(`the grid's ${node.type} holds no paragraph`);
  return { ...node, content: [withAfter(first, after), ...rest] };
}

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
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      bulleted: container.name === "in a bullet list item",
      tree: withAfter(container.tree, [html, ...after]),
      markdown,
      read: withAfter(container.tree, [engineHtml, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorRead: withAfter(container.tree, [editorEngineHtml, ...editorRead]),
      fixedPoint:
        value.html.includes("\n") && ![3, 4].includes(value.ending ?? 0) && value.asHeld !== true,
      asHeld: value.asHeld === true,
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
