/**
 * What a kept entry changes in the document the page holds, read from the document itself: the
 * current document and the document after the entry are each rendered to blocks of text, with
 * their marks and attributes, and to the margin's records, and compared. However y-prosemirror
 * wrote an edit - it keeps a block or deletes it and inserts a copy, by heuristics of its own - the
 * two documents say what changed.
 *
 * Each textblock is one block: its path, the element names and attributes from the root to it,
 * and its text, each character with its marks. An inline element is one character of its block,
 * followed by the text inside it: a list a refused update left inside a requirement's text holds
 * the person's typing, which reads as text (`tokenize`).
 * Neither the editor's authorship mark (`AUTHORSHIP_MARK`) nor an attribute the editor writes
 * itself counts: a stamp, a derived attribute, or a schema default (`stampsAttribute`,
 * `derivesAttribute`, `writesDefault` in `./sync-wire.mjs`). A change of the margin's records
 * changes the document, though it is neither text nor formatting.
 *
 * The blocks are aligned whole first, path, text and marks, so of two blocks with the same text
 * the one that went is the one that differs; then, between the blocks matched whole, by their text
 * alone, so a block that kept its text is matched wherever it went. Each run of blocks that neither
 * matched is aligned by its characters, each block opened by a token that holds its path; a
 * character matches only a character of a block with the same path, so no letter of text typed in
 * a new kind of block is taken for a letter that was deleted elsewhere. Every alignment sets aside
 * the common start and end and aligns the rest with a Myers diff. A matched block or character
 * whose path, attributes or marks differ changes formatting, and so do two matched blocks that
 * shared more or fewer containers before than after, as when two list items merge. A block break
 * that is added or removed alone, a split or a join, is no change of text or formatting.
 */

import * as Y from "yjs";

import { FRAGMENT_NAME, MARKS_MAP_NAME } from "./roots";
import { derivesAttribute, stampsAttribute, writesDefault } from "./sync-wire";

/** What an entry changes in the document, read from the document before and after it. */
export interface DocumentChange {
  /** The document after holds text the document before did not. */
  insertsText: boolean;
  /** The document before held text the document after does not. */
  deletesText: boolean;
  /** A block's type or attributes, a character's marks, or the blocks' grouping changed. */
  changesFormatting: boolean;
  /** The text the document after holds and the one before did not, each run on a line of its
   *  own, a block break within a run as a line break. */
  insertedText: string;
  /** The two documents are the same. */
  unchanged: boolean;
}

/** The mark the editor writes on what a person types, naming its author (`./authored-tracker.ts`):
 *  no formatting a person chose. */
const AUTHORSHIP_MARK = "proofAuthored";

/** The most tokens one alignment compares once the common start and end are set aside. Past it,
 *  the change is not read from the document. */
const MAX_ALIGNED_TOKENS = 20_000;

/** The most edits one alignment looks for before it gives up, which bounds the Myers diff's time
 *  and the trace it keeps. */
const MAX_EDITS = 1_000;

/** What stands for an inline element or an embed in a block's text. */
const OBJECT = "\uFFFC";

/** What opens a block among the tokens of a run of blocks: no character a text holds. */
const BOUNDARY = "\u0000";

/** One character of a block, or one inline element, with its marks. */
interface Token {
  key: string;
  marks: string;
}

interface Block {
  /** The element names and attributes from the root to the block. */
  path: string;
  /** The elements that hold the block, outermost first, by identity. */
  ancestors: readonly Y.XmlElement[];
  /** Its tokens' keys, joined: what the alignment of blocks by text compares. */
  text: string;
  /** Its path and each token with its marks: what the alignment of whole blocks compares. */
  whole: string;
  tokens: readonly Token[];
}

/** `attributes` of a `nodeName` element as a person set them: sorted, less what the editor writes
 *  itself and what holds no value. */
function attributesOf(nodeName: string, attributes: Record<string, unknown>): string {
  const set = Object.entries(attributes)
    .filter(
      ([key, value]) =>
        value !== null &&
        value !== undefined &&
        !stampsAttribute(key) &&
        !derivesAttribute(nodeName, key) &&
        !writesDefault(nodeName, key, value)
    )
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));
  return set.length === 0 ? "" : JSON.stringify(set);
}

