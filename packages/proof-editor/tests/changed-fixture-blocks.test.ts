import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const paragraph = (text?: string): DocumentJSON => ({
  type: "paragraph",
  ...(text === undefined ? {} : { content: [{ type: "text", text }] }),
});
const definition: DocumentJSON = {
  type: "footnote_definition",
  attrs: { label: "note" },
  content: [paragraph("a")],
};
const list = (content: DocumentJSON[], ordered = false): DocumentJSON => ({
  type: ordered ? "ordered_list" : "bullet_list",
  attrs: { spread: false, ...(ordered ? { order: 1 } : {}) },
  content: [{ type: "list_item", attrs: { spread: false, checked: null }, content }],
});
const quoted = (markdown: string) =>
  markdown
    .replace(/^(?=.)/gm, "> ")
    .replace(/^$/gm, ">")
    .replace(/>$/, "");

function tree(node: ProseMirrorNode): unknown {
  const { blockId: _, spread: __, label, listType: ___, ...attrs } = node.attrs;
  return {
    type: node.type.name,
    attrs: node.type.name === "footnote_definition" ? { ...attrs, label } : attrs,
    ...(node.text === undefined ? {} : { text: node.text }),
    content: node.content.content.map(tree),
    marks: node.marks.map((mark) => ({ type: mark.type.name, attrs: mark.attrs })),
  };
}

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});
const writers = {
  headless: async (doc: DocumentJSON) =>
    engine.serializeMarkdown(documentFromJSON(engine.schema, doc)),
  live: async (doc: DocumentJSON) => {
    let markdown = "";
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(doc);
        markdown = handle.getMarkdown();
      },
      { blockSchema: serverBlockSchema }
    );
    return markdown;
  },
};

const fixtures: { name: string; pm_json: DocumentJSON }[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);
for (const [cause, name, index] of [
  ["C", "list-spacing-in-containers", 56],
  ["D", "quoted-definition-first-items", 5],
] as const) {
  describe(`cause ${cause}: ${name} block ${index}`, () => {
    for (const [writer, write] of Object.entries(writers)) {
      test(writer, async () => {
        const fixture = fixtures.find((fixture) => fixture.name === name);
        const block = fixture?.pm_json.content?.[index];
        if (block === undefined) throw new Error(`missing ${name} block ${index}`);
        const doc: DocumentJSON = { type: "doc", content: [block] };
        const markdown = await write(doc);
        expect(tree(engine.parseMarkdown(markdown)), markdown).toEqual(
          tree(documentFromJSON(engine.schema, doc))
        );
      });
    }
  });
}

for (const marker of ["-", "*", "1."]) {
  for (const quote of [false, true]) {
    for (const family of [
      "C empty",
      "D empty",
      "D words first",
      "D words both",
      "C words control",
    ]) {
      const control = family === "C words control";
      const nested = family.startsWith("D");
      const first = paragraph(family.includes("words") ? "P" : undefined);
      const middle = nested
        ? list([paragraph(family === "D words both" ? "Q" : undefined), definition])
        : definition;
      const blocks = [
        ...(marker === "*" ? [list([paragraph("A")])] : []),
        list([first, middle, paragraph("tail")], marker === "1."),
      ];
      const doc: DocumentJSON = {
        type: "doc",
        content: quote ? [{ type: "blockquote", content: blocks }] : blocks,
      };
      describe(`${family}, under ${marker}, ${quote ? "in a quote" : "top level"}`, () => {
        for (const [writer, write] of Object.entries(writers)) {
          test(writer, async () => {
            const markdown = await write(doc);
            if (control) {
              const prefix = marker === "1." ? "1." : marker === "*" ? "-" : "*";
              const indent = marker === "1." ? "   " : "  ";
              const unchanged = `${marker === "*" ? "* A\n\n" : ""}${prefix} P\n${indent}[^note]: a\n${indent}tail\n`;
              expect(markdown).toBe(quote ? quoted(unchanged) : unchanged);
            } else {
              expect(tree(engine.parseMarkdown(markdown)), markdown).toEqual(
                tree(documentFromJSON(engine.schema, doc))
              );
            }
          });
        }
      });
    }
  }
}
