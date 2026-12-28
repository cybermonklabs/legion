import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { JSON_REQUEST_MAX_BYTES } from "@legion/contracts/dispatch-api-constants";
import { createHeadlessProof } from "../src/lib-headless";
import { blockQuoteRange } from "../src/quote-anchor";
import { quoteSourceRange } from "../src/quote-source-range";

const proof = createHeadlessProof();
const encoding =
  '[["heading",3],["second",6],[[0,"heading","heading","",["2"],null],[1,"text","","ledger",null,[["strong"]]],[0,"ordered_list","list","",null,null],[1,"list_item","item","",["","4"],null],[2,"paragraph","inside","",null,null],[3,"image","","",["/one.png","picture",""],null],[3,"hardbreak","","",["true"],null],[3,"text","","A<>&\\u2028\\u2029",null,null],[0,"paragraph","second","",null,null],[1,"text","","mirror",null,null]]]\n';

async function mixed() {
  const { schema } = await proof;
  return schema.nodeFromJSON({
    type: "doc",
    content: [
      { type: "paragraph", attrs: { blockId: "distant" }, content: [{ type: "text", text: "Out" }] },
      {
        type: "heading",
        attrs: { blockId: "heading", level: 2 },
        content: [
          { type: "text", text: "📒 " },
          { type: "text", text: "ledger", marks: [{ type: "strong" }] },
        ],
      },
      {
        type: "ordered_list",
        attrs: { blockId: "list", order: 4 },
        content: [
          {
            type: "list_item",
            attrs: { blockId: "item" },
            content: [
              {
                type: "paragraph",
                attrs: { blockId: "inside" },
                content: [
                  { type: "image", attrs: { src: "/one.png", alt: "picture" } },
                  { type: "hardbreak", attrs: { isInline: true } },
                  { type: "text", text: "A<>&\u2028\u2029" },
                ],
              },
            ],
          },
        ],
      },
      {
        type: "paragraph",
        attrs: { blockId: "second" },
        content: [{ type: "text", text: "mirror follows" }],
      },
      { type: "paragraph", attrs: { blockId: "after" }, content: [{ type: "text", text: "After" }] },
    ],
  });
}

test("reads only the selected heading, nested list and paragraph, with UTF-16 offsets and leaves", async () => {
  const doc = await mixed();
  expect(quoteSourceRange(doc, 9, 37)).toEqual({
    start: { block_id: "heading", offset: 3 },
    end: { block_id: "second", offset: 6 },
    sha256: createHash("sha256").update(encoding).digest("hex"),
  });
});

test("ending at the next paragraph's start excludes that paragraph", async () => {
  const doc = await mixed();
  const expected = quoteSourceRange(doc, 9, 45);
  expect(expected?.end).toEqual({ block_id: "second", offset: 14 });
  expect(quoteSourceRange(doc, 9, 47)).toEqual(expected);
});

test("front matter uses the source verifier because its editor node forbids marks", async () => {
  const { schema } = await proof;
  const doc = schema.nodeFromJSON({
    type: "doc",
    content: [
      {
        type: "frontmatter",
        attrs: { blockId: "metadata" },
        content: [{ type: "text", text: "---\ntitle: Keep me\n---" }],
      },
    ],
  });
  expect(blockQuoteRange(doc, 12, 19)).toBeUndefined();
  const source = quoteSourceRange(doc, 12, 19);
  expect(source?.start).toEqual({ block_id: "metadata", offset: 11 });
  expect(source?.end).toEqual({ block_id: "metadata", offset: 18 });
});

test("a dense selected fragment does not duplicate the reply text in the request", async () => {
  const { schema } = await proof;
  const line = "A plain sentence for the quote. ".repeat(300);
  const paragraphs = Array.from({ length: 2 }, (_, index) => ({
    type: "paragraph",
    attrs: { blockId: `long-block-${index}` },
    content: [{ type: "text", text: line }],
  }));
  const doc = schema.nodeFromJSON({ type: "doc", content: paragraphs });
  const quote = paragraphs.map(() => `> ${line.trimEnd()}`).join("\n>\n");
  const reply = Array.from({ length: 79 }, () => "Regular words ".repeat(1_000).slice(0, 13_000));
  const body = [quote, ...reply].join("\n\n");
  const sourceRange = quoteSourceRange(doc, 0, doc.content.size);
  expect(sourceRange?.end).toEqual({ block_id: "long-block-1", offset: line.length });
  const wire = JSON.stringify({ body, anchor: { artifact: "artifact", source_range: sourceRange } });
  expect(wire.length).toBeLessThan(JSON_REQUEST_MAX_BYTES);
  expect(wire.length - body.length).toBeLessThan(1_000);
  expect(JSON.stringify({ body, fragment: paragraphs }).length).toBeGreaterThan(JSON_REQUEST_MAX_BYTES);
});
