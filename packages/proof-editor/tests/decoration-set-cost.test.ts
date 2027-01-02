import { expect, test } from "bun:test";
import { type Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import { Transform } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type DecorationSource } from "@milkdown/kit/prose/view";

const BLOCKS = 4_392;
const NESTED_SPANS = 16_384;
const QUOTES = 6;
const shownBlocks = BLOCKS.toLocaleString("en-US");
const shownSpans = NESTED_SPANS.toLocaleString("en-US");

const schema = new Schema({
  nodes: {
    doc: { content: "block+" },
    paragraph: { group: "block", content: "inline*" },
    heading: { group: "block", content: "inline*" },
    hr: { group: "block" },
    blockquote: { group: "block", content: "block+" },
    code: { group: "block", content: "text*" },
    text: { group: "inline" },
  },
});

function paragraph(text: string): ProseMirrorNode {
  return schema.node("paragraph", null, schema.text(text));
}

function documentOfParagraphs(size: number): ProseMirrorNode {
  return schema.node(
    "doc",
    null,
    Array.from({ length: size }, (_, index) => paragraph(`Sample ${index + 1}`))
  );
}

function decorationOnEachBlock(doc: ProseMirrorNode): Decoration[] {
  const decorations: Decoration[] = [];
  doc.forEach((node, offset) => {
    decorations.push(Decoration.node(offset, offset + node.nodeSize, { class: "block" }));
  });
  return decorations;
}

interface Reads {
  fields: number;
  readonly kinds: Map<Decoration, number>;
}

function watchReads(decorations: readonly Decoration[]): Reads {
  const reads: Reads = { fields: 0, kinds: new Map() };
  for (const decoration of decorations) {
    const fields = decoration as unknown as Record<"from" | "to" | "type", unknown>;
    for (const field of ["from", "to", "type"] as const) {
      const value = fields[field];
      Object.defineProperty(decoration, field, {
        configurable: true,
        get() {
          reads.fields += 1;
          if (field === "type") reads.kinds.set(decoration, (reads.kinds.get(decoration) ?? 0) + 1);
          return value;
        },
      });
    }
  }
  return reads;
}

function watchChildVisits(doc: ProseMirrorNode): { count: number } {
  const fragment = doc.content;
  const child = fragment.child.bind(fragment);
  const visits = { count: 0 };
  Object.defineProperty(fragment, "child", {
    configurable: true,
    value: (index: number) => {
      visits.count += 1;
      return child(index);
    },
  });
  return visits;
}

function watchSorts(run: () => void): { calls: number; comparisons: number } {
  const sort = Array.prototype.sort;
  const seen = { calls: 0, comparisons: 0 };
  Array.prototype.sort = function <T>(this: T[], compare?: (a: T, b: T) => number): T[] {
    const spans =
      this.length > 0 && this.every((entry) => entry === null || entry instanceof Decoration);
    if (!spans) return sort.call(this, compare);
    seen.calls += 1;
    return sort.call(this, (a: T, b: T) => {
      seen.comparisons += 1;
      if (compare) return compare(a, b);
      return String(a) < String(b) ? -1 : String(a) > String(b) ? 1 : 0;
    });
  };
  try {
    run();
  } finally {
    Array.prototype.sort = sort;
  }
  return seen;
}

function summary(set: DecorationSet): string[] {
  return set.find().map((decoration) => `${decoration.from}-${decoration.to}`);
}

test(`prosemirror-view: a set of a node decoration on each of ${shownBlocks} blocks builds reading each decoration at most 32 times and visiting each block at most 8 times`, () => {
  const doc = documentOfParagraphs(BLOCKS);
  const decorations = decorationOnEachBlock(doc);
  const reads = watchReads(decorations);
  const visits = watchChildVisits(doc);
  const set = DecorationSet.create(doc, decorations);
  expect(set.find()).toHaveLength(BLOCKS);
  expect(reads.fields, "the reads of the decorations' positions and kinds").toBeLessThanOrEqual(
    32 * BLOCKS
  );
  expect(visits.count, "the visits to the document's blocks").toBeLessThanOrEqual(8 * BLOCKS);
});

test(`prosemirror-view: reading such a set for each of ${shownBlocks} blocks, twice, reads each decoration's kind at most once and at most 2 fields of each`, () => {
  const doc = documentOfParagraphs(BLOCKS);
  const decorations = decorationOnEachBlock(doc);
  const set = DecorationSet.create(doc, decorations);
  const reads = watchReads(decorations);
  let empty = 0;
  for (let pass = 0; pass < 2; pass += 1) {
    doc.forEach((node, offset) => {
      if (set.forChild(offset, node) === DecorationSet.empty) empty += 1;
    });
  }
  expect(empty).toBe(2 * BLOCKS);
  expect(
    Math.max(0, ...reads.kinds.values()),
    "the reads of one decoration's kind, one for each list of the set's inline decorations it builds"
  ).toBeLessThanOrEqual(1);
  expect(reads.fields, "the reads of the decorations' positions and kinds").toBeLessThanOrEqual(
    2 * BLOCKS
  );
});

