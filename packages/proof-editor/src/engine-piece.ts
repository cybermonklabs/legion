import type { Node as ProseMirrorNode } from "@milkdown/prose/model";

export interface Range {
  readonly from: number;
  readonly to: number;
}

export interface Piece {
  readonly textblock: ProseMirrorNode;
  readonly start: number;
  readonly inner: Range;
  readonly written: Range;
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
  readonly cell: boolean;
}

interface Place {
  readonly inner: number;
  readonly written: number;
}

export interface Textblock {
  readonly node: ProseMirrorNode;
  readonly start: number;
  readonly flat: string;
}

const LEAF = "\ufffc";

const TRIED = 12;

const AS_IT_IS = /[\p{L}A-Za-z0-9 ,;/'"(.)]/u;

function asItIs(text: string, at: number): boolean {
  const char = text[at] as string;
  if (char >= "\ud800" && char <= "\udfff") return false;
  if (!AS_IT_IS.test(char)) return false;
  return !((char === "." || char === ")") && /[0-9wW]/.test(text[at - 1] ?? ""));
}

function alone(text: string, at: number): boolean {
  const blank = (char: string | undefined) => char !== undefined && /\s/.test(char);
  return text[at] === " " && !blank(text[at - 1]) && !blank(text[at + 1]);
}

interface Key {
  readonly text: string;
  readonly before: number;
}

function keysAround(text: string, at: number, first: number, end: number): Key[] {
  let from = at;
  let to = at + 1;
  while (from > first && asItIs(text, from - 1) && at - from < 96) from--;
  while (to < end && asItIs(text, to) && to - at < 96) to++;
  return [12, 24, 48, 96].flatMap((around) => {
    const start = Math.max(at - around, from);
    const key = text.slice(start, Math.min(at + 1 + around, to));
    return key.length < 3 ? [] : [{ text: key, before: at - start }];
  });
}

function once(text: string, key: string): number {
  const at = text.indexOf(key);
  return at >= 0 && text.lastIndexOf(key) === at ? at : -1;
}

function plainAt(textblock: ProseMirrorNode, at: number): Range | undefined {
  const { node, offset } = textblock.childAfter(at);
  if (!node?.isText || node.marks.length > 0) return undefined;
  return { from: offset, to: offset + node.nodeSize };
}

function fromTree(markdown: string, block: Textblock, at: number): Place | undefined {
  const run = plainAt(block.node, at);
  if (run === undefined) return undefined;
  for (const key of keysAround(block.flat, at, run.from + 1, run.to - 1)) {
    const place = once(markdown, key.text);
    if (place >= 0) return { inner: at, written: place + key.before };
  }
  return undefined;
}

function fromText(
  markdown: string,
  blocks: readonly Textblock[],
  at: number
): { readonly block: Textblock; readonly place: Place } | undefined {
  for (const key of keysAround(markdown, at, 0, markdown.length)) {
    if (once(markdown, key.text) < 0) continue;
    const holding = blocks.filter((block) => block.flat.includes(key.text));
    const block = holding[0];
    if (block === undefined || holding.length > 1) return undefined;
    const place = once(block.flat, key.text);
    if (place < 0) return undefined;
    const inner = place + key.before;
    const run = plainAt(block.node, inner);
    if (run === undefined || place <= run.from || place + key.text.length >= run.to)
      return undefined;
    return { block, place: { inner, written: at } };
  }
  return undefined;
}

function* spaces(text: string, from: number, step: 1 | -1): Generator<number> {
  let tried = 0;
  for (
    let at = step < 0 ? text.lastIndexOf(" ", from - 1) : text.indexOf(" ", from);
    at >= 0 && tried < TRIED && (step > 0 || from > 0);
    at = step < 0 ? (at === 0 ? -1 : text.lastIndexOf(" ", at - 1)) : text.indexOf(" ", at + 1)
  ) {
    if (!alone(text, at)) continue;
    tried++;
    yield at;
  }
}

export function textblocksOf(doc: ProseMirrorNode): Textblock[] {
  const blocks: Textblock[] = [];
  doc.descendants((node, position) => {
    if (!node.isTextblock) return true;
    blocks.push({
      node,
      start: position + 1,
      flat: node.textBetween(0, node.content.size, undefined, LEAF),
    });
    return false;
  });
  return blocks;
}

function pieceOf(
  markdown: string,
  doc: ProseMirrorNode,
  block: Textblock,
  before: Place | undefined,
  after: Place | undefined
): Piece | undefined {
  const nested = doc.child(0) !== block.node || block.node.type.name !== "paragraph";
  if (nested && (before === undefined || after === undefined)) return undefined;
  const inner = {
    from: before === undefined ? 0 : before.inner + 1,
    to: after?.inner ?? block.node.content.size,
  };
  const written = {
    from: before === undefined ? 0 : before.written + 1,
    to: after?.written ?? markdown.length,
  };
  if (inner.from > inner.to || written.from > written.to) return undefined;
  return {
    textblock: block.node,
    start: block.start,
    inner,
    written,
    starts: before === undefined,
    ends: after === undefined,
    nested,
    cell: false,
  };
}

export interface Inside {
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
}

export function pieceInside(textblock: ProseMirrorNode, markdown: string, inside: Inside): Piece {
  const { starts, ends } = inside;
  const within = (length: number) => ({ from: starts ? 0 : 1, to: ends ? length : length - 1 });
  return {
    ...inside,
    textblock,
    start: 1,
    inner: within(textblock.content.size),
    written: within(markdown.length),
    cell: false,
  };
}

export function cellsOfLine(line: string): Range[] | undefined {
  if (!line.startsWith("| ") || !line.endsWith(" |")) return undefined;
  const cells: Range[] = [];
  let from = 2;
  for (let at = 2; at < line.length; at++) {
    if (line[at] === "\\") at++;
    else if (line[at] === "|") {
      if (at < from + 1 || line[at - 1] !== " ") return undefined;
      cells.push({ from, to: at - 1 });
      from = at + 2;
    }
  }
  return from === line.length + 1 ? cells : undefined;
}

function cellWith(
  markdown: string,
  doc: ProseMirrorNode,
  holds: (start: number, size: number, written: Range) => boolean
): Piece | undefined {
  const table = doc.child(0);
  if (table.type.name !== "table") return undefined;
  const lines = markdown.split("\n");
  if (lines.length !== table.childCount + 1) return undefined;
  let line = 0;
  let found: Piece | undefined;
  table.forEach((row, rowAt, index) => {
    const text = lines[index === 0 ? 0 : index + 1] as string;
    const places = cellsOfLine(text);
    if (found === undefined && places?.length === row.childCount) {
      row.forEach((cell, cellAt, column) => {
        const { from, to } = places[column] as Range;
        const written = { from: line + from, to: line + to };
        const start = rowAt + cellAt + 4;
        const textblock = cell.firstChild;
        if (cell.childCount !== 1 || textblock?.type.name !== "paragraph") return;
        const { size } = textblock.content;
        if (!holds(start, size, written)) return;
        const inner = { from: 0, to: size };
        found = {
          textblock,
          start,
          inner,
          written,
          starts: true,
          ends: true,
          nested: true,
          cell: true,
        };
      });
    }
    line += text.length + 1 + (index === 0 ? (lines[1] as string).length + 1 : 0);
  });
  return found;
}

export function cellOfEdit(
  markdown: string,
  doc: ProseMirrorNode,
  change: Range
): Piece | undefined {
  return cellWith(
    markdown,
    doc,
    (start, size) => change.from >= start && change.to <= start + size
  );
}

export function cellOfUpload(
  markdown: string,
  doc: ProseMirrorNode,
  change: Range
): Piece | undefined {
  return cellWith(
    markdown,
    doc,
    (_start, _size, written) => change.from >= written.from && change.to <= written.to
  );
}

export function pieceOfEdit(
  markdown: string,
  doc: ProseMirrorNode,
  change: Range
): Piece | undefined {
  const at = doc.resolve(change.from);
  if (!at.parent.isTextblock || at.parent !== doc.resolve(change.to).parent) return undefined;
  if (at.parent.type.spec.code) return undefined;
  const node = at.parent;
  const block = {
    node,
    start: at.start(),
    flat: node.textBetween(0, node.content.size, undefined, LEAF),
  };
  const find = (from: number, step: 1 | -1): Place | undefined => {
    for (const space of spaces(block.flat, from, step)) {
      const place = fromTree(markdown, block, space);
      if (place !== undefined) return place;
    }
    return undefined;
  };
  return pieceOf(
    markdown,
    doc,
    block,
    find(change.from - block.start, -1),
    find(change.to - block.start, 1)
  );
}

export function pieceOfUpload(
  markdown: string,
  doc: ProseMirrorNode,
  blocks: readonly Textblock[],
  change: Range
): Piece | undefined {
  const find = (from: number, step: 1 | -1) => {
    for (const space of spaces(markdown, from, step)) {
      const place = fromText(markdown, blocks, space);
      if (place !== undefined) return place;
    }
    return undefined;
  };
  const before = find(change.from, -1);
  const after = find(change.to, 1);
  const block = before?.block ?? after?.block ?? blocks[0];
  if (block === undefined || (after !== undefined && after.block !== block)) return undefined;
  if (block.node.type.spec.code) return undefined;
  return pieceOf(markdown, doc, block, before?.place, after?.place);
}

export interface Cut<Change extends Range> {
  readonly changes: readonly Change[];
  readonly piece: Piece;
}

function apart(before: Piece, after: Piece): boolean {
  return (
    before.start + before.inner.to + 1 < after.start + after.inner.from &&
    before.written.to + 1 < after.written.from
  );
}

export function cutsOf<Change extends Range>(
  changes: readonly Change[],
  pieceOf: (change: Range) => Piece | undefined
): readonly Cut<Change>[] | undefined {
  const cuts: Cut<Change>[] = [];
  for (const change of changes) {
    let joined: readonly Change[] = [change];
    let piece = pieceOf(change);
    for (let last = cuts.at(-1); last !== undefined; last = cuts.at(-1)) {
      if (piece === undefined || apart(last.piece, piece)) break;
      cuts.pop();
      joined = [...last.changes, ...joined];
      piece = pieceOf({ from: (joined[0] as Change).from, to: change.to });
    }
    if (piece === undefined) return undefined;
    cuts.push({ changes: joined, piece });
  }
  return cuts;
}
