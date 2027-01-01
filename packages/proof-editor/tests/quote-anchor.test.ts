import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { createProofSchema } from "../src/proof-schema";
import { blockQuoteRange, quoteAnchor } from "../src/quote-anchor";

const schema = createProofSchema();

function doc(...paragraphs: (string | ProseMirrorNode[])[]): ProseMirrorNode {
  return schema.node(
    "doc",
    undefined,
    paragraphs.map((content, index) =>
      schema.node(
        "paragraph",
        { blockId: `block-${index + 1}` },
        typeof content === "string" ? (content === "" ? [] : [schema.text(content)]) : content
      )
    )
  );
}

function rangeOf(node: ProseMirrorNode, quote: string, nth = 0): { from: number; to: number } {
  const found: number[] = [];
  node.descendants((child, pos) => {
    for (let index = child.text?.indexOf(quote) ?? -1; index >= 0; ) {
      found.push(pos + index);
      index = child.text?.indexOf(quote, index + 1) ?? -1;
    }
    return true;
  });
  const from = found[nth];
  if (from === undefined) throw new Error(`no match ${nth} of ${quote}`);
  return { from, to: from + quote.length };
}

test("a selection's occurrence counts the matches before it across the document", () => {
  const document = doc("brown fox brown", "brown");
  const first = rangeOf(document, "brown", 0);
  const second = rangeOf(document, "brown", 1);
  const third = rangeOf(document, "brown", 2);
  expect(quoteAnchor(document, first.from, first.to)).toEqual({ occurrence: 0, quote: "brown" });
  expect(quoteAnchor(document, second.from, second.to)).toEqual({ occurrence: 1, quote: "brown" });
  expect(quoteAnchor(document, third.from, third.to)).toEqual({ occurrence: 2, quote: "brown" });
});

test("overlapping matches count, as the server's search steps one unit at a time", () => {
  const document = doc("aaaa");
  expect(quoteAnchor(document, 3, 5)).toEqual({ occurrence: 2, quote: "aa" });
});

test("text that does not run on reads as one space, never at the quote's ends", () => {
  const document = doc("one two", "", "three");
  const two = rangeOf(document, "two");
  const three = rangeOf(document, "three");
  expect(quoteAnchor(document, two.from, three.from + 3)).toEqual({
    occurrence: 0,
    quote: "two thr",
  });
  expect(quoteAnchor(document, two.to, three.to)).toEqual({ occurrence: 0, quote: "three" });
  expect(quoteAnchor(document, two.from, three.from)).toEqual({ occurrence: 0, quote: "two" });
});

test("a hard break or an inline atom reads as a space; marks do not split the text", () => {
  const breaks = doc([schema.text("a"), schema.node("hardbreak"), schema.text("b")]);
  expect(quoteAnchor(breaks, 1, 4)).toEqual({ occurrence: 0, quote: "a b" });
  const pictured = doc([schema.text("a"), schema.node("image"), schema.text("b")]);
  expect(quoteAnchor(pictured, 1, 4)).toEqual({ occurrence: 0, quote: "a b" });
  const marked = doc([schema.text("bro", [schema.mark("strong")]), schema.text("wn")]);
  expect(quoteAnchor(marked, 1, 6)).toEqual({ occurrence: 0, quote: "brown" });
});

test("U+0000 reads as U+FFFD, as every read the server serves does", () => {
  expect(quoteAnchor(doc("x\u0000y"), 1, 4)).toEqual({ occurrence: 0, quote: "x\uFFFDy" });
});

test("a heading marker at the quote's start is left out, so it is not read as a heading's title", () => {
  const document = doc("Plan", "## Plan");
  const marked = rangeOf(document, "## Plan");
  expect(quoteAnchor(document, marked.from, marked.to)).toEqual({ occurrence: 1, quote: "Plan" });
  const bare = doc("## ");
  expect(quoteAnchor(bare, 1, 4)).toEqual({ occurrence: 0, quote: "## " });
});

test("a selection that holds no text has no quote", () => {
  const document = doc([schema.node("image")], "after");
  expect(quoteAnchor(document, 1, 2)).toBeUndefined();
  expect(quoteAnchor(document, 2, 2)).toBeUndefined();
});

test("an exact range keeps UTF-16 offsets across marked text", () => {
  const document = doc([
    schema.text("x📒"),
    schema.text(" led", [schema.mark("strong")]),
    schema.text("ger!"),
  ]);
  expect(blockQuoteRange(document, 2, 11)).toEqual({
    block_id: "block-1",
    from: 1,
    quote: "📒 ledger",
    to: 10,
  });
});

test("an exact range is omitted when an endpoint splits an emoji", () => {
  expect(blockQuoteRange(doc("a📒b"), 2, 3)).toBeUndefined();
});

test.each(["heading", "code_block"])("a %s can supply an exact range", (type) => {
  const document = schema.node("doc", undefined, [
    schema.node(type, { blockId: "source" }, schema.text("use text here")),
  ]);
  expect(blockQuoteRange(document, 5, 9)).toEqual({
    block_id: "source",
    from: 4,
    quote: "text",
    to: 8,
  });
});

test("a root selection endpoint is clamped to the block containing the selected text", () => {
  const document = doc("prefix tail", "next");
  expect(blockQuoteRange(document, 8, 13, { from: 1, to: 1 })).toEqual({
    block_id: "block-1",
    from: 7,
    quote: "tail",
    to: 11,
  });
  expect(blockQuoteRange(document, 13, 16, { from: 14, to: 14 })).toEqual({
    block_id: "block-2",
    from: 0,
    quote: "ne",
    to: 2,
  });
});

const leafEdges = doc([
  schema.node("image", { src: "/photo.png" }),
  schema.text("caption"),
  schema.node("footnote_reference", { label: "note" }),
]);

test("an exact range can start after an image and end before a footnote", () => {
  expect(blockQuoteRange(leafEdges, 2, 9)).toEqual({
    block_id: "block-1",
    from: 1,
    quote: "caption",
    to: 8,
  });
});

test.each([
  ["a leading image", 1, 9],
  ["a trailing footnote", 2, 10],
] as const)("an exact range is omitted when the selection includes %s", (_leaf, from, to) => {
  expect(blockQuoteRange(leafEdges, from, to)).toBeUndefined();
});

test("an exact range can span a single hard break", () => {
  const document = doc([schema.text("a"), schema.node("hardbreak"), schema.text("b")]);
  expect(blockQuoteRange(document, 1, 4)).toEqual({
    block_id: "block-1",
    from: 0,
    quote: "a b",
    to: 3,
  });
});

test("an exact range keeps UTF-16 offsets across two successive hard breaks", () => {
  const hardBreak = schema.node("hardbreak");
  const document = doc([schema.text("x📒"), hardBreak, hardBreak, schema.text("ledger!")]);
  expect(blockQuoteRange(document, 2, 12)).toEqual({
    block_id: "block-1",
    from: 1,
    quote: "📒 ledger",
    to: 11,
  });
  expect(blockQuoteRange(document, 5, 12)).toBeUndefined();
});

test("text inside front matter cannot supply an exact range", () => {
  const document = schema.node("doc", undefined, [
    schema.node("frontmatter", { blockId: "metadata" }, schema.text("---\ntitle: note\n---")),
  ]);
  expect(blockQuoteRange(document, 5, 16)).toBeUndefined();
});
