import * as Y from "yjs";

import { FRAGMENT_NAME, MARKS_MAP_NAME } from "./roots";
import { derivesAttribute, stampsAttribute, writesDefault } from "./sync-wire";

export interface DocumentChange {
  insertsText: boolean;
  deletesText: boolean;
  changesFormatting: boolean;
  insertedText: string;
  unchanged: boolean;
}

const AUTHORSHIP_MARK = "proofAuthored";

const MAX_ALIGNED_TOKENS = 20_000;

const MAX_EDITS = 1_000;

const OBJECT = "\uFFFC";

const BOUNDARY = "\u0000";

interface Token {
  key: string;
  marks: string;
}

interface Block {
  path: string;
  ancestors: readonly Y.XmlElement[];
  text: string;
  whole: string;
  tokens: readonly Token[];
}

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

function marksOf(attributes: Record<string, unknown> | undefined): string {
  const marks = Object.entries(attributes ?? {})
    .filter(([key, value]) => key !== AUTHORSHIP_MARK && value !== null && value !== undefined)
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0));
  return marks.length === 0 ? "" : JSON.stringify(marks);
}

export interface RenderedDocument {
  readonly blocks: readonly Block[];
  readonly margin: string;
}

export function renderDocument(doc: Y.Doc): RenderedDocument {
  return { blocks: render(doc), margin: marginOf(doc) };
}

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

function marginOf(doc: Y.Doc): string {
  const records = doc.getMap(MARKS_MAP_NAME).toJSON() as Record<string, unknown>;
  return JSON.stringify(
    Object.keys(records)
      .sort()
      .map((key) => [key, records[key]])
  );
}

const at = (array: Int32Array, index: number): number => array[index] as number;

function myers(a: readonly string[], b: readonly string[]): [number, number][] | undefined {
  const n = a.length;
  const m = b.length;
  const max = Math.min(n + m, MAX_EDITS);
  const offset = max + 1;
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

function sharedContainers(blocks: readonly Block[], first: number, second: number): number {
  const one = (blocks[first] as Block).ancestors;
  const other = (blocks[second] as Block).ancestors;
  let shared = 0;
  while (shared < one.length && shared < other.length && one[shared] === other[shared]) {
    shared += 1;
  }
  return shared;
}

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
  const matched: [number, number][] = [];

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
