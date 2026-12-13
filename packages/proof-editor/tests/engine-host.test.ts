/**
 * The engine host (`src/engine-host.ts`) answers as the headless engine it is built over.
 *
 * Every file of pmdoc's corpus reads through the host to the document `createHeadlessProof`'s own
 * parse builds, with ids minted and with none, and that document writes through the host to the
 * bytes `serializeMarkdown` writes, so tracking where each block stands changes nothing the writer
 * writes. Each answer's blocks lie inside the Markdown in document order, a read's for the blocks
 * that hold a place in it, a write's for every block but unidentified descendants of a table.
 *
 * A read's blocks cut the Markdown at each block's mdast range, in UTF-8 bytes, in a list inside a
 * quote inside a typed block. A write's block of a nested list item's paragraph begins after the
 * item's `- `, and a write's quote begins on its first line holding more than its marker, where
 * the Go writer listed it. A strict read of a typed block the schema does not know answers its
 * refusal, and a paragraph line that opens like a leaf directive answers the line the reader names.
 */

import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "../src/document-json.js";
import { type BlockSpan, createEngineHost, type EngineAnswer } from "../src/engine-host.js";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const corpus = new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/", import.meta.url);

const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

/** `json` with each block id replaced by the order in which it first appears, so two readings that
 *  mint ids compare. */
function ordinalIds(json: unknown): unknown {
  const ordinals = new Map<unknown, string>();
  return JSON.parse(JSON.stringify(json), (key, value) => {
    if (key !== BLOCK_ID_ATTR || value === null) return value;
    if (!ordinals.has(value)) ordinals.set(value, `id-${ordinals.size + 1}`);
    return ordinals.get(value);
  });
}

/** The paths of `doc`'s block nodes, in document order. A write leaves out the unidentified
 *  descendants of a table: padding can make many such cells, and no caller needs their spans. */
function blockPaths(doc: ProseMirrorNode, written = false): number[][] {
  const paths: number[][] = [];
  const visit = (node: ProseMirrorNode, path: number[], insideTable: boolean) => {
    node.forEach((child, _offset, index) => {
      if (!child.isBlock) return;
      if (!written || !insideTable || child.attrs[BLOCK_ID_ATTR]) paths.push([...path, index]);
      if (!child.isTextblock)
        visit(child, [...path, index], insideTable || child.type.name === "table");
    });
  };
  visit(doc, [], false);
  return paths;
}

function expectWithin(blocks: readonly BlockSpan[], markdown: string): void {
  const length = Buffer.byteLength(markdown);
  for (const { from, to } of blocks) {
    expect(from).toBeGreaterThanOrEqual(0);
    expect(to).toBeGreaterThanOrEqual(from);
    expect(to).toBeLessThanOrEqual(length);
  }
}

function answered<Key extends string>(
  answer: EngineAnswer,
  key: Key
): Extract<EngineAnswer, Record<Key, unknown>> {
  if (!(key in answer)) throw new Error(`expected ${key}, got ${JSON.stringify(answer)}`);
  return answer as Extract<EngineAnswer, Record<Key, unknown>>;
}

/** The text of `markdown` that `span` cuts, by its UTF-8 byte offsets. */
function cut(markdown: string, span: BlockSpan | undefined): string | undefined {
  return span && Buffer.from(markdown).subarray(span.from, span.to).toString();
}

function spanAt(blocks: readonly BlockSpan[], path: number[]): BlockSpan | undefined {
  return blocks.find((span) => span.path.join() === path.join());
}

/** The 1-based line and the 0-based UTF-8 column of `markdown`'s UTF-8 offset `offset`. */
function lineAndColumn(markdown: string, offset: number): [number, number] {
  const before = Buffer.from(markdown).subarray(0, offset).toString();
  const lineStart = before.lastIndexOf("\n") + 1;
  return [before.split("\n").length, Buffer.byteLength(before.slice(lineStart))];
}

