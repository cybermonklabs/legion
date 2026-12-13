import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

const text = (value: string): DocumentJSON => ({ type: "text", text: value });
const paragraph = (value: string): DocumentJSON => ({ type: "paragraph", content: [text(value)] });
const code = (value: string): DocumentJSON => ({ type: "code_block", content: [text(value)] });
const definition = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "footnote_definition",
  attrs: { label: "note" },
  content,
});
const item = (...content: DocumentJSON[]): DocumentJSON => ({
  type: "bullet_list",
  attrs: { spread: false },
  content: [
    {
      type: "list_item",
      attrs: { label: "•", listType: "bullet", spread: true, checked: null },
      content,
    },
  ],
});
const reference: DocumentJSON = {
  type: "paragraph",
  content: [text("Reference"), { type: "footnote_reference", attrs: { label: "note" } }, text(".")],
};
const codeText = "before\n  \nmiddle\n\t\nafter";

interface Row {
  name: string;
  tree: DocumentJSON;
  markdown: string;
  codeTexts?: string[];
}

const rows: Row[] = [
  {
    name: "definition at the top level",
    tree: {
      type: "doc",
      content: [reference, definition(paragraph("Definition."), code(codeText))],
    },
    markdown:
      "Reference[^note].\n\n[^note]: Definition.\n\n    ```\n    before\n  \n    middle\n\t\n    after\n    ```\n",
    codeTexts: ["before\n  \nmiddle\n\t\nafter"],
  },
  {
    name: "definition inside a list item",
    tree: {
      type: "doc",
      content: [
        reference,
        item(paragraph("Item."), definition(paragraph("Definition."), code(codeText))),
      ],
    },
    markdown:
      "Reference[^note].\n\n* Item.\n\n  [^note]: Definition.\n\n      ```\n      before\n    \n      middle\n  \t\n      after\n      ```\n",
    codeTexts: ["before\n  \nmiddle\n\t\nafter"],
  },
  {
    name: "definition inside a quote",
    tree: {
      type: "doc",
      content: [
        reference,
        { type: "blockquote", content: [definition(paragraph("Definition."), code(codeText))] },
      ],
    },
    markdown:
      "Reference[^note].\n\n> [^note]: Definition.\n>\n>     ```\n>     before\n>   \n>     middle\n> \t\n>     after\n>     ```\n",
    codeTexts: ["before\n  \nmiddle\n\t\nafter"],
  },
  {
    name: "list item inside a definition keeps the item's columns",
    tree: {
      type: "doc",
      content: [
        reference,
        definition(paragraph("Definition."), item(paragraph("Item."), code(codeText))),
      ],
    },
    markdown:
      "Reference[^note].\n\n[^note]: Definition.\n\n    * Item.\n\n      ```\n      before\n    \n      middle\n  \t\n      after\n      ```\n",
    codeTexts: ["before\n  \nmiddle\n\t\nafter"],
  },
  {
    name: "U+E000 code text cannot collide with the definition marker",
    tree: {
      type: "doc",
      content: [definition(paragraph("Definition."), code("before\n\uE000\n  \nafter"))],
    },
    markdown: "[^note]: Definition.\n\n    ```\n    before\n    \uE000\n  \n    after\n    ```\n",
    codeTexts: ["before\n\uE000\n  \nafter"],
  },
  {
    name: "control: words and an empty code line keep their bytes",
    tree: {
      type: "doc",
      content: [definition(paragraph("Definition."), code("before\n\nafter"))],
    },
    markdown: "[^note]: Definition.\n\n    ```\n    before\n\n    after\n    ```\n",
    codeTexts: ["before\n\nafter"],
  },
  {
    name: "control: spaces in an HTML block keep their bytes",
    tree: {
      type: "doc",
      content: [
        definition({
          type: "paragraph",
          content: [{ type: "html", attrs: { value: "<pre>\n  \n</pre>" } }],
        }),
      ],
    },
    markdown: "[^note]: <pre>\n      \n    </pre>\n",
  },
  {
    name: "control: a quote inside a definition keeps its code lines and bare quote line",
    tree: {
      type: "doc",
      content: [
        definition(paragraph("Definition."), {
          type: "blockquote",
          content: [code("before\n  \n\n\t\nafter")],
        }),
      ],
    },
    markdown:
      "[^note]: Definition.\n\n    > ```\n    > before\n    >   \n    >\n    > \t\n    > after\n    > ```\n",
    codeTexts: ["before\n  \n\n\t\nafter"],
  },
  {
    name: "control: code outside a definition keeps its spaces and tabs",
    tree: { type: "doc", content: [code("before\n  \n\t\nafter")] },
    markdown: "```\nbefore\n  \n\t\nafter\n```\n",
    codeTexts: ["before\n  \n\t\nafter"],
  },
];

