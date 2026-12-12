// nel-boundary.ts - the strong, emphasis and strikethrough ranges with U+0085 right outside one
// edge and punctuation or whitespace right inside the same edge, read from a parser's tree.
//
// The class is recognized on the trees the parsers give, never on the Markdown: each paragraph or
// heading is read as its text in code points (a hard break a line feed, any other inline leaf
// U+FFFC) and each mark's ranges, adjacent runs of one mark joined. A range's edge belongs to the
// class where the character just outside it is U+0085 and the character just inside it is
// punctuation, a symbol or whitespace in the Basic Multilingual Plane (U+FEFF included). A range
// is overlapping where a range of another of the three marks shares a character with it, and
// isolated otherwise.
import type { JSONNode } from "./engine.ts";

export const BOUNDARY_MARKS = ["strong", "emphasis", "strike_through"] as const;
export type BoundaryMark = (typeof BOUNDARY_MARKS)[number];

export interface BoundaryRange {
  mark: BoundaryMark;
  isolation: "isolated" | "overlapping";
}

const NEL = "\u0085";
const PUNCTUATION_OR_SYMBOL = /^[\p{P}\p{S}]$/u;
// JavaScript's \s with the characters Python's str.isspace adds: U+001C to U+001F and U+0085.
const WHITESPACE = /^\s$/u;

function whitespace(char: string): boolean {
  const point = char.codePointAt(0) ?? 0;
  return WHITESPACE.test(char) || (point >= 0x1c && point <= 0x1f) || char === NEL;
}

function notLetter(char: string | undefined): boolean {
  if (char === undefined || (char.codePointAt(0) ?? 0) > 0xffff) return false;
  return PUNCTUATION_OR_SYMBOL.test(char) || whitespace(char) || char === "\ufeff";
}

/** Every paragraph and heading of `node`, in document order. */
export function* textblocks(node: JSONNode): Generator<JSONNode> {
  if (node.type === "paragraph" || node.type === "heading") {
    yield node;
    return;
  }
  for (const child of node.content ?? []) yield* textblocks(child);
}

/** A textblock's text in code points and each boundary mark's ranges over it. */
function reading(block: JSONNode): { points: string[]; ranges: [BoundaryMark, number, number][] } {
  const points: string[] = [];
  const open = new Map<BoundaryMark, number>();
  const ranges: [BoundaryMark, number, number][] = [];
  for (const child of block.content ?? []) {
    const held = new Set(
      (child.marks ?? [])
        .map((mark) => mark.type)
        .filter((type): type is BoundaryMark =>
          (BOUNDARY_MARKS as readonly string[]).includes(type)
        )
    );
    for (const [mark, start] of open) {
      if (!held.has(mark)) {
        ranges.push([mark, start, points.length]);
        open.delete(mark);
      }
    }
    for (const mark of held) if (!open.has(mark)) open.set(mark, points.length);
    const text =
      child.type === "text" ? (child.text ?? "") : child.type === "hardbreak" ? "\n" : "\ufffc";
    for (const point of text) points.push(point);
  }
  for (const [mark, start] of open) ranges.push([mark, start, points.length]);
  return { points, ranges };
}

/** Every range of `tree` in the class, each with its mark and whether it overlaps another. */
export function nelBoundaryRanges(tree: JSONNode): BoundaryRange[] {
  const found: BoundaryRange[] = [];
  for (const block of textblocks(tree)) {
    const { points, ranges } = reading(block);
    for (const [mark, start, end] of ranges) {
      const opens = start > 0 && points[start - 1] === NEL && notLetter(points[start]);
      const closes = end < points.length && points[end] === NEL && notLetter(points[end - 1]);
      if (!opens && !closes) continue;
      const overlapping = ranges.some(
        ([other, from, to]) => other !== mark && from < end && to > start
      );
      found.push({ mark, isolation: overlapping ? "overlapping" : "isolated" });
    }
  }
  return found;
}