test("every corpus file reads to the engine's document and writes to its bytes", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const minting = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const keeping = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  const files = readdirSync(corpus).filter((file) => file.endsWith(".md"));
  expect(files.length).toBeGreaterThan(200);
  for (const file of files.sort()) {
    const markdown = readFileSync(new URL(file, corpus), "utf8");
    const doc = keeping.parseMarkdown(markdown);

    const kept = answered(host.call({ op: "read", markdown, policy: strict }), "doc");
    expect({ file, doc: kept.doc }).toEqual({ file, doc: doc.toJSON() });
    expectWithin(kept.blocks, markdown);
    const paths = blockPaths(doc).map((path) => path.join());
    const read = kept.blocks.map((span) => span.path.join());
    expect(read.every((path) => paths.includes(path))).toBe(true);
    expect(read).toEqual(paths.filter((path) => read.includes(path)));

    const mintedDoc = minting.parseMarkdown(markdown);
    const minted = answered(
      host.call({ op: "read", markdown, policy: { ...strict, mintIds: true } }),
      "doc"
    );
    expect({ file, doc: ordinalIds(minted.doc) }).toEqual({
      file,
      doc: ordinalIds(mintedDoc.toJSON()),
    });

    // A typed block is written with its id, so the document written is one with ids minted.
    const written = answered(host.call({ op: "write", doc: mintedDoc.toJSON() }), "markdown");
    const expected = minting.serializeMarkdown(mintedDoc);
    expect({ file, markdown: written.markdown }).toEqual({ file, markdown: expected });
    expect(written.blocks.map((span) => span.path.join())).toEqual(
      blockPaths(mintedDoc, true).map((path) => path.join())
    );
    expectWithin(written.blocks, expected);
  }
});

test("a read's blocks cut the markdown at each block's mdast range", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const markdown = [
    "Before é.",
    "",
    ':::callout{kind="note" title="Notes"}',
    "> - one 🎉",
    "> - two",
    ">",
    ">   more",
    ":::",
    "",
  ].join("\n");
  const answer = answered(host.call({ op: "read", markdown, policy: strict }), "doc");
  const { blocks } = answer;
  expect(cut(markdown, spanAt(blocks, [0]))).toBe("Before é.");
  expect(cut(markdown, spanAt(blocks, [1]))).toBe(
    ':::callout{kind="note" title="Notes"}\n> - one 🎉\n> - two\n>\n>   more\n:::'
  );
  expect(cut(markdown, spanAt(blocks, [1, 0]))).toBe("> - one 🎉\n> - two\n>\n>   more");
  expect(cut(markdown, spanAt(blocks, [1, 0, 0]))).toBe("- one 🎉\n> - two\n>\n>   more");
  expect(cut(markdown, spanAt(blocks, [1, 0, 0, 0]))).toBe("- one 🎉");
  expect(cut(markdown, spanAt(blocks, [1, 0, 0, 0, 0]))).toBe("one 🎉");
  expect(cut(markdown, spanAt(blocks, [1, 0, 0, 1]))).toBe("- two\n>\n>   more");
  expect(cut(markdown, spanAt(blocks, [1, 0, 0, 1, 1]))).toBe("more");

  const syntax = answered(
    host.call({ op: "read", markdown, policy: strict, syntax: true }),
    "doc"
  ).syntax;
  expect(syntax).toMatchObject({ type: "root", from: 0, to: Buffer.byteLength(markdown) });
});

test("a write's block of a nested list item's paragraph begins after its marker", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const keeping = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  const doc = keeping.parseMarkdown("- outer\n\n  - inner é\n  - [ ] task\n\n> quoted\n");
  const { markdown, blocks } = answered(host.call({ op: "write", doc: doc.toJSON() }), "markdown");
  // The writer writes a bullet list with `*`.
  expect(markdown).toBe("* outer\n\n  * inner é\n  * [ ] task\n\n> quoted\n");
  expect(markdown).toBe(keeping.serializeMarkdown(doc));
  // The list, its item, the item's paragraph, the sublist, its two items and their paragraphs.
  const inner = spanAt(blocks, [0, 0, 1, 0, 0]);
  expect(inner?.from).toBe(Buffer.byteLength("* outer\n\n  * "));
  expect(cut(markdown, inner)).toBe("inner é");
  expect(cut(markdown, spanAt(blocks, [0, 0, 1, 0]))).toBe("* inner é");
  expect(cut(markdown, spanAt(blocks, [0, 0, 1]))).toBe("* inner é\n  * [ ] task");
  expect(cut(markdown, spanAt(blocks, [0, 0, 1, 1, 0]))).toBe("task");
  expect(cut(markdown, spanAt(blocks, [1]))).toBe("> quoted");
  expect(cut(markdown, spanAt(blocks, [1, 0]))).toBe("quoted");
});

