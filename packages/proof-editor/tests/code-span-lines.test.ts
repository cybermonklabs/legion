/**
 * How the editor writes a code span's line endings. A line ending before a line matched by the
 * writer's `atBreak` patterns is written as a space, a CRLF as one space, and the span reads back
 * in its paragraph and its containers with a space at each matched line ending. The span's closing
 * fence counts as text of a last line of spaces and tabs, which the backtick pattern matches.
 * mdast-util-to-markdown's `inlineCode` scan skipped a line whose line ending a match took as
 * the character after its marker, and a line right after a CRLF it made one space; the root patch
 * of `mdast-util-to-markdown@2.1.2` decides each line ending from the last back instead, as Go's
 * renderer does (`codeSpanAsWritten`, `packages/envoy/internal/dispatch/pmdoc/code_span_lines.go`).
 *
 * Each round-trip row is written as the bytes Go's `TestCodeSpanUnsafeLinesRoundTrip` holds its
 * renderer to, and reads back as the tree it gives, both written here as they are. Code holding a
 * blank line is written as it was before the patch, which differs from Go's bytes.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";

/**
 * `node` as nested `type[child, ...]` text: a text node is its quoted string and a node under
 * marks carries `<mark+mark>`, so a tree reads without its block ids.
 */
function outline(node: ProseMirrorNode): string {
  const marks = node.marks.map((mark) => mark.type.name).join("+");
  const under = marks === "" ? "" : `<${marks}>`;
  if (node.type.name === "text") return `${JSON.stringify(node.text)}${under}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}${under}[${children.join(", ")}]`;
}

const text = (value: string): DocumentJSON => ({ type: "text", text: value });
const code = (value: string): DocumentJSON => ({
  type: "text",
  text: value,
  marks: [{ type: "inlineCode" }],
});
const paragraph = (...content: DocumentJSON[]): DocumentJSON => ({ type: "paragraph", content });
const doc = (...content: DocumentJSON[]): DocumentJSON => ({ type: "doc", content });

const reference: DocumentJSON = { type: "footnote_reference", attrs: { label: "1" } };

const definition = (p: DocumentJSON): DocumentJSON => ({
  type: "footnote_definition",
  attrs: { label: "1" },
  content: [p],
});

const orderedList = (p: DocumentJSON): DocumentJSON => ({
  type: "ordered_list",
  attrs: { order: 1, spread: false },
  content: [
    {
      type: "list_item",
      attrs: { label: "•", listType: "bullet", spread: false, checked: null },
      content: [p],
    },
  ],
});

/**
 * A place holds the paragraph `a ` and a code span (`holding`), writes that paragraph's line where
 * it stands (`written`), and outlines the tree around the paragraph's outline (`tree`).
 */
interface Place {
  readonly name: string;
  readonly holding: (paragraph: DocumentJSON) => DocumentJSON;
  readonly written: (line: string) => string;
  readonly tree: (paragraph: string) => string;
}

const topLevel: Place = {
  name: "at the top level",
  holding: (p) => doc(p),
  written: (line) => `${line}\n`,
  tree: (p) => `doc[${p}]`,
};

const quoted: Place = {
  name: "in a quote",
  holding: (p) => doc({ type: "blockquote", content: [p] }),
  written: (line) => `> ${line}\n`,
  tree: (p) => `doc[blockquote[${p}]]`,
};

const places: Place[] = [
  topLevel,
  quoted,
  {
    name: "in an ordered list item",
    holding: (p) => doc(orderedList(p)),
    written: (line) => `1. ${line}\n`,
    tree: (p) => `doc[ordered_list[list_item[${p}]]]`,
  },
  {
    name: "in a footnote definition",
    holding: (p) => doc(paragraph(text("x"), reference), definition(p)),
    written: (line) => `x[^1]\n\n[^1]: ${line}\n`,
    tree: (p) => `doc[paragraph["x", footnote_reference[]], footnote_definition[${p}]]`,
  },
];

/** A code span's text, the paragraph's line it is written as, and the code's text it reads as. */
type Row = [name: string, value: string, line: string, reads: string];

const everywhere: Row[] = [
  ["a heading's marker", "b\n# c", "a `b # c`", "b # c"],
  ["a list item's marker", "b\n- c", "a `b - c`", "b - c"],
  // The closing fence of three backticks, after the padding space, is the line after the last
  // line ending, and would open a fenced code block there.
  ["a backtick and two backticks before a last line ending", "`a``\n", "a ``` `a``  ```", "`a`` "],
  ["a backtick and two backticks before a last CRLF", "`a``\r\n", "a ``` `a``  ```", "`a`` "],
];