/** A run of text's marks as a person set them: sorted, less the authorship mark. */
function marksOf(attributes: Record<string, unknown> | undefined): string {
  const marks = Object.entries(attributes ?? {})
    .filter(([key, value]) => key !== AUTHORSHIP_MARK && value !== null && value !== undefined)
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));
  return marks.length === 0 ? "" : JSON.stringify(marks);
}

/** A document as the diff compares it: its textblocks, and its margin's records. */
export interface RenderedDocument {
  readonly blocks: readonly Block[];
  readonly margin: string;
}

/** `doc` rendered for the diff, once for every entry read against it (`./kept-text.ts`). */
export function renderDocument(doc: Y.Doc): RenderedDocument {
  return { blocks: render(doc), margin: marginOf(doc) };
}

/** The textblocks of `doc`, in document order. An element that holds text, or nothing, is a
 *  textblock; any other holds blocks. */
function render(doc: Y.Doc): Block[] {
  const blocks: Block[] = [];
  const walk = (
    parent: Y.XmlFragment | Y.XmlElement,
    ancestors: readonly Y.XmlElement[],
    path: string
  ): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      const own = `${path}/${child.nodeName}${attributesOf(child.nodeName, child.getAttributes())}`;
      const children = child.toArray();
      if (children.length > 0 && !children.some((each) => each instanceof Y.XmlText)) {
        walk(child, [...ancestors, child], own);
        continue;
      }
      const tokens: Token[] = [];
      tokenize(children, tokens);
      blocks.push({
        ancestors,
        path: own,
        text: tokens.map(({ key }) => key).join(""),
        tokens,
        whole: JSON.stringify([own, tokens.map(({ key, marks }) => [key, marks])]),
      });
    }
  };
  walk(doc.getXmlFragment(FRAGMENT_NAME), [], "");
  return blocks;
}

/** Adds to `tokens` those of a textblock's `children`: each character of its text with the marks
 *  it carries, each embed as one object, and each element as one object followed by the text
 *  inside it. An element the editor draws as one object where it lands - a list inside a
 *  requirement's text, which only an update the server refuses leaves there - still holds the
 *  person's typing, and that reads as text the entry inserts. */
function tokenize(children: readonly unknown[], tokens: Token[]): void {
  for (const each of children) {
    if (each instanceof Y.XmlText) {
      const delta = each.toDelta() as {
        insert: unknown;
        attributes?: Record<string, unknown>;
      }[];
      for (const { attributes, insert } of delta) {
        const marks = marksOf(attributes);
        if (typeof insert !== "string") {
          tokens.push({ key: OBJECT, marks });
          continue;
        }
        for (const character of insert) tokens.push({ key: character, marks });
      }
    } else if (each instanceof Y.XmlElement) {
      const key = `${OBJECT}${each.nodeName}${attributesOf(each.nodeName, each.getAttributes())}`;
      tokens.push({ key, marks: "" });
      tokenize(each.toArray(), tokens);
    }
  }
}

/** The margin's records, as one string whose key order does not depend on the document. */
function marginOf(doc: Y.Doc): string {
  const records = doc.getMap(MARKS_MAP_NAME).toJSON() as Record<string, unknown>;
  return JSON.stringify(
    Object.keys(records)
      .sort()
      .map((key) => [key, records[key]])
  );
}

const at = (array: Int32Array, index: number): number => array[index] as number;

/**
 * The longest common subsequence of `a` and `b` as the index pairs it matches, in order, by
 * Myers's O(ND) diff; undefined where it needs more than `MAX_EDITS` edits.
 */
function myers(a: readonly string[], b: readonly string[]): [number, number][] | undefined {
  const n = a.length;
  const m = b.length;
  const max = Math.min(n + m, MAX_EDITS);
  const offset = max + 1;
  // The furthest x reached on each diagonal k = x - y, and its state before each step d.
  const v = new Int32Array(2 * max + 3);
  const trace: Int32Array[] = [];
  for (let d = 0; d <= max; d += 1) {
    trace.push(v.slice());
    for (let k = -d; k <= d; k += 2) {
      let x =
        k === -d || (k !== d && at(v, offset + k - 1) < at(v, offset + k + 1))
          ? at(v, offset + k + 1)
          : at(v, offset + k - 1) + 1;
      let y = x - k;
      while (x < n && y < m && a[x] === b[y]) {
        x += 1;
        y += 1;
      }
      v[offset + k] = x;
      if (x >= n && y >= m) {
        return backtrack(trace, n, m, offset);
      }
    }
  }
  return undefined;
}