test("a write's quote begins on its first line holding more than its marker", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const keeping = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  // Index rows use these points in the Go writer's listing. Each quote ends at its last line's
  // end; marker spellings change that line's width, not the point the quote ends at.
  const rows: [string, string, [number, number, number][]][] = [
    [
      "quotes opening with a block that cannot interrupt a paragraph, after a marker-only line",
      readFileSync(new URL("ordered-list-prefixes.md", corpus), "utf8"),
      [
        [5, 2, 5],
        [8, 2, 8],
        [8, 4, 8],
        [11, 2, 11],
        [21, 0, 21],
        [25, 0, 25],
      ],
    ],
    ["a quote opening with a list", "- Item.\n  > - a\n  > - b\n", [[2, 2, 3]]],
    ["a quote opening with fenced code", "- Item.\n  > ```\n  > code\n  > ```\n", [[2, 2, 4]]],
    [
      "a marker-only line after a quote's first line, in an item",
      "- Item.\n  > a\n  >\n  > b\n",
      [[2, 2, 4]],
    ],
    ["a marker-only line after a quote's first line", "> a\n>\n> b\n", [[1, 0, 3]]],
    ["a quote of a marker-only line, in an item", "- Item.\n  >\n", [[2, 2, 2]]],
    ["a quote of a marker-only line", ">\n", [[1, 0, 1]]],
    ["a quote of marker-only lines, in an item", "- Item.\n  >\n  >\n", [[2, 2, 2]]],
    ["a quote of marker-only lines", ">\n>\n", [[1, 0, 1]]],
    ["a quote with a lazy continuation", "> quote\ncontinued\n", [[1, 0, 1]]],
  ];
  for (const [name, input, quotes] of rows) {
    const doc = keeping.parseMarkdown(input);
    const { markdown, blocks } = answered(
      host.call({ op: "write", doc: doc.toJSON() }),
      "markdown"
    );
    const paths: number[][] = [];
    const visit = (node: ProseMirrorNode, path: number[]) => {
      node.forEach((child, _offset, index) => {
        if (child.type.name === "blockquote") paths.push([...path, index]);
        if (!child.isTextblock) visit(child, [...path, index]);
      });
    };
    visit(doc, []);
    const writtenLines = markdown.split("\n");
    const placed = paths.map((path) => {
      const span = spanAt(blocks, path);
      if (span === undefined) return undefined;
      const [last, column] = lineAndColumn(markdown, span.to);
      expect({ name, path, column }).toEqual({
        name,
        path,
        column: Buffer.byteLength(writtenLines[last - 1] ?? ""),
      });
      return [...lineAndColumn(markdown, span.from), last];
    });
    expect({ name, markdown, placed }).toEqual({ name, markdown, placed: quotes });
  }
});

test("a write's blocks of a footnote definition opened on the line after its label stand on that line", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const keeping = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  // A spread item whose only block is a footnote definition: the definition's paragraph is
  // written on the line after its label, so that line spreads the item.
  const doc = keeping.parseMarkdown("Text[^a].\n\n* [^a]:\n      a\n");
  const { markdown, blocks } = answered(host.call({ op: "write", doc: doc.toJSON() }), "markdown");
  expect(markdown).toBe("Text[^a].\n\n* [^a]:\n      a\n");
  expect(cut(markdown, spanAt(blocks, [1, 0, 1]))).toBe("[^a]:\n      a");
  expect(cut(markdown, spanAt(blocks, [1, 0, 1, 0]))).toBe("a");
});

test("an attributes write uses the directive handler without adding defaults or dropping names", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const attributes = [
    { name: "id", value: "q1" },
    { name: "title", value: 'a"b}\nc' },
    { name: "unknown", value: "kept" },
  ];
  const result = answered(
    host.call({ op: "writeAttributes", name: "ask", attributes }),
    "attributes"
  );
  expect(result.attributes).toBe('#q1 title="a&#x22;b}&#xA;c" unknown="kept"');
  expect(
    answered(
      host.call({ op: "writeAttributes", name: "ask", attributes: [{ name: "id", value: "q1" }] }),
      "attributes"
    ).attributes
  ).toBe("#q1");
});

