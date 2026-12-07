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
 * The last tests hold both writers to Go's writing of every row of the grid Go's test of the rule
 * writes (`TestAHardBreakBeforeInlineHTMLIsIndentedExactlyWhereGoRefusesTheLine`, in
 * packages/envoy/internal/dispatch/pmdoc), or to the writing that test gives for them where they
 * spell the row otherwise than Go (a soft line break, a line feed in text, a later line of the
 * HTML), and the headless engine to reading each writing back as Go's reader does.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { type DocumentJSON, documentFromJSON } from "../src/document-json";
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

/** Inline nodes of the grid, as Go's test writes them. */
type GridNodes = readonly DocumentJSON[];

/** The grid as Go's test writes it: each container's tree, whose first paragraph holds the text
 *  `x` and a hard break; the html node, whose value each value's HTML replaces; each ending's
 *  nodes, which follow the HTML, with the nodes both readers read Go's writing of them back as
 *  where those are otherwise (`read`), and this package's writers' where those are not `read`'s
 *  (`editorRead`); and each value's HTML and ending (an index of `endings`), which follow the
 *  break there to make a row's tree, with Go's writing of that tree in each container, in the
 *  order of `containers`, and this package's writers' where they write it otherwise in one of them
 *  (`editor`, with Go's `-` for a bullet list's `*`). */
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
  }[];
};

/** A row of the grid: its name, whether its paragraph stands in a bullet list item, its tree as Go
 *  reads it (block ids and all), Go's writing of that tree and the tree both readers read that
 *  writing back as, and this package's writers' writing and the tree both readers read that back
 *  as. */
type GridRow = {
  readonly name: string;
  readonly bulleted: boolean;
  readonly tree: DocumentJSON;
  readonly markdown: string;
  readonly read: DocumentJSON;
  readonly editor: string;
  readonly editorRead: DocumentJSON;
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
  const read = ending.read ?? ending.after;
  return gridContainers.map((container, index) => {
    const markdown = value.markdown[index] ?? "";
    return {
      name: `${JSON.stringify(value.html)} ${ending.name === "" ? "" : `${ending.name} `}${container.name}`,
      bulleted: container.name === "in a bullet list item",
      tree: withAfter(container.tree, [html, ...ending.after]),
      markdown,
      read: withAfter(container.tree, [html, ...read]),
      editor: value.editor?.[index] ?? markdown,
      editorRead: withAfter(container.tree, [html, ...(ending.editorRead ?? read)]),
    };
  });
});

/** How many of the grid's rows each test below writes: the whole grid takes some seconds, and each
 *  test keeps well inside Bun's default guard. */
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
        }
        // Go's writing, and this package's writers' where it is otherwise.
        const readings: (readonly [markdown: string, want: DocumentJSON])[] = [
          [row.markdown, row.read],
        ];
        if (row.editor !== row.markdown) readings.push([written, row.editorRead]);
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