// A tab is content, not a space: both writers add one padding space at each end, and both
// readers remove it after the line endings become spaces.
const padded: Row[] = [
  ["a line ending, a tab and a space", "\n\t ", "a `  \t  `", " \t "],
  ["a CRLF, a tab and a space", "\r\n\t ", "a `  \t  `", " \t "],
  ["a space, a tab and a line ending", " \t\n", "a `  \t  `", " \t "],
  ["a space, a tab and a carriage return", " \t\r", "a `  \t  `", " \t "],
  ["a space, a tab and a CRLF", " \t\r\n", "a `  \t  `", " \t "],
  ["a space, a tab and a space", " \t ", "a `  \t  `", " \t "],
];

const inAQuote: Row[] = [
  // The line ending after `-` is the character after the first `-`, and each line is joined.
  ["a marker's own line ending before another marker", "a\n-\n- c", "a `a - - c`", "a - - c"],
  // The CRLF before `#` is one space, and the line after it is joined too.
  ["a CRLF before two markers", "a\r\n#\n# c", "a `a # # c`", "a # # c"],
];

const atTheTopLevel: Row[] = [
  ["a number sign before text", "b\n#not-a-heading", "a `b #not-a-heading`", "b #not-a-heading"],
  ["a marker after spaces and a tab", "b\n \t# c", "a `b  \t# c`", "b  \t# c"],
  ["a marker after a CRLF", "b\r\n# c", "a `b # c`", "b # c"],
  ["an asterisk whose line ending follows it", "b\n*\n* c", "a `b * * c`", "b * * c"],
  ["a pipe whose own line ending is joined", "b\n|\n| c", "a `b | | c`", "b | | c"],
  ["a number and a parenthesis", "b\n10) c", "a `b 10) c`", "b 10) c"],
  ["a number and a dot ending the code", "b\n1.", "a `b 1.`", "b 1."],
  // The closing fence of one backtick is the line after the last line ending.
  ["a last line ending", "a\n", "a `a `", "a "],
  ["a tag", "b\n<i>\nc", "a `b <i>\nc`", "b <i>\nc"],
  // The space written inside the padded fence is the character after the last `-`.
  ["a dash ending padded code", "`b\n-", "a `` `b - ``", "`b -"],
  // Lines no pattern matches keep their line endings.
  ["a line of text", "b\nc", "a `b\nc`", "b\nc"],
  ["a dash before a letter", "b\n-c", "a `b\n-c`", "b\n-c"],
  ["a number and a dot before a letter", "b\n1.c", "a `b\n1.c`", "b\n1.c"],
];

const roundTrips: [Place, Row][] = [
  ...places.flatMap((place) => everywhere.map((row): [Place, Row] => [place, row])),
  ...[topLevel, quoted].flatMap((place) => padded.map((row): [Place, Row] => [place, row])),
  ...inAQuote.map((row): [Place, Row] => [quoted, row]),
  ...atTheTopLevel.map((row): [Place, Row] => [topLevel, row]),
];

const proof = await createHeadlessProof();

for (const [place, [name, value, line, reads]] of roundTrips) {
  test(`${place.name}: ${name}`, () => {
    const tree = place.holding(paragraph(text("a "), code(value)));
    const written = proof.serializeMarkdown(documentFromJSON(proof.schema, tree));
    expect(written).toBe(place.written(line));
    const read = `paragraph["a ", ${JSON.stringify(reads)}<inlineCode>]`;
    expect(outline(proof.parseMarkdown(written))).toBe(place.tree(read));
  });
}

/**
 * Code holding a blank line is written as it was before the patch: the scan joins what it joined
 * before, and a later line is written behind the quote's prefix.
 */
const blankLines: [name: string, value: string, written: string][] = [
  ["text", "b\n\nc", "> a `b\n>\n> c`\n"],
  ["a heading's marker", "b\n\n# c", "> a `b\n>  # c`\n"],
  ["a tag", "b\n\n<b>\nc", "> a `b\n>  <b>\n> c`\n"],
];

for (const [name, value, written] of blankLines) {
  test(`in a quote: a blank line before ${name}`, () => {
    const tree = quoted.holding(paragraph(text("a "), code(value)));
    expect(proof.serializeMarkdown(documentFromJSON(proof.schema, tree))).toBe(written);
  });
}