test("a typed block's write span carries the attributes the directive handler wrote", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const { markdown, blocks } = answered(
    host.call({
      op: "write",
      doc: {
        type: "doc",
        content: [
          {
            type: "ask",
            attrs: { blockId: "q1", urgency: "med" },
            content: [{ type: "paragraph", content: [{ type: "text", text: "Q?" }] }],
          },
        ],
      },
    }),
    "markdown"
  );
  expect(markdown).toContain(':::ask{#q1 urgency="med" multiple="false"}');
  expect(spanAt(blocks, [0])?.attributes).toEqual([
    { name: "id", value: "q1" },
    { name: "urgency", value: "med" },
    { name: "multiple", value: "false" },
  ]);
  expect(spanAt(blocks, [0, 0])?.attributes).toBeUndefined();
});

test("text carriage returns survive a caller's line-ending normalization", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const text of ["a\rb", "a\\\rb", "\r"]) {
    const doc = {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text }] }],
    };
    const { markdown } = answered(host.call({ op: "write", doc }), "markdown");
    expect(markdown).not.toContain("\r");
    const read = answered(
      host.call({ op: "read", markdown: markdown.replace(/\r\n?/g, "\n"), policy: strict }),
      "doc"
    );
    expect(read.doc).toMatchObject({
      content: [{ type: "paragraph", content: [{ type: "text", text }] }],
    });
  }
});

test("typed ids and attributes keep literal ampersands and character-reference text", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const id of ["a&amp;b", "a &amp; b", "a&#65;b", "a&b"]) {
    const attrs = { blockId: id, kind: "note", title: 'a\\&amp;"b}\nc' };
    const { markdown } = answered(
      host.call({
        op: "write",
        doc: {
          type: "doc",
          content: [
            {
              type: "callout",
              attrs,
              content: [{ type: "paragraph", content: [{ type: "text", text: "x" }] }],
            },
          ],
        },
      }),
      "markdown"
    );
    const read = answered(host.call({ op: "read", markdown, policy: strict }), "doc");
    expect(read.doc).toMatchObject({ content: [{ type: "callout", attrs }] });
    const again = answered(host.call({ op: "write", doc: read.doc as DocumentJSON }), "markdown");
    expect(again.markdown).toBe(markdown);
  }
});

test("a write places a table cell whose HTML holds line endings", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const cell = (type: string, content: DocumentJSON[]) => ({
    type,
    attrs: { blockId: type },
    content: [{ type: "paragraph", attrs: { blockId: `${type}-paragraph` }, content }],
  });
  const doc = {
    type: "doc",
    content: [
      {
        type: "table",
        content: [
          {
            type: "table_header_row",
            content: [cell("table_header", [{ type: "text", text: "a" }])],
          },
          {
            type: "table_row",
            content: [
              cell("table_cell", [
                { type: "text", text: "x" },
                { type: "hardbreak" },
                { type: "html", attrs: { value: '<span a="\n- y\n">' } },
              ]),
            ],
          },
        ],
      },
    ],
  } as DocumentJSON;
  const { markdown, blocks } = answered(host.call({ op: "write", doc }), "markdown");
  expect(markdown).toContain('<span a="\n- y\n">');
  expect(cut(markdown, spanAt(blocks, [0]))).toBe(markdown.trimEnd());
  expect(cut(markdown, spanAt(blocks, [0, 1, 0]))).toBe('x <span a="\n- y\n">');
  expect(cut(markdown, spanAt(blocks, [0, 1, 0, 0]))).toBe('x <span a="\n- y\n">');
});

test("a write omits unidentified table descendants but keeps an identified paragraph under them", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const paragraph = {
    type: "paragraph",
    attrs: { blockId: "p1" },
    content: [{ type: "text", text: "b" }],
  };
  const { markdown, blocks } = answered(
    host.call({
      op: "write",
      doc: {
        type: "doc",
        content: [
          {
            type: "table",
            content: [
              {
                type: "table_header_row",
                content: [
                  {
                    type: "table_header",
                    content: [{ type: "paragraph", content: [{ type: "text", text: "h" }] }],
                  },
                ],
              },
              { type: "table_row", content: [{ type: "table_cell", content: [paragraph] }] },
            ],
          },
        ],
      },
    }),
    "markdown"
  );
  expect(blocks.map(({ path }) => path)).toEqual([[0], [0, 1, 0, 0]]);
  expect(cut(markdown, spanAt(blocks, [0, 1, 0, 0]))).toBe("b");
});

