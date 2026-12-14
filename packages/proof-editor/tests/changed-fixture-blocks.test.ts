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

const code: DocumentJSON = {
  type: "code_block",
  attrs: { language: null },
  content: [{ type: "text", text: "x" }],
};
const definitionOf = (label: string, ...content: DocumentJSON[]): DocumentJSON => ({
  type: "footnote_definition",
  attrs: { label },
  content,
});
const quoting = (...content: DocumentJSON[]): DocumentJSON => ({ type: "blockquote", content });
// R5's footnote definitions, as writers_keep_tree_test.go names them, directly in the item or at
// the end of a quote: each writer keeps `tail`, or the block after the definition, a block of the
// item. The controls keep main's bytes.
const families: [string, DocumentJSON[]][] = [
  ["a definition after the item's words", [paragraph("P"), definition, paragraph("tail")]],
  ["a definition after an empty first paragraph", [paragraph(), definition, paragraph("tail")]],
  [
    "a sublist ending in a definition, words in both items",
    [paragraph("P"), list([paragraph("Q"), definition]), paragraph("tail")],
  ],
  [
    "a sublist ending in a definition, words in the item alone",
    [paragraph("P"), list([paragraph(), definition]), paragraph("tail")],
  ],
  [
    "a sublist ending in a definition, words in the sub-item alone",
    [paragraph(), list([paragraph("Q"), definition]), paragraph("tail")],
  ],
  [
    "a sublist ending in a definition, no words",
    [paragraph(), list([paragraph(), definition]), paragraph("tail")],
  ],
  [
    "a quote ending in a definition after the item's words",
    [paragraph("P"), quoting(definition), paragraph("tail")],
  ],
  [
    "a quote ending in a definition after an empty first paragraph",
    [paragraph(), quoting(definition), paragraph("tail")],
  ],
  [
    "a sublist ending in a quote ending in a definition, words in both items",
    [paragraph("P"), list([paragraph("Q"), quoting(definition)]), paragraph("tail")],
  ],
  [
    "a sublist ending in a quote ending in a definition, words in the item alone",
    [paragraph("P"), list([paragraph(), quoting(definition)]), paragraph("tail")],
  ],
  [
    "a sublist ending in a quote ending in a definition, words in the sub-item alone",
    [paragraph(), list([paragraph("Q"), quoting(definition)]), paragraph("tail")],
  ],
  [
    "a sublist ending in a quote ending in a definition, no words",
    [paragraph(), list([paragraph(), quoting(definition)]), paragraph("tail")],
  ],
  [
    "control: a quote ending in a definition ending in fenced code",
    [paragraph("P"), quoting(definitionOf("note", paragraph("a"), code)), paragraph("tail")],
  ],
  [
    "control: a definition ending in fenced code",
    [paragraph("P"), definitionOf("note", paragraph("a"), code), paragraph("tail")],
  ],
  [
    "control: a definition ending in a list whose item ends in fenced code",
    [
      paragraph("P"),
      definitionOf("note", paragraph("a"), list([paragraph("b"), code])),
      paragraph("tail"),
    ],
  ],
  [
    "control: a quote after a definition",
    [paragraph("P"), definition, { type: "blockquote", content: [paragraph("q")] }],
  ],
  ["control: fenced code after a definition", [paragraph("P"), definition, code]],
  [
    "control: a definition after a definition",
    [paragraph("P"), definition, definitionOf("other", paragraph("b"))],
  ],
];
/** Each control's writing by both browser writers at main. */
const writtenAtMain: Record<string, string> = {
  "control: a definition ending in fenced code, under -, top level":
    "* P\n  [^note]: a\n\n      ```\n      x\n      ```\n  tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under -, top level":
    "* P\n  [^note]: a\n\n      * b\n        ```\n        x\n        ```\n  tail\n",
  "control: a quote after a definition, under -, top level": "* P\n  [^note]: a\n  > q\n",
  "control: fenced code after a definition, under -, top level":
    "* P\n  [^note]: a\n  ```\n  x\n  ```\n",
  "control: a definition after a definition, under -, top level":
    "* P\n  [^note]: a\n  [^other]: b\n",
  "control: a definition ending in fenced code, under -, in a quote":
    "> * P\n>   [^note]: a\n>\n>       ```\n>       x\n>       ```\n>   tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under -, in a quote":
    "> * P\n>   [^note]: a\n>\n>       * b\n>         ```\n>         x\n>         ```\n>   tail\n",
  "control: a quote after a definition, under -, in a quote": "> * P\n>   [^note]: a\n>   > q\n",
  "control: fenced code after a definition, under -, in a quote":
    "> * P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n",
  "control: a definition after a definition, under -, in a quote":
    "> * P\n>   [^note]: a\n>   [^other]: b\n",
  "control: a definition ending in fenced code, under *, top level":
    "* A\n\n- P\n  [^note]: a\n\n      ```\n      x\n      ```\n  tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under *, top level":
    "* A\n\n- P\n  [^note]: a\n\n      * b\n        ```\n        x\n        ```\n  tail\n",
  "control: a quote after a definition, under *, top level": "* A\n\n- P\n  [^note]: a\n  > q\n",
  "control: fenced code after a definition, under *, top level":
    "* A\n\n- P\n  [^note]: a\n  ```\n  x\n  ```\n",
  "control: a definition after a definition, under *, top level":
    "* A\n\n- P\n  [^note]: a\n  [^other]: b\n",
  "control: a definition ending in fenced code, under *, in a quote":
    "> * A\n>\n> - P\n>   [^note]: a\n>\n>       ```\n>       x\n>       ```\n>   tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under *, in a quote":
    "> * A\n>\n> - P\n>   [^note]: a\n>\n>       * b\n>         ```\n>         x\n>         ```\n>   tail\n",
  "control: a quote after a definition, under *, in a quote":
    "> * A\n>\n> - P\n>   [^note]: a\n>   > q\n",
  "control: fenced code after a definition, under *, in a quote":
    "> * A\n>\n> - P\n>   [^note]: a\n>   ```\n>   x\n>   ```\n",
  "control: a definition after a definition, under *, in a quote":
    "> * A\n>\n> - P\n>   [^note]: a\n>   [^other]: b\n",
  "control: a definition ending in fenced code, under 1., top level":
    "1. P\n   [^note]: a\n\n       ```\n       x\n       ```\n   tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under 1., top level":
    "1. P\n   [^note]: a\n\n       * b\n         ```\n         x\n         ```\n   tail\n",
  "control: a quote after a definition, under 1., top level": "1. P\n   [^note]: a\n   > q\n",
  "control: fenced code after a definition, under 1., top level":
    "1. P\n   [^note]: a\n   ```\n   x\n   ```\n",
  "control: a definition after a definition, under 1., top level":
    "1. P\n   [^note]: a\n   [^other]: b\n",
  "control: a definition ending in fenced code, under 1., in a quote":
    "> 1. P\n>    [^note]: a\n>\n>        ```\n>        x\n>        ```\n>    tail\n",
  "control: a definition ending in a list whose item ends in fenced code, under 1., in a quote":
    "> 1. P\n>    [^note]: a\n>\n>        * b\n>          ```\n>          x\n>          ```\n>    tail\n",
  "control: a quote after a definition, under 1., in a quote":
    "> 1. P\n>    [^note]: a\n>    > q\n",
  "control: fenced code after a definition, under 1., in a quote":
    "> 1. P\n>    [^note]: a\n>    ```\n>    x\n>    ```\n",
  "control: a definition after a definition, under 1., in a quote":
    "> 1. P\n>    [^note]: a\n>    [^other]: b\n",
  "control: a quote ending in a definition ending in fenced code, under -, top level":
    "* P\n  > [^note]: a\n  >\n  >     ```\n  >     x\n  >     ```\n  tail\n",
  "control: a quote ending in a definition ending in fenced code, under -, in a quote":
    "> * P\n>   > [^note]: a\n>   >\n>   >     ```\n>   >     x\n>   >     ```\n>   tail\n",
  "control: a quote ending in a definition ending in fenced code, under *, top level":
    "* A\n\n- P\n  > [^note]: a\n  >\n  >     ```\n  >     x\n  >     ```\n  tail\n",
  "control: a quote ending in a definition ending in fenced code, under *, in a quote":
    "> * A\n>\n> - P\n>   > [^note]: a\n>   >\n>   >     ```\n>   >     x\n>   >     ```\n>   tail\n",
  "control: a quote ending in a definition ending in fenced code, under 1., top level":
    "1. P\n   > [^note]: a\n   >\n   >     ```\n   >     x\n   >     ```\n   tail\n",
  "control: a quote ending in a definition ending in fenced code, under 1., in a quote":
    "> 1. P\n>    > [^note]: a\n>    >\n>    >     ```\n>    >     x\n>    >     ```\n>    tail\n",
};

for (const marker of ["-", "*", "1."]) {
  for (const quote of [false, true]) {
    for (const [family, item] of families) {
      const name = `${family}, under ${marker}, ${quote ? "in a quote" : "top level"}`;
      const blocks = [
        ...(marker === "*" ? [list([paragraph("A")])] : []),
        list(item, marker === "1."),
      ];
      const doc: DocumentJSON = {
        type: "doc",
        content: quote ? [{ type: "blockquote", content: blocks }] : blocks,
      };
      describe(name, () => {
        for (const [writer, write] of Object.entries(writers)) {
          test(writer, async () => {
            const markdown = await write(doc);
            if (family.startsWith("control: ")) expect(markdown).toBe(writtenAtMain[name]);
            expect(tree(engine.parseMarkdown(markdown)), markdown).toEqual(
              tree(documentFromJSON(engine.schema, doc))
            );
          });
        }
      });
    }
  }
}
