import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

type Rows = readonly (readonly [markdown: string, stored: string])[];

const STORED: Readonly<Record<string, Rows>> = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/reads-as-the-server.json",
      import.meta.url
    ),
    "utf8"
  )
);

function drawn(node: ProseMirrorNode): string {
  const { attrs, text } = node;
  const { name } = node.type;
  if (text !== undefined) {
    const link = node.marks.find((mark) => mark.type.name === "link")?.attrs;
    const title = link?.title ? ` ${JSON.stringify(link.title)}` : "";
    return `${JSON.stringify(text)}${link === undefined ? "" : `(${link.href}${title})`}`;
  }
  if (name === "image") return `image(${attrs.src}${attrs.link ? ` ${attrs.link}` : ""})`;
  if (name === "html") return `html(${JSON.stringify(attrs.value)})`;
  const spaced = name === "list_item" && attrs.spread ? "spaced " : "";
  const box = typeof attrs.checked === "boolean" ? (attrs.checked ? "done " : "open ") : "";
  return `${spaced}${box}${name}[${node.children.map(drawn).join(" ")}]`;
}

for (const [rule, texts] of Object.entries(STORED)) {
  const stored = texts.map(([markdown, blocks]) => [markdown, `doc[${blocks}]`]);

  test(`the headless engine reads what the server stores: ${rule}`, async () => {
    for (const readOnly of [false, true]) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema, readOnly });
      expect(texts.map(([markdown]) => [markdown, drawn(engine.parseMarkdown(markdown))])).toEqual(
        stored
      );
    }
  });

  test(`the live editor loads what the server stores: ${rule}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        const loaded = texts.map(([markdown]) => {
          handle.setMarkdown(markdown);
          return [markdown, drawn(view.state.doc)];
        });
        expect(loaded).toEqual(stored);
      },
      { blockSchema: serverBlockSchema }
    );
  });
}

test("a definition elsewhere leaves the spacing of an item with an HTML block as it is", async () => {
  const { parseMarkdown } = await createHeadlessProof({
    blockSchema: serverBlockSchema,
    readOnly: true,
  });
  const item = "- a\n  <!-- c -->\n  b\n\n";
  const inline = drawn(parseMarkdown(`${item}[z](/u)`));
  expect(inline).toContain("bullet_list[list_item[");
  expect(drawn(parseMarkdown(`${item}[z][r]\n\n[r]: /u`))).toBe(inline);
});

test("empty brackets after a link stay text", async () => {
  const { parseMarkdown } = await createHeadlessProof({ readOnly: true });
  expect(drawn(parseMarkdown("[a][ ] b\n\n[a]: /w"))).toBe('doc[paragraph["a"(/w) "[ ] b"]]');
});
