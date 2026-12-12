/**
 * The line a code span's later line opens, as the editor writes it around the span. Both readers
 * refuse a paragraph's later line that opens a text directive (`:` and a name) and holds a `{`
 * (`unsupportedDirectiveReason` in `src/block-schema.ts`, `paragraphDirectiveReason` in
 * `packages/envoy/internal/dispatch/pmdoc/directive.go`), and each reads that line to the next
 * `\n` of the markdown, on past the span's closing backticks. So the editor writes the line ending
 * before such a line as a space where the line it writes holds a `{`: past the closing of an
 * emphasis, a strong run, a strikethrough or a link around the span, a link's destination and title
 * among it, past a later code span whose own line ending it writes as a space, and past a CR alone,
 * which ends no line to either reader; and nowhere past a line ending it keeps, of text, of a hard
 * break or of a later code span (the root patch of `mdast-util-to-markdown@2.1.2`). Each row writes
 * a paragraph, holds the editor to its markdown, and reads that markdown back with the document
 * service's block schema, whose default mode refuses those lines, as the pmdoc fixture generator
 * builds the editor.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { dispatchMarkHandler } from "../src/dispatch-marks";
import {
  type DocumentJSON,
  type DocumentMarkJSON,
  documentFromJSON,
} from "../src/document-json.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { proofMarkHandler } from "../src/proof-mark-writer";
import { serverBlockSchema } from "./block-schema-fixture";

/**
 * `node` as nested `type[child, ...]` text: a text node is its quoted string and a node under
 * marks carries `<mark+mark>`, a link with its destination and title, so a tree reads without its
 * block ids.
 */
function outline(node: ProseMirrorNode): string {
  const marks = node.marks
    .map((mark) => {
      if (mark.type.name === "link") {
        return `link(${JSON.stringify(mark.attrs.href)} ${JSON.stringify(mark.attrs.title)})`;
      }
      if (mark.type.name === "proofComment" || mark.type.name === "dispatchAsk") {
        return `${mark.type.name}(${JSON.stringify(mark.attrs)})`;
      }
      return mark.type.name;
    })
    .join("+");
  const under = marks === "" ? "" : `<${marks}>`;
  if (node.type.name === "text") return `${JSON.stringify(node.text)}${under}`;
  const children: string[] = [];
  node.forEach((child) => {
    children.push(outline(child));
  });
  return `${node.type.name}${under}[${children.join(", ")}]`;
}

const text = (value: string): DocumentJSON => ({ type: "text", text: value });
const code = (value: string, ...marks: DocumentMarkJSON[]): DocumentJSON => ({
  type: "text",
  text: value,
  marks: [...marks, { type: "inlineCode" }],
});
const link = (href: string, title: string | null = null): DocumentMarkJSON => ({
  type: "link",
  attrs: { href, title },
});
const hardBreak: DocumentJSON = { type: "hardbreak" };
const page = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "doc",
  content: [{ type: "paragraph", content }],
});

interface Row {
  readonly name: string;
  /** The paragraph's content after its first text, `a `. */
  readonly content: readonly DocumentJSON[];
  readonly markdown: string;
  /** What both readers read `markdown` as, where it is not `content`. */
  readonly read?: readonly DocumentJSON[];
}

/**
 * Every code unit past ASCII but the surrogates, 63,360, in order: text holding each pair of units
 * the writer could write in a code span while it decides the span's line endings.
 */
let everyUnit = "";
for (let unit = 0x80; unit <= 0xffff; unit++) {
  if (unit < 0xd800 || unit > 0xdfff) everyUnit += String.fromCharCode(unit);
}

const comment: DocumentMarkJSON = { type: "proofComment", attrs: { id: "c1", by: "user:a" } };
const ask: DocumentMarkJSON = { type: "dispatchAsk", attrs: { id: "c1", by: "user:a" } };
const annotations = [
  {
    mark: comment,
    node: { type: "proofMark", proof: "comment" },
    opening: '<span data-proof="comment" data-id="c1" data-by="user:a">',
  },
  {
    mark: ask,
    node: { type: "dispatchMark", dispatch: "ask" },
    opening: '<span data-dispatch="ask" data-id="c1" data-by="user:a">',
  },
] as const;

