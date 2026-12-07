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
 * `<!-- c -->` (type 2), `<div>` (type 6) and the `meta` tags `<meta>` and, at the top level,
 * `<META>` and `<meta name="a">` (type 7 to the headless engine, type 6 to the Go reader, whose
 * goldmark lists `meta` among its block-level names) it is the tree with `<i>a</i>` with its
 * first HTML node's value replaced and the nodes after it removed. Each writer must write exactly
 * the markdown of its row, the two the same bytes, and the headless engine must read that back as
 * the tree. A bullet list writes back with remark's `*`.
 */

import { expect, test } from "bun:test";

import type { DocumentJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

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
    // A self-closing tag of a raw name is a complete tag (type 7) to the headless engine, but Go's
    // reader, which keeps goldmark's block parser, opens a block of type 1 on it and refuses it.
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
