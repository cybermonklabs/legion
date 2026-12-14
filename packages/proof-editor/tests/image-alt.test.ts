/**
 * An image's alt label takes the bytes the server wrote before the one engine, where the server
 * writes and those bytes read back, under this engine, as the tree it wrote; the browser escapes
 * every alt as it always has.
 */
import { beforeAll, expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createEngineHost } from "../src/engine-host.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const host = createEngineHost(serverBlockSchema);
const browser = await createHeadlessProof({ blockId: null });
const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

beforeAll(async () => {
  await host.ready;
});

type Inline = NonNullable<DocumentJSON["content"]>[number];

function image(alt: string, src = "https://x.test/i.png", title: string | null = null): Inline {
  return { type: "image", attrs: { src, alt, title } };
}

function text(value: string, marks?: { type: string }[]): Inline {
  return marks === undefined ? { type: "text", text: value } : { type: "text", text: value, marks };
}

function paragraph(...content: Inline[]): DocumentJSON {
  return { type: "doc", content: [{ type: "paragraph", content }] };
}

function serverWrite(doc: DocumentJSON): string {
  const answer = host.call({ op: "write", doc });
  if (!("markdown" in answer)) throw new Error(JSON.stringify(answer));
  return answer.markdown;
}

function serverRead(markdown: string): unknown {
  const answer = host.call({ op: "read", markdown, policy: strict });
  if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
  return answer.doc;
}

function browserWrite(doc: DocumentJSON): string {
  return browser.serializeMarkdown(documentFromJSON(browser.schema, doc));
}

// main's pmdoc/escape_test.go server pins, then the standalone `<b>` and the picture caption
// that every deployed client refused once the server escaped them; each with the browser's
// escaped spelling of the same tree.
const rows: { alt: string; doc: DocumentJSON; server: string; browser: string }[] = [
  ["a*b", "![a*b](https://x.test/i.png) after\n", "![a\\*b](https://x.test/i.png) after\n"],
  [
    "**a*_",
    "![**a*_](https://x.test/i.png) after\n",
    "![\\*\\*a\\*\\_](https://x.test/i.png) after\n",
  ],
  [
    "*a**_",
    "![*a**_](https://x.test/i.png) after\n",
    "![\\*a\\*\\*\\_](https://x.test/i.png) after\n",
  ],
  [
    "_**a*",
    "![_**a*](https://x.test/i.png) after\n",
    "![\\_\\*\\*a\\*](https://x.test/i.png) after\n",
  ],
  [
    "_*a**",
    "![_*a**](https://x.test/i.png) after\n",
    "![\\_\\*a\\*\\*](https://x.test/i.png) after\n",
  ],
  ["<b>", "![<b>](https://x.test/i.png) after\n", "![\\<b>](https://x.test/i.png) after\n"],
]
  .map(([alt, server, browser]) => ({
    alt: alt as string,
    doc: paragraph(image(alt as string), text(" after")),
    server: server as string,
    browser: browser as string,
  }))
  .concat({
    alt: "x<y>&z_1.png",
    doc: paragraph(image("x<y>&z_1.png", "https://example.com/shot.png")),
    server: "![x<y>&z_1.png](https://example.com/shot.png)\n",
    browser: "![x\\<y>\\&z\\_1.png](https://example.com/shot.png)\n",
  });

for (const row of rows) {
  test(`the server writes the predecessor's label of ${JSON.stringify(row.alt)}, which reads back as its tree`, () => {
    const written = serverWrite(row.doc);
    expect(written).toBe(row.server);
    expect(serverRead(written)).toEqual(serverRead(row.browser));
  });

  test(`the browser escapes the label of ${JSON.stringify(row.alt)}`, () => {
    expect(browserWrite(row.doc)).toBe(row.browser);
  });
}

test("the browser keeps main's recorded label of an alt beside text", () => {
  const doc = paragraph(text("a "), image("<b>", "i.png"), text(" b"));
  expect(browserWrite(doc)).toBe("a ![\\<b>](i.png) b\n");
});

test("a server label whose tag the text after the image would complete keeps its escapes", () => {
  const doc = paragraph(image('<span a="', "u"), text('"> after'));
  const written = serverWrite(doc);
  expect(written).toBe('![\\<span a="](u)"> after\n');
  expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
});

for (const { name, doc, server } of [
  {
    name: "after the image whose tag the text completes",
    doc: paragraph(image('<span a="', "v"), text('"> and '), image("x<y>&z_1.png", "u")),
    server: '![\\<span a="](v)"> and ![x<y>&z_1.png](u)\n',
  },
  {
    name: "right before it",
    doc: paragraph(image("x<y>&z_1.png", "u"), image('<span a="', "v"), text('"> after')),
    server: '![x<y>&z_1.png](u)![\\<span a="](v)"> after\n',
  },
  {
    name: "before it, where the tag closes in a mark",
    doc: paragraph(
      image("x<y>&z_1.png", "u"),
      image('<span a="', "v"),
      text('">', [{ type: "strong" }]),
      text(" after")
    ),
    server: '![x<y>&z_1.png](u)![\\<span a="](v)**">** after\n',
  },
  {
    name: "after it, where the tag closes in a mark",
    doc: paragraph(
      image('<span a="', "v"),
      text('">', [{ type: "strong" }]),
      image("x<y>&z_1.png", "u")
    ),
    server: '![\\<span a="](v)**">**![x<y>&z_1.png](u)\n',
  },
]) {
  test(`a server label stands plain ${name}`, () => {
    const written = serverWrite(doc);
    expect(written).toBe(server);
    expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
  });
}

test("a server label in a heading keeps the heading's line", () => {
  const doc: DocumentJSON = {
    type: "doc",
    content: [{ type: "heading", attrs: { level: 2 }, content: [image("a*b\nc", "u")] }],
  };
  const written = serverWrite(doc);
  expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
});

test("a server label holding a line ending keeps its escapes", () => {
  const doc = paragraph(image("a*b\nc", "u"), text(" after"));
  const written = serverWrite(doc);
  expect(written).toBe(browserWrite(doc));
  expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
});

test("a server label keeps the bracket that could reach a reference definition", () => {
  const doc: DocumentJSON = {
    type: "doc",
    content: [
      { type: "paragraph", content: [text("[x]: https://u.test")] },
      { type: "paragraph", content: [image("[x]", "u"), text(" after")] },
    ],
  };
  const written = serverWrite(doc);
  expect(written).toContain("\n\n![\\[x\\]](u) after\n");
  expect(written).toBe(browserWrite(doc));
  expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
});

test("a server label keeps the brackets that could reach a footnote definition elsewhere", () => {
  for (const alt of ["[^x]", "a [^x] b"]) {
    const doc: DocumentJSON = {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [text("Ref"), { type: "footnote_reference", attrs: { label: "x" } }, text(".")],
        },
        {
          type: "footnote_definition",
          attrs: { label: "x" },
          content: [{ type: "paragraph", content: [text("note")] }],
        },
        { type: "paragraph", content: [image(alt, "u"), text(" after")] },
      ],
    };
    const written = serverWrite(doc);
    expect(written).toBe(browserWrite(doc));
    expect(serverRead(written)).toEqual(serverRead(browserWrite(doc)));
  }
});
