import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: () => "b-1" });
});

const withoutBlockIds = (document: unknown) =>
  JSON.stringify(document, (key, value) => (key === "blockId" ? undefined : value));
const read = (markdown: string) => withoutBlockIds(engine.parseMarkdown(markdown).toJSON());
const withoutTypedBlockIds = (markdown: string) => markdown.replaceAll(/\{#\S+/g, "{");
const write = (document: DocumentJSON) =>
  engine.serializeMarkdown(documentFromJSON(engine.schema, document));

const LISTS = {
  "before a block": [
    ">-\n>+",
    ">-\n>> ",
    ">:::callout{}\n>*\n>~~",
    "> ---\n> 3) a\n> - b",
    "> - a\n> > q",
    "> - a\n>   - b\n> > q",
    "> - a\n> [^n]: k",
    "> - a\n>\n> > q",
    "> - a\n>\n> p",
    "> - a\n>\n>\n> p",
    "> - a\n>\n> - b\n>\n> p",
    "> - a\n>   [^n]: k\n>\n> > q",
    "> :::callout{}\n> - a\n> # h\n> :::",
    "> :::callout{}\n> - > q\n>\n> # h\n> :::",
    "> * - a\n>\n>   p",
    "> * - a\n>   - b\n>\n>   p",
    "> * - a\n>\n>   **h\\\n>   i**\n>   ===",
    "> * - <b>\n>   p",
    "> * - <b\n>     c>\n>\n>   p",
    '> * - <b title=">\n>     ">\n>\n>   p',
    "- - <p\n    >\n  p",
    "- a\n  - <details\n    open>\n  p",
    "> - a\n>   - <pre\n>     a>\n>   p",
    "> - a\n>   - <!-- c\n>     -->\n>   p",
    "> * - [x] <b>\n>\n>   p",
    "- - [x] w\n    - z\n    <p>\n  p",
    "> * - <b>x\n>\n>   p",
    "> * - [x] w\n>\n>     <p>\n>   p",
    "* w\n  * a\n  <div>",
    "> * w\n>   * a\n>\n>   <b>",
    "> * - | a |\n>     | - |\n>\n>   | t |\n>   | - |",
    "> [^f]: - a\n>     p",
    "> [^f]: :::callout{}\n>     - a\n>     # h\n>     :::",
    "> * - a\n>\n>   > q",
    "> * w\n>   - a\n>\n>   # h",
    "[^f]: - a\n    > q",
    "[^f]: - a\n\n    > q",
    "> [^f]: - a\n>     > q",
    "> [^f]: - a\n>\n>     p",
    "[^f]: > - a\n    >\n    > p",
    "> [^f]: - a\n> > q",
    "> * w\n>   [^f]: - a\n>\n>   p",
    "> * w\n>   [^f]: a\n>\n>   p",
    "[^f]: w\n\n    [^g]: - a\n\n    > q",
    "[^f]: w\n\n    [^g]: - a\n    > q",
    "[^f]: - w\n      - :::callout{}\n        - a\n        # h\n        :::\n\n      > q",
    "> [^f]: - a\n>\n>\n> p",
    "> - [^f]: [^g]: \n> p",
    "> - w\n>\n>   - [^f]: p\n>\n>\n>     # h",
  ],
  "before the next item": [
    "> - - a\n>\n>\n> - b",
    "> - a\n>\n> - b\n>   - c\n>\n>\n> - d",
    "> :::callout{}\n> - a\n>   - b\n>\n> - c\n> :::",
    "> :::callout{}\n> - a\n>\n> - b\n>   - c\n> - d\n> :::",
    "> :::callout{}\n> - a\n>   - b\n>     > q\n>\n>\n> - c\n> :::",
    "> [^f]: - a\n>\n>     - b",
    "> [^f]: - a\n>       - b\n>\n>\n>     - c",
    "[^f]: - a\n\n    - b",
    "[^f]: - - a\n\n    - b",
    "[^f]: :::callout{}\n    - a\n      - b\n\n    - c\n    :::",
    "[^f]: > - a\n    >\n    > - b",
    "[^f]: > - a\n    >   - b\n    >\n    >\n    > - c",
    "[^f]: - - a\n      > q\n\n    - b",
    "[^f]: - - a\n\n      + b\n\n    - c",
    "[^f]: > - - a\n    >   > q\n    >\n    > - b",
    "> - a\n>\n> - [^f]: \n> - b",
    "> - w\n>   - [^f]: \n>\n>   - b",
  ],
  "at the end of its container": [
    "> - a\n>\n>",
    "> - a\n>   - b\n>\n>",
    "> - a\n>\n> - b\n>   - c\n>\n>",
    "> > - a\n> >\n> >\n>\n> p",
    "- > - a\n  >\n  >\n- b",
    "> :::callout{}\n> - a\n>\n>\n> :::",
    "> :::callout{}\n> - a\n>   > q\n>\n>\n>\n> :::",
    "> :::callout{}\n> > - a\n> >\n> >\n> :::",
    "> [^f]: - a\n>\n>",
    "> [^f]: :::callout{}\n>     - a\n>\n>\n>     :::",
    "> - a\n>   [^n]: - k\n>\n>\n> - z",
    "[^f]: > - a\n    >\n    >",
    "[^f]: :::callout{}\n    > - a\n    >\n    >\n    :::",
    "> - - a\n> - b\n>\n>",
    "> - w\n>\n>   [^f]: p\n> - b\n>\n>",
    "> - w\n>   - [^f]: \n>",
    "- o\n  > - [^f]: \n  >\n  > - v\n  >\n  >",
    "> - w\n>   - [^f]: - a\n>\n>         > q\n>\n>",
    "> [^f]: - a\n>\n>     - b\n>\n>",
    "> :::callout{}\n> - w\n>\n>   > a\n>\n>\n> - b\n> :::",
  ],
};

const PANEL = ':::callout{#b-1 kind="note" title}';

test.each([
  "> * a\n>\n> * b\n>   * c\n>\n> * d\n",
  "> * * a\n>\n> > q\n",
  "> * a\n>\n> *\n>\n> - b\n",
  "> * * <b>\n>   p\n",
  "* * <p\n    >\n  p\n",
  "* w\n  * a\n  <div>\n",
  "> [^f]: * a\n>\n> > q\n",
  "> [^f]: * * a\n>\n>       > q\n>\n>     - b\n",
  "> *\n>   > a\n>\n> * z\n",
  "> * w\n>\n>   * [^f]: \n>\n>   > q\n",
  "> * w\n>   * [^f]: \n>   - a\n",
  "> * w\n>\n>   * [^f]: \n>\n>   ***\n",
  "> * w\n>   * [^f]: p\n>\n>         q\n>   # h\n",
  `> * w\n>   * [^f]: ${PANEL}\n>\n>         :::\n>   p\n`,
  `[^f]: * w\n      * ${PANEL}\n\n        :::\n      * a\n`,
  `> ${PANEL}\n> * w\n>   > a\n>\n> * b\n>\n> # h\n> :::\n`,
])("%j keeps its bytes", (written) => {
  expect(write(engine.parseMarkdown(written).toJSON() as DocumentJSON)).toBe(written);
});

test("a paragraph stands apart from a tight list in a quote, as the server writes it", () => {
  const document = engine.parseMarkdown("* > - a\n  >\n  p").toJSON() as DocumentJSON;
  expect(write(document)).toBe("*\n  > * a\n\n  p\n");
});

interface SharedList {
  readonly name: string;
  readonly pm_json: DocumentJSON;
  readonly page: string;
  readonly server: string;
}

const SHARED_LISTS: SharedList[] = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/lists-made-in-the-page.json",
      import.meta.url
    ),
    "utf8"
  )
);