test("empty paragraphs between same-kind lists drop with stable separate-list read-backs in each container", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const makeList = (type: string, text: string) => ({
    type,
    content: [
      {
        type: "list_item",
        content: [{ type: "paragraph", content: [{ type: "text", text }] }],
      },
    ],
  });
  for (const type of ["bullet_list", "ordered_list"]) {
    for (const empties of [1, 2, 3]) {
      for (const container of ["doc", "blockquote", "list_item"]) {
        const first = makeList(type, "a");
        const second = makeList(type, "b");
        const between = Array.from({ length: empties }, () => ({ type: "paragraph" }));
        const children = [first, ...between, second];
        let doc: DocumentJSON;
        let expected: DocumentJSON;
        if (container === "doc") {
          doc = { type: "doc", content: children };
          expected = { type: "doc", content: [first, second] };
        } else if (container === "blockquote") {
          doc = { type: "doc", content: [{ type: container, content: children }] };
          expected = { type: "doc", content: [{ type: container, content: [first, second] }] };
        } else {
          const lead = { type: "paragraph", content: [{ type: "text", text: "lead" }] };
          doc = {
            type: "doc",
            content: [
              { type: "bullet_list", content: [{ type: container, content: [lead, ...children] }] },
            ],
          };
          expected = {
            type: "doc",
            content: [
              {
                type: "bullet_list",
                content: [{ type: container, content: [lead, first, second] }],
              },
            ],
          };
        }
        const { markdown } = answered(host.call({ op: "write", doc }), "markdown");
        const read = answered(host.call({ op: "read", markdown, policy: strict }), "doc");
        expect(read.doc, `${type}, ${empties} empty paragraphs in ${container}`).toMatchObject(
          expected
        );
        const again = answered(
          host.call({ op: "write", doc: read.doc as DocumentJSON }),
          "markdown"
        );
        expect(again.markdown).toBe(markdown);
        if (container === "doc")
          expect(markdown).toBe(type === "bullet_list" ? "* a\n\n- b\n" : "1. a\n\n1) b\n");
      }
    }
  }
});

test("a write's blocks stand where joining a split surrogate pair leaves them", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  // U+10400 before a strong opening with U+00A0: the writer writes the letter's low half as a
  // reference, then joins the pair into one reference of the whole letter, after it tracked the
  // line (src/whole-character-references.ts).
  const words = {
    type: "paragraph",
    content: [
      { type: "text", text: "\u{10400}" },
      { type: "text", text: "\u00A0text", marks: [{ type: "strong" }] },
    ],
  };
  const cell = (content: DocumentJSON, blockId: string) => ({
    type: "table_cell",
    attrs: { blockId },
    content: [content],
  });
  const doc = {
    type: "doc",
    content: [
      {
        type: "table",
        content: [
          {
            type: "table_header_row",
            content: ["h", "i"].map((text) => ({
              type: "table_header",
              content: [{ type: "paragraph", content: [{ type: "text", text }] }],
            })),
          },
          {
            type: "table_row",
            content: [
              cell(words, "astral-cell"),
              cell({ type: "paragraph", content: [{ type: "text", text: "b" }] }, "plain-cell"),
            ],
          },
        ],
      },
    ],
  };
  const { markdown, blocks } = answered(host.call({ op: "write", doc }), "markdown");
  expect(markdown).toContain("| &#x10400;**&#xA0;text** | b |");
  expect(cut(markdown, spanAt(blocks, [0, 1, 0]))).toBe("&#x10400;**&#xA0;text**");
  expect(spanAt(blocks, [0, 1, 0, 0])).toBeUndefined();
  expect(cut(markdown, spanAt(blocks, [0, 1, 1]))).toBe("b");
  expect(spanAt(blocks, [0, 1])).toBeUndefined();
});

