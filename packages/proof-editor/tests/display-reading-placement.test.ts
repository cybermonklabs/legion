import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json.js";
import { createEngineHost, type EngineHost, type SyntaxNode } from "../src/engine-host.js";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

type BrowserAnswer = { readonly tree: DocumentJSON } | { readonly error: string };
type Mode = "latest" | "version" | "body";
interface PlacementRow {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DocumentJSON;
  readonly version: DocumentJSON;
  readonly body: DocumentJSON;
  readonly browser: Readonly<Record<string, BrowserAnswer>>;
}
const fixtures: { readonly rows: readonly PlacementRow[] } = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/display-reading-placement.json",
      import.meta.url
    ),
    "utf8"
  )
);

let host: EngineHost;
let normalizer: HeadlessProofEditor;
beforeAll(async () => {
  host = createEngineHost(serverBlockSchema);
  await host.ready;
  normalizer = await createHeadlessProof({ blockSchema: serverBlockSchema, blockId: null });
});

const policy = (mode: Mode, displayMisplaced = true) => ({
  softBreaks: "space" as const,
  rawHtml: mode === "body" ? ("text" as const) : ("refuse" as const),
  typedBlocks: mode === "version" ? ("live" as const) : ("readOnly" as const),
  mintIds: false,
  displayHTML: mode !== "body",
  displayMisplaced,
});

for (const row of fixtures.rows) {
  for (const mode of ["latest", "version", "body"] as const) {
    test(`server display ${mode}: ${row.name}`, () => {
      const answer = host.call({ op: "read", markdown: row.markdown, policy: policy(mode) });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(normalizer.schema, row[mode]).toJSON()
      );
    });
  }
}

test("placement fixture covers every server and browser witness", () => {
  expect(fixtures.rows).toHaveLength(35);
  for (const row of fixtures.rows) expect(Object.keys(row.browser)).toHaveLength(4);
});

for (const [name, options, softBreaks, rawHtml] of [
  ["browser-readOnly", { readOnly: true }, "space", "refuse"],
  ["browser-body", { readOnly: true }, "space", "text"],
  ["browser-live-import", { typedBlocks: "live" }, "space", "refuse"],
  ["browser-live-paste", { typedBlocks: "live" }, "inline", "refuse"],
] as const) {
  test(`${name} keeps its existing answers separately from server display`, async () => {
    const engine = await createHeadlessProof({
      blockSchema: serverBlockSchema,
      blockId: null,
      ...options,
    });
    for (const row of fixtures.rows) {
      let actual: BrowserAnswer;
      try {
        actual = { tree: engine.parseMarkdown(row.markdown, softBreaks, rawHtml, false).toJSON() };
      } catch (error) {
        actual = { error: String(error) };
      }
      const expected = row.browser[name];
      if (expected === undefined) throw new Error(`missing ${name} witness for ${row.name}`);
      expect({ name: row.name, answer: actual }).toEqual({ name: row.name, answer: expected });
    }
  });
}

test("server display placement policy does not leak between reads", () => {
  const row = fixtures.rows.find((candidate) => candidate.name === "existing-placement-test:quote");
  if (row === undefined) throw new Error("missing quoted reading witness");
  for (const mode of ["latest", "version", "body"] as const) {
    for (const displayMisplaced of [true, false, true, false]) {
      const answer = host.call({
        op: "read",
        markdown: row.markdown,
        policy: policy(mode, displayMisplaced),
      });
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      const browserName =
        mode === "version"
          ? "browser-live-import"
          : mode === "body"
            ? "browser-body"
            : "browser-readOnly";
      const browser = row.browser[browserName];
      if (browser === undefined || !("tree" in browser))
        throw new Error("missing browser quote tree");
      const expected = displayMisplaced ? row[mode] : browser.tree;
      expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
        documentFromJSON(normalizer.schema, expected).toJSON()
      );
    }
  }
});

test("server strict placement and unknown-node refusals stay unchanged", () => {
  for (const name of ["existing-placement-test:document", "existing-placement-test:quote"]) {
    const row = fixtures.rows.find((candidate) => candidate.name === name);
    if (row === undefined) throw new Error(`missing ${name} witness`);
    const answer = host.call({
      op: "read",
      markdown: row.markdown,
      policy: { softBreaks: "space", rawHtml: "refuse", typedBlocks: "strict", mintIds: false },
    });
    expect(answer).toMatchObject({ refusal: { message: expect.stringContaining("reading") } });
  }
  expect(() =>
    documentFromJSON(normalizer.schema, { type: "doc", content: [{ type: "no_such_node" }] })
  ).toThrow();
  expect(
    host.call({ op: "write", doc: { type: "doc", content: [{ type: "no_such_node" }] } })
  ).toHaveProperty("error");
});

test("independent display spans share one element budget", () => {
  const markdown = "Before.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n\nAfter.\n";
  const limited = (remaining: number) =>
    host.call({
      op: "read",
      markdown,
      policy: {
        ...policy("latest"),
        elements: { remaining, server: 0, limit: 20, nodes: 0 },
      },
    });
  expect(limited(20)).toMatchObject({ doc: { type: "doc" }, elements: 20 });
  expect(limited(19)).toMatchObject({ refusal: { kind: "elements" } });
});

test("reread syntax keeps neighbouring code in the document's UTF-8 coordinates", () => {
  const markdown =
    "Before `α`.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n\nAfter `β`.\n";
  const answer = host.call({ op: "read", markdown, policy: policy("latest"), syntax: true });
  if (!("doc" in answer) || answer.syntax === undefined) throw new Error(JSON.stringify(answer));
  const codes: { from: number; to: number }[] = [];
  const visit = (node: SyntaxNode): void => {
    if (node.type === "inlineCode") codes.push({ from: node.from, to: node.to });
    for (const child of node.children ?? []) visit(child);
  };
  visit(answer.syntax);
  const encoder = new TextEncoder();
  const at = (value: string) => encoder.encode(markdown.slice(0, markdown.indexOf(value))).length;
  expect(codes).toEqual([
    { from: at("`α`"), to: at("`α`") + 4 },
    { from: at("`β`"), to: at("`β`") + 4 },
  ]);
});

test("a body span drawing nothing adds no empty paragraph between its neighbours", () => {
  const answer = host.call({
    op: "read",
    markdown: ":::reading{#r1}\nA reading.\n:::\n\n<!-- hidden -->\n\nAfter.\n",
    policy: policy("body"),
  });
  if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
  expect(documentFromJSON(normalizer.schema, answer.doc as DocumentJSON).toJSON()).toEqual(
    documentFromJSON(normalizer.schema, {
      type: "doc",
      content: [
        {
          type: "paragraph",
          content: [
            { type: "text", text: ":::reading{#r1}" },
            { type: "hardbreak", attrs: { isInline: false } },
            { type: "text", text: "A reading." },
            { type: "hardbreak", attrs: { isInline: false } },
            { type: "text", text: ":::" },
          ],
        },
        { type: "paragraph", content: [{ type: "text", text: "After." }] },
      ],
    }).toJSON()
  );
});