const rows: readonly Row[] = [
  {
    name: "a code span in emphasis, before a brace after the emphasis, is written on one line",
    content: [code("b\n:c", { type: "emphasis" }), text(" {x}")],
    markdown: "a *`b :c`* {x}\n",
    read: [code("b :c", { type: "emphasis" }), text(" {x}")],
  },
  {
    name: "a code span in a strong run, before a brace after the run, is written on one line",
    content: [code("b\n:c", { type: "strong" }), text(" {x}")],
    markdown: "a **`b :c`** {x}\n",
    read: [code("b :c", { type: "strong" }), text(" {x}")],
  },
  {
    name: "a struck-through code span, before a brace after the strikethrough, is written on one line",
    content: [code("b\n:c", { type: "strike_through" }), text(" {x}")],
    markdown: "a ~~`b :c`~~ {x}\n",
    read: [code("b :c", { type: "strike_through" }), text(" {x}")],
  },
  {
    name: "a code span in a proofComment, before a brace after the comment, is written on one line",
    content: [code("b\n:c", comment), text(" {x}")],
    markdown: 'a <span data-proof="comment" data-id="c1" data-by="user:a">`b :c`</span> {x}\n',
    read: [code("b :c", comment), text(" {x}")],
  },
  {
    name: "a code span in a dispatchAsk, before a brace after the ask, is written on one line",
    content: [code("b\n:c", ask), text(" {x}")],
    markdown: 'a <span data-dispatch="ask" data-id="c1" data-by="user:a">`b :c`</span> {x}\n',
    read: [code("b :c", ask), text(" {x}")],
  },
  {
    name: "a code span in a link, before a brace after the link, is written on one line",
    content: [code("b\n:c", link("https://example.com/")), text(" {x}")],
    markdown: "a [`b :c`](https://example.com/) {x}\n",
    read: [code("b :c", link("https://example.com/")), text(" {x}")],
  },
  {
    name: "a code span in a link whose destination holds a brace is written on one line",
    content: [code("b\n:c", link("https://example.com/{x}"))],
    markdown: "a [`b :c`](https://example.com/{x})\n",
    read: [code("b :c", link("https://example.com/{x}"))],
  },
  {
    name: "a code span in a link whose title holds a brace is written on one line",
    content: [code("b\n:c", link("https://example.com/", "t{x}"))],
    markdown: 'a [`b :c`](https://example.com/ "t{x}")\n',
    read: [code("b :c", link("https://example.com/", "t{x}"))],
  },
  {
    name: "a code span in a link, with no brace on its line, keeps its line ending",
    content: [code("b\n:c", link("https://example.com/")), text(" x")],
    markdown: "a [`b\n:c`](https://example.com/) x\n",
  },
  {
    name: "a code span before a later code span written on one line and a brace is written on one line",
    content: [code("b\n:c"), text(" "), code("d\n# e"), text(" {x}")],
    markdown: "a `b :c` `d # e` {x}\n",
    read: [code("b :c"), text(" "), code("d # e"), text(" {x}")],
  },
  {
    name: "a code span before a later code span that keeps its line ending, then a brace, keeps its line ending",
    content: [code("b\n:c"), text(" "), code("d\ne"), text(" {x}")],
    markdown: "a `b\n:c` `d\ne` {x}\n",
  },
  {
    name: "a code span before a hard break, then a brace, keeps its line ending",
    content: [code("b\n:c"), text(" x"), hardBreak, text("y {z}")],
    markdown: "a `b\n:c` x\\\ny {z}\n",
  },
  {
    name: "a code span before text holding a line ending, then a brace, keeps its line ending",
    content: [code("b\n:c"), text(" x\ny {z}")],
    markdown: "a `b\n:c` x\ny {z}\n",
    // The default reading of a soft break is a space.
    read: [code("b\n:c"), text(" x y {z}")],
  },
  {
    name: "a code span before text holding a CR alone, then a brace, is written on one line",
    content: [code("b\n:c"), text(" x\ry {z}")],
    markdown: "a `b :c` x\ry {z}\n",
    read: [code("b :c"), text(" x\ry {z}")],
  },
  {
    name: "a code line that runs on past a CR alone to a brace after the span is written on one line",
    content: [code("b\n:c\rd"), text(" {x}")],
    markdown: "a `b :c\rd` {x}\n",
    read: [code("b :c\rd"), text(" {x}")],
  },
  {
    name: "a code line that runs on past a CR alone, with no brace on its line, keeps its line ending",
    content: [code("b\n:c\rd"), text(" x")],
    markdown: "a `b\n:c\rd` x\n",
  },
  {
    name: "text holding every code unit past ASCII keeps them, and a code span before a brace is written on one line",
    content: [text(`${everyUnit} `), code("b\n:c"), text(" {x}")],
    markdown: `a ${everyUnit} \`b :c\` {x}\n`,
    read: [text(`${everyUnit} `), code("b :c"), text(" {x}")],
  },
  ...annotations.map(
    ({ mark, opening }): Row => ({
      name: `a code span in a ${mark.type}, with no brace on its line, keeps its line ending`,
      content: [code("b\n:c", mark), text(" x")],
      markdown: `a ${opening}\`b\n:c\`</span> x\n`,
    })
  ),
];

const proof = await createHeadlessProof({ blockSchema: serverBlockSchema });