/** The pairs the path that `trace` recorded matches, walked back from (`n`, `m`). */
function backtrack(
  trace: readonly Int32Array[],
  n: number,
  m: number,
  offset: number
): [number, number][] {
  const pairs: [number, number][] = [];
  let x = n;
  let y = m;
  for (let d = trace.length - 1; d >= 0; d -= 1) {
    const v = trace[d] as Int32Array;
    const k = x - y;
    const previous =
      k === -d || (k !== d && at(v, offset + k - 1) < at(v, offset + k + 1)) ? k + 1 : k - 1;
    const previousX = at(v, offset + previous);
    const previousY = previousX - previous;
    while (x > previousX && y > previousY) {
      x -= 1;
      y -= 1;
      pairs.push([x, y]);
    }
    x = previousX;
    y = previousY;
  }
  return pairs.reverse();
}

/**
 * The index pairs `a` and `b` match: their common start and end, and a Myers diff of the rest;
 * undefined where the rest is past the size limit.
 */
function align(a: readonly string[], b: readonly string[]): [number, number][] | undefined {
  const pairs: [number, number][] = [];
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) {
    pairs.push([start, start]);
    start += 1;
  }
  let end = 0;
  while (
    end < a.length - start &&
    end < b.length - start &&
    a[a.length - 1 - end] === b[b.length - 1 - end]
  ) {
    end += 1;
  }
  const n = a.length - start - end;
  const m = b.length - start - end;
  if (n > 0 && m > 0) {
    if (n + m > MAX_ALIGNED_TOKENS) return undefined;
    const middle = myers(a.slice(start, start + n), b.slice(start, start + m));
    if (middle === undefined) return undefined;
    for (const [i, j] of middle) pairs.push([start + i, start + j]);
  }
  for (let k = end; k > 0; k -= 1) pairs.push([a.length - k, b.length - k]);
  return pairs;
}

/** A run of blocks as tokens: each block opened by a boundary that holds its path, then its
 *  characters, each with the index of its block. */
function tokensOf(blocks: readonly Block[]): {
  keys: string[];
  tokens: Token[];
  blockOf: number[];
} {
  const keys: string[] = [];
  const tokens: Token[] = [];
  const blockOf: number[] = [];
  blocks.forEach((block, index) => {
    keys.push(BOUNDARY + block.path);
    tokens.push({ key: BOUNDARY, marks: "" });
    blockOf.push(index);
    for (const token of block.tokens) {
      keys.push(token.key);
      tokens.push(token);
      blockOf.push(index);
    }
  });
  return { blockOf, keys, tokens };
}

/** How many containers blocks `first` and `second` of `blocks` share, by identity. */
function sharedContainers(blocks: readonly Block[], first: number, second: number): number {
  const one = (blocks[first] as Block).ancestors;
  const other = (blocks[second] as Block).ancestors;
  let shared = 0;
  while (shared < one.length && shared < other.length && one[shared] === other[shared]) {
    shared += 1;
  }
  return shared;
}

/** The index pairs of the blocks `old` and `now` match: blocks identical whole first, then,
 *  between those, blocks by their text; undefined where an alignment is past the size limit. */
function alignBlocks(old: readonly Block[], now: readonly Block[]): [number, number][] | undefined {
  const whole = align(
    old.map((block) => block.whole),
    now.map((block) => block.whole)
  );
  if (whole === undefined) return undefined;
  const pairs: [number, number][] = [];
  let i = 0;
  let j = 0;
  for (const [pi, pj] of [...whole, [old.length, now.length] as [number, number]]) {
    if (pi > i && pj > j) {
      const byText = align(
        old.slice(i, pi).map(({ text }) => text),
        now.slice(j, pj).map(({ text }) => text)
      );
      if (byText === undefined) return undefined;
      for (const [a, b] of byText) pairs.push([i + a, j + b]);
    }
    if (pi < old.length) pairs.push([pi, pj]);
    i = pi + 1;
    j = pj + 1;
  }
  return pairs;
}