function codeTexts(node: DocumentJSON): string[] {
  if (node.type === "code_block")
    return [(node.content ?? []).map((child) => child.text ?? "").join("")];
  return (node.content ?? []).flatMap(codeTexts);
}

let engine: HeadlessProofEditor;
beforeAll(async () => {
  engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
});

const writers = {
  headless: async (tree: DocumentJSON) =>
    engine.serializeMarkdown(documentFromJSON(engine.schema, tree)),
  live: async (tree: DocumentJSON) => {
    let markdown = "";
    await withMarksEditor(
      "",
      ({ handle }) => {
        handle.setDocumentJSON(tree);
        markdown = handle.getMarkdown();
      },
      { blockSchema: serverBlockSchema }
    );
    return markdown;
  },
};

for (const row of rows) {
  describe(row.name, () => {
    for (const [writer, write] of Object.entries(writers)) {
      test(writer, async () => {
        const markdown = await write(row.tree);
        const actual = {
          markdown,
          codeTexts:
            row.codeTexts === undefined
              ? undefined
              : codeTexts(engine.parseMarkdown(markdown).toJSON()),
        };
        expect(actual).toEqual({ markdown: row.markdown, codeTexts: row.codeTexts });
      });
    }
  });
}

const fixtureBlocks = [
  ["fence-indented-over-shorter-whitespace-lines", "4.1"],
  ["fenced-code-whitespace-lines-short-of-the-fence-indent", "19.0"],
  ["footnote-block-indents", "15.0.0"],
  ["generated-indented-code-g21-g10436-round6", "1.1.1.1"],
  ["generated-indented-code-g21-g6243-round6", "1.0.2.0"],
  ["generated-indented-code-g21-g7991-round6", "1.0.2.0.0.0"],
  ["generated-indented-code-g21-g9089-round6", "6.0.1.2.0.0"],
  ["generated-indented-code-g22-g4026-round6", "1.0"],
  ["generated-indented-code-g22-g9654-round6", "4.0.0"],
  ["indented-code-trailing-whitespace-lines", "24.1"],
  ["list-item-code-blank-lines", "17.0.0.1.0"],
  ["list-item-code-blank-lines", "19.0.1.0"],
] as const;

const fixtures: { name: string; pm_json: DocumentJSON }[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

for (const [name, path] of fixtureBlocks) {
  describe(`${name} code at ${path}`, () => {
    for (const [writer, write] of Object.entries(writers)) {
      test(writer, async () => {
        const fixture = fixtures.find((entry) => entry.name === name);
        if (fixture === undefined) throw new Error(`missing fixture ${name}`);
        let block = fixture.pm_json;
        for (const index of path.split(".")) {
          const child = block.content?.[Number(index)];
          if (child === undefined) throw new Error(`missing code block ${path} in ${name}`);
          block = child;
        }
        expect(block.type).toBe("code_block");
        const markdown = await write(fixture.pm_json);
        expect(codeTexts(engine.parseMarkdown(markdown).toJSON())).toEqual(
          codeTexts(fixture.pm_json)
        );
      });
    }
  });
}
