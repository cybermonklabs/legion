import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { blockIdOf, createHeadlessProof, isIdentifiedBlock } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const CORPUS: readonly { readonly name: string; readonly markdown: string }[] = [
  {
    name: "every block that carries an id",
    markdown: [
      "---",
      "title: Corpus",
      "---",
      "",
      "# Heading",
      "",
      "A paragraph with **strong**, *emphasis*, `code`, ~~struck~~ and a [link](https://example.com).",
      "",
      "> A quote.",
      "",
      "```ts",
      "const x = 1;",
      "```",
      "",
      "***",
      "",
      "* one",
      "* two",
      "  * nested",
      "",
      "1. first",
      "2. second",
      "",
      "| a | b |",
      "| - | - |",
      "| 1 | 2 |",
      "",
    ].join("\n"),
  },
  {
    name: "typed blocks keep their ids",
    markdown: [
      ':::callout{#callout-1 kind="warning" title="Read this"}',
      "Body text.",
      ":::",
      "",
      ":::plan_task{#t1}",
      "Read the open asks and draw them.",
      ":::",
      "",
      ':::decision{#d1 replaced="false"}',
      "Ship behind a flag.",
      ":::",
      "",
    ].join("\n"),
  },
  {
    name: "an ask with its choices",
    markdown: [
      ':::ask{#ask-1 urgency="high" multiple="false"}',
      "Which transport?",
      "",
      "* REST",
      "* gRPC",
      ":::",
      "",
    ].join("\n"),
  },
  {
    name: "task lists",
    markdown: ["* [ ] open task", "* [x] done task", "  * [ ] nested task", ""].join("\n"),
  },
  {
    name: "an ordered task list",
    markdown: ["1. [x] first", "2. [ ] second", ""].join("\n"),
  },
  {
    name: "footnotes",
    markdown: [
      "A sentence with a note.[^note] And another[^two].",
      "",
      "[^note]: The note.",
      "",
      "[^two]: A note of two paragraphs.",
      "",
      "    Its second paragraph.",
      "",
    ].join("\n"),
  },
  {
    name: "proof marks",
    markdown: [
      'A <span data-proof="comment" data-id="c1" data-by="user:alice">commented</span> word.',
      "",
      'A <span data-proof="suggestion" data-id="s1" data-by="user:bob" data-kind="insert">suggested</span> word.',
      "",
      'A <span data-proof="flagged" data-id="f1" data-by="user:carol">flagged</span> word.',
      "",
      'An <span data-proof="approved" data-id="p1" data-by="user:dan">approved</span> word.',
      "",
      'An <span data-proof="authored" data-proof-id="a1" data-by="human:erin">authored</span> word.',
      "",
      'An <span data-dispatch="ask" data-id="q1" data-by="user:fay">asked</span> word.',
      "",
    ].join("\n"),
  },
  {
    name: "nested proof marks",
    markdown: [
      'Two <span data-proof="comment" data-id="c1" data-by="user:alice">readers <span data-proof="comment" data-id="c2" data-by="user:bob">commented</span> here</span>.',
      "",
    ].join("\n"),
  },
];

const COVERED_NODES = [
  "frontmatter",
  "heading",
  "paragraph",
  "blockquote",
  "code_block",
  "hr",
  "bullet_list",
  "ordered_list",
  "list_item",
  "table",
  "table_header_row",
  "table_row",
  "table_header",
  "table_cell",
  "footnote_definition",
  "footnote_reference",
  "callout",
  "plan_task",
  "decision",
  "ask",
];

const COVERED_MARKS = [
  "strong",
  "emphasis",
  "inlineCode",
  "strike_through",
  "link",
  "proofComment",
  "proofSuggestion",
  "proofFlagged",
  "proofApproved",
  "proofAuthored",
  "dispatchAsk",
];

function blockIdProblems(doc: ProseMirrorNode): string[] {
  const problems: string[] = [];
  const seen = new Set<string>();
  doc.descendants((node) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    if (id === null) problems.push(`${node.type.name} carries no block id`);
    else if (seen.has(id)) problems.push(`${node.type.name} repeats block id ${id}`);
    else seen.add(id);
  });
  return problems;
}