for (const row of rows) {
  test(row.name, () => {
    const written = proof.serializeMarkdown(
      documentFromJSON(proof.schema, page(text("a "), ...row.content))
    );
    expect(written).toBe(row.markdown);
    const wanted = documentFromJSON(proof.schema, page(text("a "), ...(row.read ?? row.content)));
    expect(outline(proof.parseMarkdown(written))).toBe(outline(wanted));
  });
}

for (const { mark } of annotations) {
  test(`a code span in a ${mark.type} holding a backtick run and padding reads back whole`, () => {
    const document = documentFromJSON(
      proof.schema,
      page(text("a "), code(" b``c\n:c ", mark), text(" x"))
    );
    const written = proof.serializeMarkdown(document);
    const read = proof.parseMarkdown(written);
    expect(outline(read)).toBe(outline(document));
    expect(proof.serializeMarkdown(read)).toBe(written);
  });
}

for (const { mark, node } of annotations) {
  test(`a ${mark.type} keeps nested styling and its input tree when code-span markers collide`, () => {
    const tree = {
      type: "root",
      children: [
        {
          type: "paragraph",
          children: [
            { type: "text", value: "a " },
            {
              ...node,
              attrs: mark.attrs,
              children: [
                {
                  type: "emphasis",
                  children: [
                    { type: "text", value: "left \uFDD0\uFDD1 " },
                    { type: "inlineCode", value: " b``c\n:c " },
                    { type: "text", value: " right" },
                  ],
                },
              ],
            },
            { type: "text", value: " {x}" },
          ],
        },
      ],
    };
    const before = JSON.stringify(tree);
    const writer = unified().use(remarkStringify, {
      handlers: { proofMark: proofMarkHandler, dispatchMark: dispatchMarkHandler },
    } as RemarkStringifyOptions);
    const written = writer.stringify(tree as never);
    expect(writer.stringify(tree as never)).toBe(written);
    const styling = [mark, { type: "emphasis" }];
    const wanted = documentFromJSON(
      proof.schema,
      page(
        text("a "),
        { type: "text", text: "left \uFDD0\uFDD1 ", marks: styling },
        code(" b``c :c ", ...styling),
        { type: "text", text: " right", marks: styling },
        text(" {x}")
      )
    );
    expect(outline(proof.parseMarkdown(written))).toBe(outline(wanted));
    expect(JSON.stringify(tree)).toBe(before);
  });
}

interface OpeningRow {
  readonly name: string;
  readonly template: string;
  readonly value: string;
  readonly markdown: string;
  readonly code: string;
}

// Go reads these exact browser bytes too (TestCodeSpanBrowserOpeningFencesKeepTheirParagraphs).
// Keep all line-start failures, nested containers and unchanged soft-break controls in one fixture.
const openingRows: readonly OpeningRow[] = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/code-span-opening-lines.json",
      import.meta.url
    ),
    "utf8"
  )
);

function withCodeText(node: DocumentJSON, value: string): DocumentJSON {
  return {
    ...node,
    ...((node.marks ?? []).some((mark) => mark.type === "inlineCode") ? { text: value } : {}),
    ...(node.content ? { content: node.content.map((child) => withCodeText(child, value)) } : {}),
  };
}

for (const row of openingRows) {
  test(`a line-start code fence preserves the paragraph and following blocks: ${row.name}`, () => {
    const template = proof.parseMarkdown(row.template).toJSON() as DocumentJSON;
    const source = documentFromJSON(proof.schema, withCodeText(template, row.value));
    const expected = documentFromJSON(proof.schema, withCodeText(template, row.code));
    const written = proof.serializeMarkdown(source);
    expect(written).toBe(row.markdown);
    expect(outline(proof.parseMarkdown(written))).toBe(outline(expected));
  });
}

test("a task marker already protects the code span's opening line", () => {
  const value = "b\n\u00a0``\n\u00a0`";
  const template = proof.parseMarkdown("- [ ] `probe`\n\nnext\n").toJSON() as DocumentJSON;
  const source = documentFromJSON(proof.schema, withCodeText(template, value));
  const written = proof.serializeMarkdown(source);
  expect(written).toBe("* [ ] ``` b\n  \u00a0``\n  \u00a0` ```\n\nnext\n");
  expect(outline(proof.parseMarkdown(written))).toBe(outline(source));
});

test("a task marker does not protect a code span after a hard break", () => {
  const value = "b\n\u00a0``\n\u00a0`";
  const template = proof.parseMarkdown("- [ ] x\\\n  `probe`\n\nnext\n").toJSON() as DocumentJSON;
  const source = documentFromJSON(proof.schema, withCodeText(template, value));
  const expected = documentFromJSON(proof.schema, withCodeText(template, "b \u00a0``\n\u00a0`"));
  const written = proof.serializeMarkdown(source);
  expect(written).toBe("* [ ] x\\\n  ``` b \u00a0``\n  \u00a0` ```\n\nnext\n");
  expect(outline(proof.parseMarkdown(written))).toBe(outline(expected));
});