test(`prosemirror-view: a set of ${shownSpans} sorted inline decorations in a code block inside ${QUOTES} quotes sorts them at most once, with at most one comparison for each`, () => {
  let node = schema.node("code", null, schema.text("x ".repeat(NESTED_SPANS)));
  for (let quote = 0; quote < QUOTES; quote += 1) node = schema.node("blockquote", null, [node]);
  const doc = schema.node("doc", null, [node]);
  const spans = Array.from({ length: NESTED_SPANS }, (_, index) =>
    Decoration.inline(QUOTES + 1 + 2 * index, QUOTES + 2 + 2 * index, { class: "span" })
  );
  let set = DecorationSet.empty;
  const sorts = watchSorts(() => {
    set = DecorationSet.create(doc, spans);
  });
  expect(set.find()).toHaveLength(NESTED_SPANS);
  expect(
    sorts.calls,
    "the sorts of a list of decorations and emptied slots, by any comparator"
  ).toBeLessThanOrEqual(1);
  expect(sorts.comparisons, "the comparisons of those sorts").toBeLessThanOrEqual(NESTED_SPANS);
});

test("prosemirror-view: a list with an empty slot keeps a decoration inside a quote", () => {
  const doc = schema.node("doc", null, [
    paragraph("one"),
    schema.node("blockquote", null, [paragraph("two")]),
  ]);
  const decorations: Decoration[] = [];
  decorations[1] = Decoration.inline(7, 10, { class: "inside" });
  const set = DecorationSet.create(doc, decorations);
  expect(summary(set)).toEqual(["7-10"]);
});

test("prosemirror-view: a decoration set keeps and drops the decorations the unpatched package keeps and drops, and hands each block the ones inside it", () => {
  const doc = schema.node("doc", null, [
    paragraph("one"),
    schema.node("heading", null, schema.text("two")),
    schema.node("blockquote", null, [paragraph("three")]),
    schema.node("hr"),
    paragraph("four"),
  ]);
  const notDrawn = (): never => {
    throw new Error("the test draws no widget");
  };
  const set = DecorationSet.create(doc, [
    Decoration.node(5, 10, { class: "heading" }),
    Decoration.node(11, 18, { class: "quoted" }),
    Decoration.node(6, 9, { class: "text" }),
    Decoration.node(0, 10, { class: "two blocks" }),
    Decoration.node(10, 18, { class: "short of the quote" }),
    Decoration.node(19, 20, { class: "rule" }),
    Decoration.inline(2, 13, { class: "across" }),
    Decoration.widget(10, notDrawn, { key: "between" }),
    Decoration.widget(12, notDrawn, { key: "inside" }),
    Decoration.inline(21, 24, { class: "four" }),
  ]);
  expect(summary(set).sort()).toEqual([
    "10-10",
    "11-18",
    "12-12",
    "19-20",
    "2-13",
    "21-24",
    "5-10",
  ]);
  const handed: string[][] = [];
  doc.forEach((node, offset) => {
    const inside: string[] = [];
    set.forChild(offset, node).forEachSet((part) => inside.push(...summary(part)));
    handed.push(inside.sort());
  });
  expect(handed).toEqual([["1-3"], ["0-3"], ["0-2", "0-7", "1-1"], [], ["0-3"]]);
});

test("prosemirror-view: forChild keeps the order of two inline decorations that clip to the same range", () => {
  const ImmutableSet = DecorationSet as unknown as new (
    local: readonly Decoration[],
    children: readonly (number | DecorationSet)[]
  ) => DecorationSet;
  const set = new ImmutableSet(
    [
      Decoration.inline(11, 15, { class: "outside" }, { key: "outside" }),
      Decoration.inline(3, 10, { class: "later" }, { key: "later" }),
      Decoration.inline(1, 10, { class: "earlier" }, { key: "earlier" }),
    ],
    []
  );
  const handed: { from: number; to: number; key: string }[] = [];
  set.forChild(5, paragraph("two")).forEachSet((part) => {
    for (const { from, to, spec } of part.find()) handed.push({ from, to, key: spec.key });
  });
  expect(handed).toEqual([
    { from: 0, to: 3, key: "later" },
    { from: 0, to: 3, key: "earlier" },
  ]);
});

test("prosemirror-view: mapping and removing decorations after forChild leave the original group's members intact", () => {
  const quote = schema.node("blockquote", null, [paragraph("two")]);
  const doc = schema.node("doc", null, [paragraph("one"), quote, paragraph("three")]);
  const across = Decoration.inline(2, 16, { class: "across" }, { key: "across" });
  const pin = Decoration.widget(
    8,
    () => {
      throw new Error("the test draws no widget");
    },
    { key: "pin" }
  );
  const set = DecorationSet.create(doc, [
    across,
    Decoration.node(5, 12, { class: "quote" }, { key: "quote" }),
    pin,
  ]);
  const members = (source: DecorationSource) => {
    const keys: string[][] = [];
    source.forEachSet((part) => keys.push(part.find().map((decoration) => decoration.spec.key)));
    return keys;
  };
  expect(members(set.forChild(5, quote))).toEqual([["across"], ["pin"]]);
  expect(members(set.remove([across]).forChild(5, quote))).toEqual([["pin"]]);

  const edit = new Transform(doc).delete(5, 12);
  const removed: string[] = [];
  const mapped = set.map(edit.mapping, edit.doc, {
    onRemove: (spec) => removed.push(spec.key),
  });
  expect(removed).toEqual(["quote", "pin"]);
  expect(summary(mapped)).toEqual(["2-9"]);
  expect(members(set.forChild(5, quote))).toEqual([["across"], ["pin"]]);
});
