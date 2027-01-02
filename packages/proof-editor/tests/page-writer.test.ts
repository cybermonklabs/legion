import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface StoredDocument {
  readonly name: string;
  readonly pm_json: DocumentJSON;
}

function testdata(name: string): unknown {
  return JSON.parse(
    readFileSync(
      new URL(`../../envoy/internal/dispatch/pmdoc/testdata/${name}`, import.meta.url),
      "utf8"
    )
  );
}

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: () => "b-1" });
});

const LOSES_ITS_ESCAPES = [
  "\\# a **b** c",
  "a \\`b\\` **c**",
  "a \\<b> **c**",
  "a \\[b](c) **d**",
  "a \\~~b~~ **c**",
  "a \\&copy; **c**",
  "- \\[ ] a **b**",
  "- [x] \\[ ] a **b**",
  "- [x] &#x20;**a** b",
  "| a \\| **b** |\n| - |",
  "| a |\n| - |\n| b \\| **c** |",
  "a&#32;",
  "[^b]: k\n\na \\[^b] **c** [^b]",
  "# a \\[b](c) **d**",
  "> 1. \\# a **b**",
  "\\---&#x20;\n\nb: c\n\n\\---&#x20;",
  "\\[b]: <https://x.test/>\n\na [b] **c**",
];

test.each(LOSES_ITS_ESCAPES)("the page writes %j so that it reads back", async (text) => {
  await withMarksEditor(
    text,
    ({ handle }) => {
      const written = handle.getMarkdown();
      expect(engine.parseMarkdown(written).toJSON(), written).toEqual(
        engine.parseMarkdown(text).toJSON()
      );
    },
    { blockSchema: serverBlockSchema }
  );
});

const READS_BACK_PLAIN = [
  "a [b] **c**",
  "a | b **c**",
  "[ ] a **b**",
  "* a\n\n  [ ] b **c**",
  "* [x] a [ ] **b**",
  "a [^b] **c**",
  "| a ~b **c** |\n| ---------- |",
  "# a [b] **c**",
  "# H\n\n\ufeff- [x] a **b**",
];

function besideAnEmptyParagraph(text: string): DocumentJSON {
  const { content = [], ...document } = engine.parseMarkdown(text).toJSON() as DocumentJSON;
  return { ...document, content: [{ type: "paragraph" }, ...content] };
}

test("the page keeps its plain spelling where that reads back, also beside an empty paragraph", async () => {
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const text of READS_BACK_PLAIN) {
        handle.setDocumentJSON(besideAnEmptyParagraph(text));
        expect(handle.getMarkdown().trim()).toBe(text);
      }
    },
    { blockSchema: serverBlockSchema }
  );
});

test("the page and the headless engine write the same text for each stored document", async () => {
  const fixtures = testdata("fixtures.json") as StoredDocument[];
  const { comparisonFixtures } = testdata("span-escape.json") as {
    comparisonFixtures: StoredDocument[];
  };
  const documents = [...fixtures, ...comparisonFixtures];
  expect(documents.length).toBeGreaterThanOrEqual(437 + 53);
  const otherwise: { name: string; page: string; headless: string }[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const { name, pm_json } of documents) {
        handle.setDocumentJSON(pm_json);
        const page = handle.getMarkdown();
        const headless = engine.serializeMarkdown(documentFromJSON(engine.schema, pm_json));
        if (page !== headless) otherwise.push({ name, page, headless });
      }
    },
    { blockSchema: serverBlockSchema }
  );
  expect(otherwise).toEqual([]);
});