function coverage(docs: readonly ProseMirrorNode[]): { nodes: Set<string>; marks: Set<string> } {
  const nodes = new Set<string>();
  const marks = new Set<string>();
  for (const doc of docs) {
    doc.descendants((node) => {
      nodes.add(node.type.name);
      if (node.type.name === "list_item" && typeof node.attrs.checked === "boolean") {
        nodes.add(`list_item checked=${node.attrs.checked}`);
      }
      for (const mark of node.marks) marks.add(mark.type.name);
    });
  }
  return { nodes, marks };
}

function expectCovered(docs: readonly ProseMirrorNode[]): void {
  const { nodes, marks } = coverage(docs);
  expect(
    [...COVERED_NODES, "list_item checked=true", "list_item checked=false"].filter(
      (name) => !nodes.has(name)
    ),
    "the corpus reaches every node it names"
  ).toEqual([]);
  expect(
    COVERED_MARKS.filter((name) => !marks.has(name)),
    "the corpus reaches every mark it names"
  ).toEqual([]);
}

test("the headless engine writes each corpus document back byte for byte", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const failures: string[] = [];
  const docs: ProseMirrorNode[] = [];
  for (const { name, markdown } of CORPUS) {
    const doc = engine.parseMarkdown(markdown);
    docs.push(doc);
    const written = engine.serializeMarkdown(doc);
    if (written !== markdown) failures.push(`${name}: wrote ${JSON.stringify(written)}`);
    for (const problem of blockIdProblems(doc)) failures.push(`${name}: ${problem}`);
  }
  expect(failures, failures.join("\n")).toEqual([]);
  expectCovered(docs);
});

test("the live editor writes each corpus document back byte for byte", async () => {
  const failures: string[] = [];
  const docs: ProseMirrorNode[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      for (const { name, markdown } of CORPUS) {
        handle.setMarkdown(markdown);
        const doc = handle.view.state.doc;
        docs.push(doc);
        const written = handle.getMarkdown();
        if (written !== markdown) failures.push(`${name}: wrote ${JSON.stringify(written)}`);
        for (const problem of blockIdProblems(doc)) failures.push(`${name}: ${problem}`);
      }
    },
    { blockSchema: serverBlockSchema }
  );
  expect(failures, failures.join("\n")).toEqual([]);
  expectCovered(docs);
});

test("the live editor and the headless engine read the corpus into one schema", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    "",
    ({ handle }) => {
      const live = handle.view.state.schema;
      expect(Object.keys(engine.schema.nodes), "node types, in order").toEqual(
        Object.keys(live.nodes)
      );
      expect(Object.keys(engine.schema.marks), "mark types, in order").toEqual(
        Object.keys(live.marks)
      );
      const identified = (schema: typeof live) =>
        Object.values(schema.nodes)
          .filter((type) => type.spec.attrs !== undefined && "blockId" in type.spec.attrs)
          .map((type) => type.name);
      expect(identified(engine.schema), "the node types that carry a block id").toEqual(
        identified(live)
      );
      type Json = { type?: string; attrs?: Record<string, unknown>; content?: Json[] };
      const normalized = (node: Json): Json => ({
        ...node,
        ...(node.attrs === undefined
          ? {}
          : {
              attrs: Object.fromEntries(
                Object.entries(node.attrs)
                  .filter(
                    ([key]) => key !== "blockId" && !(node.type === "heading" && key === "id")
                  )
                  .map(([key, value]) => [
                    key,
                    key === "alignment" && value === null ? "none" : value,
                  ])
              ),
            }),
        ...(node.content === undefined ? {} : { content: node.content.map(normalized) }),
      });
      const strip = (doc: ProseMirrorNode) => JSON.stringify(normalized(doc.toJSON() as Json));
      for (const { name, markdown } of CORPUS) {
        handle.setMarkdown(markdown);
        expect(strip(handle.view.state.doc), name).toBe(strip(engine.parseMarkdown(markdown)));
      }
    },
    { blockSchema: serverBlockSchema }
  );
});
