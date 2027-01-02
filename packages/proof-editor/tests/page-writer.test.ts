import { beforeAll, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { AllSelection } from "@milkdown/kit/prose/state";
import { defaultHandlers, type Handle } from "mdast-util-to-markdown";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { engineReader } from "../src/engine-reader.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { markdownWriterSettings, preparedRoot } from "../src/markdown-writer.js";
import { selectRange } from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { serializedSelection } from "./paste";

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
  "- [x] &#x20;**a** b",
  "| a \\| **b** |\n| - |",
  "| a |\n| - |\n| b \\| **c** |",
  "a&#32;",
  "[^b]: k\n\na \\[^b] **c** [^b]",
  "| a \\[^b\\|c] **d** [^b\\|c] |\n| - |\n\n[^b|c]: k",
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

const emphasized = (text: string, marker: string) => ({
  text,
  marks: [{ type: "emphasis", attrs: { marker } }],
});

test.each([
  ["a _b_", [emphasized("b", "_")]],
  ["a _b_*c*", [emphasized("b", "_"), emphasized("c", "*")]],
  ["a [b]", [{ text: "[b]\n" }]],
])("words that read alike in both spellings stay %j, as the page writes them", (spelling, rest) => {
  const content = [{ text: "a " }, ...rest].map((words) => ({ type: "text", ...words }));
  const document = { type: "doc", content: [{ type: "paragraph", content }] } as DocumentJSON;
  const written = engine.serializeMarkdown(documentFromJSON(engine.schema, document));
  expect(written.trimEnd()).toBe(spelling);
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

test("a paragraph whose trial reading fails is written with its escapes", () => {
  const document = engine.parseMarkdown("a [b] **c**");
  expect(engine.serializeMarkdown(document)).toBe("a [b] **c**\n");
  const parse = spyOn(engineReader, "parse").mockImplementation(() => {
    throw new RangeError("Maximum call stack size exceeded");
  });
  try {
    expect(engine.serializeMarkdown(document)).toBe("a \\[b] **c**\n");
  } finally {
    parse.mockRestore();
  }
});

test("a root handler of its own keeps the names of the footnotes through preparedRoot", () => {
  const text = "a \\[^b] **c** [^b] **(x)**&#x20BB7;**(y)**\n\n[^b]: k\n";
  const writtenBy = (root: Handle, document = text) => {
    const handlers = { ...markdownWriterSettings.handlers, root };
    const processor = unified()
      .use(remarkParse)
      .use(remarkGfm)
      .use(remarkStringify, { ...markdownWriterSettings, handlers });
    return String(processor.processSync(document));
  };
  expect(writtenBy(preparedRoot(defaultHandlers.root))).toBe(text);
  expect(writtenBy(preparedRoot(preparedRoot(defaultHandlers.root)))).toBe(text);
  for (const document of [text, "~~(x)~~&#x20BB7;\n"]) {
    expect(() => writtenBy(defaultHandlers.root, document)).toThrow("preparedRoot");
  }
});

const COMMENT_OPENS = '<span data-proof="comment" data-id="c1" data-by="user:alice">';
const COPIES: readonly (readonly [string, number, number, string])[] = [
  ["hello **world** foo", 1, 13, "hello **world** "],
  ["hello **world** foo", 6, 16, " **world** foo"],
  ["- hello **world** foo", 8, 15, "* **world** "],
  ["a **b**&#x20;\n\n&#x20;c **d** e", 2, 12, " **b**\n\nc **d** "],
  ["a&#x20;\\\n&#x20;**b** c", 1, 7, "a\\\n**b** "],
  ["a **b** `c `", 3, 7, "**b** `c `"],
  ["| hello **world** foo |\n| - |", 10, 16, "| **world** |\n| --------- |"],
  ["a **b**\n\n```\n c \n```", 3, 9, "**b**\n\n```\n c \n```"],
  [`foo ${COMMENT_OPENS} bar</span>`, 4, 6, "  "],
  [`foo ${COMMENT_OPENS} bar</span>`, 3, 7, "o  b"],
];

test.each(COPIES)("a copy of %j from %d to %d is %j", async (text, from, to, copied) => {
  await withMarksEditor(text, ({ view }) => {
    selectRange(view, from, to);
    expect(serializedSelection(view).text.replace(/\n$/, "")).toBe(copied);
  });
});

test.each([
  ["x **b**&#x20;", "x **b** "],
  ["| x **b**&#x20; |\n| - |", "| x **b** |\n| ------- |"],
])("a copy of all of %j is %j", async (text, copied) => {
  await withMarksEditor(text, ({ view }) => {
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    expect(serializedSelection(view).text).toBe(`${copied}\n`);
  });
});