test("a strict read the reader refuses answers the refusal", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const unknown = answered(
    host.call({ op: "read", markdown: ":::nothing{}\ntext\n:::\n", policy: strict }),
    "refusal"
  );
  expect(unknown.refusal.message).toContain('unknown typed block "nothing"');
  expect(unknown.refusal.line).toBeUndefined();

  const leaf = answered(
    host.call({ op: "read", markdown: "Words.\n\n::leaf\n", policy: strict }),
    "refusal"
  );
  expect(leaf.refusal).toEqual({
    message: "line 3: leaf directives (::name) are not supported",
    line: 3,
  });

  // The same text read without the block schema's refusals is a document.
  answered(
    host.call({
      op: "read",
      markdown: ":::nothing{}\ntext\n:::\n",
      policy: { ...strict, typedBlocks: "readOnly" },
    }),
    "doc"
  );
});

test("a live read draws what the read-only read draws and keeps the server's attributes", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const markdown = readFileSync(new URL("typed-block-with-a-server-attribute.md", corpus), "utf8");
  const askOf = (typedBlocks: "readOnly" | "live") => {
    const read = answered(
      host.call({ op: "read", markdown, policy: { ...strict, typedBlocks } }),
      "doc"
    );
    const ask = (read.doc as DocumentJSON).content?.[0];
    expect(ask?.type).toBe("ask");
    return ask?.attrs ?? {};
  };
  expect(askOf("live").state).toBe("resolved");
  expect(askOf("readOnly").state).not.toBe("resolved");

  const unknown = ":::nothing{}\ntext\n:::\n";
  const [live, readOnly] = (["live", "readOnly"] as const).map(
    (typedBlocks) =>
      answered(
        host.call({ op: "read", markdown: unknown, policy: { ...strict, typedBlocks } }),
        "doc"
      ).doc
  );
  expect(live).toEqual(readOnly);
});

test("stored raw HTML drops comments without trimming the retained value", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const [value, retained] of [
    [" é<!-- hidden -->b \n", " éb \n"],
    [" x<!-- unclosed", " x"],
    [" <b>x</b> ", " <b>x</b> "],
  ]) {
    const result = answered(host.call({ op: "withoutHTMLComments", value }), "value");
    expect(result.value).toBe(retained);
    expect(Number.isSafeInteger(result.scanWork)).toBe(true);
    expect(result.scanWork).toBeGreaterThan(0);
  }
});

test("table code-pipe findings use the document's table, row and column", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const cell = (type: string, text: string): DocumentJSON => ({
    type,
    content: [
      {
        type: "paragraph",
        content: [{ type: "text", text, marks: [{ type: "inlineCode" }] }],
      },
    ],
  });
  for (const code of ["a|b", "a\\|b"]) {
    const doc: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [{ type: "text", text: "outside\\|table", marks: [{ type: "inlineCode" }] }],
        },
        {
          type: "table",
          content: [
            { type: "table_header_row", content: [cell("table_header", "h")] },
            { type: "table_row", content: [cell("table_cell", code)] },
          ],
        },
      ],
    };
    expect(
      answered(host.call({ op: "tableCodePipes", doc }), "tableCodePipes").tableCodePipes
    ).toEqual(code === "a|b" ? [] : [{ table: 0, row: 1, column: 0, code }]);
  }
  answered(host.call({ op: "tableCodePipes", doc: { type: "unknown-node" } }), "error");
});

test("a strict read refuses the first opener past the block bound on a paragraph's later line", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const lines = (levels: number, line: (depth: number) => string) =>
    Array.from({ length: levels }, (_, index) => line(index + 1)).join("\n");
  const lists = (levels: number) => lines(levels, (depth) => `${"  ".repeat(depth - 1)}- a`);
  const quotes = (levels: number) => lines(levels, (depth) => `${"> ".repeat(depth)}a`);
  const callouts = (blocks: number) => {
    const prefix = "> ".repeat(blocks - 32);
    const opening = Array.from({ length: 32 }, () => `${prefix}:::callout{kind="note"}`);
    const closing = Array.from({ length: 32 }, () => `${prefix}:::`);
    return [...opening, `${prefix}a`, ...closing].join("\n");
  };
  for (const [name, within, past, line] of [
    ["lists one per line", lists(50), lists(51), 51],
    ["quotes one per line", quotes(100), quotes(101), 101],
    ["callouts inside quotes", callouts(100), callouts(101), 32],
  ] as const) {
    answered(host.call({ op: "read", markdown: within, policy: strict }), "doc");
    expect(
      answered(host.call({ op: "read", markdown: past, policy: strict }), "refusal").refusal,
      name
    ).toEqual({
      message: `line ${line}: a block opens past the block bound`,
      line,
      kind: "nesting",
    });
  }
});

