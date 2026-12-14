import { beforeAll, expect, test } from "bun:test";
import type { DocumentJSON } from "../src/document-json";
import { createEngineHost, type EngineHost } from "../src/engine-host";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

let browser: HeadlessProofEditor;
let server: EngineHost;
beforeAll(async () => {
  browser = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
  server = createEngineHost(serverBlockSchema);
  await server.ready;
});

const rows = [
  {
    name: "a mention upload",
    source: "Ask [@session:abc](dispatch://agent/abc) about \\e.\n",
    browser: "Ask [@session\\:abc](dispatch://agent/abc) about \\e.\n",
    server: "Ask [@session:abc](dispatch://agent/abc) about \\e.\n",
  },
  {
    name: "an ordinary label",
    source: "[section:alpha](target)\n",
    browser: "[section\\:alpha](target)\n",
    server: "[section:alpha](target)\n",
  },
  {
    name: "a marked label",
    source: "[**section:alpha**](target)\n",
    browser: "[**section\\:alpha**](target)\n",
    server: "[**section:alpha**](target)\n",
  },
  {
    name: "an address destination under other words",
    source: "[section:alpha](h2\\:abc)\n",
    browser: "[section\\:alpha](h2\\:abc)\n",
    server: "[section:alpha](h2:abc)\n",
  },
  {
    name: "an address label",
    source: "[h2\\:abc](h2\\:abc)\n",
    browser: "[h2\\:abc](h2\\:abc)\n",
    server: "[h2:abc](h2:abc)\n",
  },
  {
    name: "a titled address label",
    source: '[h2\\:abc](h2\\:abc "t")\n',
    browser: '[h2\\:abc](h2\\:abc "t")\n',
    server: '[h2:abc](h2:abc "t")\n',
  },
  {
    name: "a protocol colon in a label",
    source: "[https://example.test](target)\n",
    browser: "[https://example.test](target)\n",
    server: "[https://example.test](target)\n",
  },
  {
    name: "a colon outside the label",
    source: "[section:alpha](target) p\\:alpha\n",
    browser: "[section\\:alpha](target) p\\:alpha\n",
    server: "[section:alpha](target) p\\:alpha\n",
  },
  {
    name: "a title colon",
    source: '[section:alpha](target "title:alpha")\n',
    browser: '[section\\:alpha](target "title\\:alpha")\n',
    server: '[section:alpha](target "title\\:alpha")\n',
  },
  {
    name: "an image alt colon",
    source: "![section:alpha](h2:abc)\n",
    browser: "![section\\:alpha](h2\\:abc)\n",
    server: "![section\\:alpha](h2\\:abc)\n",
  },
] as const;

const policy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

for (const row of rows) {
  for (const caller of ["browser", "server"] as const) {
    test(`${caller} link-label colon: ${row.name}`, () => {
      const tree = browser.parseMarkdown(row.source);
      const doc = tree.toJSON() as DocumentJSON;
      let written: string;
      if (caller === "browser") written = browser.serializeMarkdown(tree);
      else {
        const answer = server.call({ op: "write", doc });
        if (!("markdown" in answer)) throw new Error(JSON.stringify(answer));
        written = answer.markdown;
      }
      expect(written).toBe(row[caller]);
      expect(browser.parseMarkdown(written).toJSON()).toEqual(doc);
      const reading = server.call({ op: "read", markdown: written, policy });
      if (!("doc" in reading)) throw new Error(JSON.stringify(reading));
      expect(reading.doc).toEqual(doc);
    });
  }
}

test("the live writer keeps its frozen label and destination colons", async () => {
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const row of rows) {
        handle.setDocumentJSON(browser.parseMarkdown(row.source).toJSON() as DocumentJSON);
        expect(handle.getMarkdown(), row.name).toBe(row.browser);
      }
    },
    { blockSchema: serverBlockSchema }
  );
});

test("a refused directive line stays refused in both caller paths", () => {
  const markdown = ':name{a="b"} [section:alpha](target)\n';
  expect(() => browser.parseMarkdown(markdown)).toThrow();
  expect(server.call({ op: "read", markdown, policy })).toHaveProperty("refusal");
});