/** What the entry changes: `before` is the document the page holds, `after` that document with
 *  the entry applied, each rendered (`renderDocument`). Undefined where an alignment is past the
 *  size limit. */
export function diffDocuments(
  before: RenderedDocument,
  after: RenderedDocument
): DocumentChange | undefined {
  const old = before.blocks;
  const now = after.blocks;
  const blockPairs = alignBlocks(old, now);
  if (blockPairs === undefined) return undefined;

  let changesFormatting = false;
  let deletesText = false;
  let edited = before.margin !== after.margin;
  const runs: string[] = [];
  // The blocks matched to each other, in order: by their text, or by their boundary in a run.
  const matched: [number, number][] = [];

  /** Compares the blocks `old[i0..i1)` and `now[j0..j1)` that the alignment of blocks did not
   *  match; false where that is past the size limit. */
  const compareRun = (i0: number, i1: number, j0: number, j1: number): boolean => {
    const left = tokensOf(old.slice(i0, i1));
    const right = tokensOf(now.slice(j0, j1));
    const pairs =
      left.keys.length === 0 || right.keys.length === 0 ? [] : align(left.keys, right.keys);
    if (pairs === undefined) return false;
    const keptLeft = new Set<number>();
    const keptRight = new Set<number>();
    for (const [i, j] of pairs) {
      const leftBlock = old[i0 + (left.blockOf[i] as number)] as Block;
      const rightBlock = now[j0 + (right.blockOf[j] as number)] as Block;
      if (leftBlock.path !== rightBlock.path) continue;
      keptLeft.add(i);
      keptRight.add(j);
      const leftToken = left.tokens[i] as Token;
      if (leftToken.key === BOUNDARY) {
        matched.push([i0 + (left.blockOf[i] as number), j0 + (right.blockOf[j] as number)]);
      } else if (leftToken.marks !== (right.tokens[j] as Token).marks) {
        changesFormatting = true;
      }
    }
    left.tokens.forEach(({ key }, index) => {
      if (keptLeft.has(index)) return;
      edited = true;
      if (key !== BOUNDARY && !key.startsWith(OBJECT)) deletesText = true;
    });
    let run = "";
    let pendingBreak = false;
    const close = () => {
      if (run.length > 0) runs.push(run);
      run = "";
      pendingBreak = false;
    };
    right.tokens.forEach(({ key }, index) => {
      if (keptRight.has(index)) {
        close();
        return;
      }
      edited = true;
      if (key === BOUNDARY) {
        pendingBreak = run.length > 0;
      } else if (!key.startsWith(OBJECT)) {
        run += (pendingBreak ? "\n" : "") + key;
        pendingBreak = false;
      }
    });
    close();
    return true;
  };

  let i = 0;
  let j = 0;
  for (const [pi, pj] of [...blockPairs, [old.length, now.length] as [number, number]]) {
    if ((pi > i || pj > j) && !compareRun(i, pi, j, pj)) return undefined;
    const oldBlock = old[pi];
    const newBlock = now[pj];
    if (oldBlock !== undefined && newBlock !== undefined) {
      matched.push([pi, pj]);
      if (
        oldBlock.path !== newBlock.path ||
        oldBlock.tokens.some(({ marks }, index) => marks !== newBlock.tokens[index]?.marks)
      ) {
        changesFormatting = true;
      }
    }
    i = pi + 1;
    j = pj + 1;
  }

  matched.sort(([left], [right]) => left - right);
  for (let index = 1; index < matched.length; index += 1) {
    const [i1, j1] = matched[index - 1] as [number, number];
    const [i2, j2] = matched[index] as [number, number];
    if (sharedContainers(old, i1, i2) !== sharedContainers(now, j1, j2)) changesFormatting = true;
  }

  const insertedText = runs.join("\n");
  return {
    changesFormatting,
    deletesText,
    insertedText,
    insertsText: insertedText.length > 0,
    unchanged: !edited && !changesFormatting,
  };
}