test("syntax source facts after an astral character use UTF-8 byte offsets", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const { syntax } = answered(
    host.call({
      op: "read",
      markdown: "😀 [a](b) ~~c",
      policy: strict,
      syntax: true,
    }),
    "doc"
  );
  const data = syntax?.data as { inlineSource?: unknown[] } | undefined;
  expect(data?.inlineSource).toContainEqual({
    type: "resourceAttempt",
    start: 8,
    end: 11,
    closed: true,
  });
  expect(data?.inlineSource).toContainEqual({
    type: "attention",
    start: 12,
    end: 14,
    marker: "~",
    open: true,
    close: false,
  });
  const link = syntax?.children?.[0]?.children?.find((child) => child.type === "link");
  expect(link?.from).toBe(5);
  expect(link?.data).toEqual({
    resource: { labelEnd: 7, destination: { start: 9, end: 10 } },
  });
  const escaped = answered(
    host.call({ op: "read", markdown: "😀 \\*", policy: strict, syntax: true }),
    "doc"
  );
  expect(escaped.syntax?.data).toEqual({ escapes: [5] });
});

// The parse drops the one U+FEFF a text starts with before it counts its places (micromark's
// preprocess), so each place the host answers is moved past that mark into the text's own UTF-8
// bytes: a block and a syntax node behind one mark cut the text where they stand, as they do in
// the same text without it. A second mark is the first line's text, which the first block holds.
// A host that answered the parse's places as they come cuts one character short, which these rows
// refuse: `# Head` would be cut as the mark and `# Hea`.
test("a read behind one or two byte order marks places its blocks and syntax in the text's own bytes", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const [marks, first] of [
    ["", "# Head"],
    ["\ufeff", "# Head"],
    ["\ufeff\ufeff", "\ufeff# Head"],
  ] as const) {
    const markdown = `${marks}# Head\n\n[a](b) é\n`;
    const row = JSON.stringify(marks);
    const answer = answered(
      host.call({ op: "read", markdown, policy: strict, syntax: true }),
      "doc"
    );
    expect(cut(markdown, spanAt(answer.blocks, [0])), row).toBe(first);
    expect(cut(markdown, spanAt(answer.blocks, [1])), row).toBe("[a](b) é");
    const link = answer.syntax?.children?.[1]?.children?.[0];
    const destination = (
      link?.data as { resource?: { destination: { start: number; end: number } } } | undefined
    )?.resource?.destination;
    expect(link && cut(markdown, { path: [], from: link.from, to: link.to }), row).toBe("[a](b)");
    expect(
      destination && cut(markdown, { path: [], from: destination.start, to: destination.end }),
      row
    ).toBe("b");
  }
});