test.each(SHARED_LISTS)("$name reads back as the server's text does", ({ pm_json, ...text }) => {
  const written = write(pm_json);
  expect(written).toBe(text.page);
  expect(read(written)).toBe(read(text.server));
});

const words = (text: string): DocumentJSON => ({
  type: "paragraph",
  content: [{ type: "text", text }],
});
const EMPTY: DocumentJSON = { type: "paragraph" };
const item = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "list_item",
  attrs: { spread: false },
  content,
});
const list = (...items: DocumentJSON[]): DocumentJSON => ({
  type: "bullet_list",
  attrs: { spread: false },
  content: items,
});
const quote = (...content: DocumentJSON[]): DocumentJSON => ({ type: "blockquote", content });
const footnote = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "footnote_definition",
  attrs: { label: "f" },
  content,
});

const BELOW_WORDS: [string, DocumentJSON, string][] = [
  ["an empty item", list(item(EMPTY)), "* w\n\n  *\n"],
  ["an item of two empty paragraphs", list(item(EMPTY, EMPTY)), "* w\n\n  *\n\n"],
  ["an empty paragraph above words", list(item(EMPTY, EMPTY, words("x"))), "* w\n  * x\n"],
  [
    "two empty paragraphs above a list",
    list(item(EMPTY, EMPTY, list(item(words("y"))))),
    "* w\n  * * y\n",
  ],
  ["a quote with an empty item", quote(list(item(EMPTY))), "* w\n  >\n  > *\n"],
  [
    "a quote in a quote with an empty item",
    quote(quote(list(item(EMPTY), item(words("v"))))),
    "* w\n  >\n  > > *\n  > > * v\n",
  ],
  [
    "a quote with an empty paragraph above words",
    quote(list(item(EMPTY, words("x")))),
    "* w\n  > * x\n",
  ],
  [
    "a quote with an empty paragraph above a quote",
    quote(list(item(EMPTY, quote(words("y"))))),
    "* w\n  > * > y\n",
  ],
  ["a footnote with an empty item", footnote(list(item(EMPTY))), "* w\n\n  [^f]: *\n"],
  [
    "a footnote with an empty item in a quote",
    footnote(quote(list(item(EMPTY)))),
    "* w\n\n  [^f]: > *\n",
  ],
  [
    "a footnote with an empty paragraph above a quote",
    footnote(list(item(EMPTY, quote(words("y"))))),
    "* w\n  [^f]: * > y\n",
  ],
];

describe("right below an item's words", () => {
  test.each(BELOW_WORDS)("%s stays what it is", (_name, block, text) => {
    const written = write({ type: "doc", content: [list(item(words("w"), block))] });
    expect(written).toBe(text);
    expect(engine.parseMarkdown(written).textContent).toBe(
      documentFromJSON(engine.schema, {
        type: "doc",
        content: [list(item(words("w"), block))],
      }).textContent
    );
  });
});

describe.each(Object.entries(LISTS))("a list %s", (_place, texts) => {
  test.each(texts)("%j keeps its spacing and its words", (text) => {
    const written = write(engine.parseMarkdown(text).toJSON() as DocumentJSON);
    expect(read(written), written).toBe(read(text));
  });

  test("the live editor writes each of them as the headless engine does", async () => {
    await withMarksEditor(
      "",
      ({ handle }) => {
        for (const text of texts) {
          const held = engine.parseMarkdown(text).toJSON() as DocumentJSON;
          handle.setDocumentJSON(held);
          expect(withoutTypedBlockIds(handle.getMarkdown())).toBe(
            withoutTypedBlockIds(write(held))
          );
        }
      },
      { blockSchema: serverBlockSchema }
    );
  });
});
