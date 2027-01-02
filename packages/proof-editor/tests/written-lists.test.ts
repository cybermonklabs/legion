import { beforeAll, describe, expect, test } from "bun:test";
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
    "> [^f]: - a\n>\n>\n> p",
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
  ],
};

test.each([
  ["> - a\n>\n> - b\n>   - c\n>\n> - d", "> * a\n>\n> * b\n>   * c\n>\n> * d\n"],
  ["> [^f]: - a\n>\n> > q", "> [^f]: * a\n>\n> > q\n"],
  ["* > - a\n  >\n  p", "*\n  > * a\n\n  p\n"],
])("%j is written as %j", (text, written) => {
  expect(write(engine.parseMarkdown(text).toJSON() as DocumentJSON)).toBe(written);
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