test("syntax content runs preserve every dense start and column across UTF-8 and containers", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  const editor = await createHeadlessProof({ readOnly: true });
  type SourceNode = {
    type: string;
    position?: { start: { offset?: number } };
    data?: {
      contentStarts?: number[];
      contentColumns?: number[];
      directive?: { contentStarts: number[] };
    };
    children?: SourceNode[];
  };
  type Mapping = { type: string; from: number; starts: number[]; columns: number[] };
  const documents = [
    "- a\n\n  é\n\n  😀\n  z\n",
    "> - a\n>\n>   é\n>\n>   😀\n",
    "[^x]: a\n\n    é\n\n    😀\n\nword[^x]\n",
    '  :::callout{kind="note"}\n  é\n\n  > 😀\n  :::\n',
    "- a\n" + "\n".repeat(4096) + "  z\n",
  ];
  let mappings = 0;
  for (const source of documents) {
    for (const mark of ["", "\ufeff", "\ufeff\ufeff"]) {
      const markdown = mark + source;
      const bytes = (offset: number): number =>
        Buffer.byteLength(markdown.slice(0, offset + (mark.length > 0 ? 1 : 0)));
      const expected: Mapping[] = [];
      const collect = (node: SourceNode): void => {
        const starts = node.data?.contentStarts ?? node.data?.directive?.contentStarts;
        if (starts !== undefined) {
          expected.push({
            type: node.type,
            from: bytes(node.position?.start.offset ?? 0),
            starts: starts.map(bytes),
            columns: node.data?.contentColumns ?? [],
          });
        }
        for (const child of node.children ?? []) collect(child);
      };
      collect(editor.parseSyntax(markdown, "space", "refuse", "none") as unknown as SourceNode);
      const result = answered(
        host.call({
          op: "read",
          markdown,
          policy: { ...strict, typedBlocks: "none", syntaxOnly: true },
          syntax: true,
        }),
        "doc"
      );
      const actual: Mapping[] = [];
      const visit = (node: NonNullable<typeof result.syntax>): void => {
        const data = node.data as Record<string, unknown> | undefined;
        const runs = data?.contentRuns as number[][] | undefined;
        expect(data ?? {}).not.toHaveProperty("contentStarts");
        expect(data ?? {}).not.toHaveProperty("contentColumns");
        if (data?.directive !== undefined)
          expect(data.directive).not.toHaveProperty("contentStarts");
        if (runs !== undefined) {
          const starts: number[] = [];
          const columns: number[] = [];
          for (const run of runs) {
            expect(run).toHaveLength(4);
            const [start, count, step, column] = run as [number, number, number, number];
            expect(count).toBeGreaterThan(0);
            for (let index = 0; index < count; index++) {
              starts.push(start + index * step);
              columns.push(column);
            }
          }
          actual.push({ type: node.type, from: node.from, starts, columns });
          if (source.includes("\n".repeat(4096))) expect(runs.length).toBeLessThan(8);
        }
        for (const child of node.children ?? []) visit(child);
      };
      expect(result.syntax).toBeDefined();
      visit(result.syntax as NonNullable<typeof result.syntax>);
      mappings += actual.length;
      expect(actual).toEqual(expected);
    }
  }
  expect(mappings).toBeGreaterThan(0);
});

test("a no-front-matter read keeps the content and original source places", async () => {
  const host = createEngineHost(serverBlockSchema);
  await host.ready;
  for (const mark of ["", "\ufeff"]) {
    for (const ending of ["\n", "\r\n"]) {
      const markdown = mark + ["---", "x", "---", ""].join(ending);
      const start = Buffer.byteLength(mark);
      const end = Buffer.byteLength(markdown) - ending.length;
      const read = (noFrontMatter: boolean, inline = false) =>
        answered(
          host.call({
            op: "read",
            markdown,
            policy: { ...strict, noFrontMatter, inline },
            syntax: true,
          }),
          "doc"
        );
      expect(read(false).syntax?.children?.map((node) => node.type)).toEqual(["yaml"]);
      for (let repeat = 0; repeat < 2; repeat++) {
        const content = read(true);
        expect(content.doc).toMatchObject({
          type: "doc",
          content: [
            { type: "hr" },
            { type: "heading", attrs: { level: 2 }, content: [{ type: "text", text: "x" }] },
          ],
        });
        expect(content.blocks).toEqual([
          { path: [0], from: start, to: start + 3 },
          { path: [1], from: start + 3 + ending.length, to: end },
        ]);
        expect(content.syntax?.children?.map(({ type, from, to }) => ({ type, from, to }))).toEqual(
          [
            { type: "thematicBreak", from: start, to: start + 3 },
            { type: "heading", from: start + 3 + ending.length, to: end },
          ]
        );
        const inline = read(true, true);
        expect(inline.doc).toMatchObject({
          type: "doc",
          content: [
            {
              type: "paragraph",
              content: [{ type: "text", text: ending === "\r\n" ? "---\r x\r ---" : "--- x ---" }],
            },
          ],
        });
        expect(inline.blocks).toEqual([{ path: [0], from: start, to: end }]);
        expect(read(false).syntax?.children?.map((node) => node.type)).toEqual(["yaml"]);
      }
    }
  }
});
