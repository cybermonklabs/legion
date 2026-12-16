/**
 * The reading the list keys of Dispatch's textareas plan in, read as that consumer reads it:
 * `fromMarkdown` with `@legion/proof-editor/textarea-block-reading`'s extensions. The first rows
 * hold the boundaries the reading keeps; the last hold the editor's syntax it reads as CommonMark
 * does.
 */

import { expect, test } from "bun:test";
import { TEXTAREA_BLOCK_EXTENSIONS } from "@legion/proof-editor/textarea-block-reading";
import { fromMarkdown } from "mdast-util-from-markdown";

/** The part of an mdast node the rows read. */
interface MdastNode {
  type: string;
  url?: string;
  position?: { start: { offset?: number }; end: { offset?: number } };
  children?: MdastNode[];
}

/**
 * The blocks of `text` as the box reads them, one node after another: a node's type, its address
 * where it has one, then its nodes in brackets or, where it holds none, the source it stands on.
 * A `?` after the type marks a node with no place in the source.
 */
function outline(text: string): string {
  const write = (node: MdastNode): string => {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    const placed = start !== undefined && end !== undefined;
    const address = node.url === undefined ? "" : `<${node.url}>`;
    const head = `${node.type}${placed ? "" : "?"}${address}`;
    if (node.children !== undefined) return `${head}(${node.children.map(write).join(" ")})`;
    return placed ? `${head}${JSON.stringify(text.slice(start, end))}` : head;
  };
  const root = fromMarkdown(text, TEXTAREA_BLOCK_EXTENSIONS) as MdastNode;
  return (root.children ?? []).map(write).join(" ");
}

const KEPT: readonly (readonly [name: string, text: string, reading: string])[] = [
  [
    "yaml front matter at the text's start is one block, whose `- a` lines are no items",
    "---\ntags:\n- a\n---\n- b",
    'yaml"---\\ntags:\\n- a\\n---" list(listItem(paragraph(text"b")))',
  ],
  [
    "a fence later in the text opens no front matter, so the lines after it read as CommonMark reads them",
    "a\n\n---\ntags:\n- a\n---",
    'paragraph(text"a") thematicBreak"---" paragraph(text"tags:") list(listItem(paragraph(text"a"))) thematicBreak"---"',
  ],
  [
    "a footnote's definition holds the list indented under it, and its label is a reference to it",
    "- a [^1]\n\n[^1]: n\n\n    - b",
    'list(listItem(paragraph(text"a " footnoteReference"[^1]"))) footnoteDefinition(paragraph(text"n") list(listItem(paragraph(text"b"))))',
  ],
  [
    "a table's rows end the words of the item above them, and the next marker ends the table",
    "- a\n  | x |\n  | - |\n  | 1 |\n- b",
    'list(listItem(paragraph(text"a") table(tableRow(tableCell(text"x")) tableRow(tableCell(text"1")))) listItem(paragraph(text"b")))',
  ],
  [
    "a table takes the line after its rows as a row, up to the next block",
    "| x |\n| - |\nmore\n- b",
    'table(tableRow(tableCell(text"x")) tableRow(tableCell(text"more"))) list(listItem(paragraph(text"b")))',
  ],
  [
    "strikethrough with two tildes or one is a mark of an item's words",
    "- ~~gone~~ kept ~one~",
    'list(listItem(paragraph(delete(text"gone") text" kept " delete(text"one"))))',
  ],
  [
    "a bare web address, www address or email is one link in an item's words, without the punctuation after it",
    "- see https://x.y/a, www.x.y and a@b.co.",
    'list(listItem(paragraph(text"see " link<https://x.y/a>(text"https://x.y/a") text", " link<http://www.x.y>(text"www.x.y") text" and " link<mailto:a@b.co>(text"a@b.co") text".")))',
  ],
  [
    "an address the parse does not read is words in their place, with no link found after the parse",
    "- «www.x.y»",
    'list(listItem(paragraph(text"«www.x.y»")))',
  ],
];

const READ_AS_COMMONMARK: readonly (readonly [name: string, text: string, reading: string])[] = [
  [
    "a container directive's fences read as words of the items before them",
    "- a\n:::note\n- b\n:::",
    'list(listItem(paragraph(text"a\\n:::note")) listItem(paragraph(text"b\\n:::")))',
  ],
  [
    "a task's box is the first words of its item",
    "- [ ] a\n- [x] b",
    'list(listItem(paragraph(text"[ ] a")) listItem(paragraph(text"[x] b")))',
  ],
];

for (const [name, text, reading] of KEPT) {
  test(`the box reads: ${name}`, () => {
    expect(outline(text)).toBe(reading);
  });
}

for (const [name, text, reading] of READ_AS_COMMONMARK) {
  test(`the box reads the editor's syntax as CommonMark does: ${name}`, () => {
    expect(outline(text)).toBe(reading);
  });
}
