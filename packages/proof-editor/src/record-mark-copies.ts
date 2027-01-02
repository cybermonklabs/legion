import {
  Fragment,
  type Mark,
  type Node as ProseMirrorNode,
  type Schema,
  Slice,
} from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { type __Area, TableMap } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { RECORD_MARK_TYPES } from "./record-mark-retype";
import { arrivingIn } from "./transfers";
import { type UndrawnNode, undrawnOf } from "./undrawn-blocks";

export interface PastedCells {
  tableStart: number;
  top: number;
  left: number;
  pastedWidth: number;
  pastedHeight: number;
}

function identityOf(mark: Mark): string {
  return `${mark.type.name} ${String(mark.attrs.id)}`;
}

interface Range {
  from: number;
  to: number;
}

function marksIn(fragment: Fragment): Map<string, Mark[]> {
  const found = new Map<string, Mark[]>();
  fragment.descendants((node) => {
    for (const mark of node.marks) {
      if (!RECORD_MARK_TYPES.has(mark.type.name)) continue;
      const marks = found.get(identityOf(mark)) ?? [];
      if (!marks.some((held) => held.eq(mark))) marks.push(mark);
      found.set(identityOf(mark), marks);
    }
    return true;
  });
  return found;
}

function withoutMarks(fragment: Fragment, marks: readonly Mark[]): Fragment {
  const children: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    const kept = marks.reduce((set, mark) => mark.removeFromSet(set), node.marks);
    const content = node.isLeaf ? node.content : withoutMarks(node.content, marks);
    children.push(
      node.isText
        ? node.mark(kept)
        : node.type.create(node.attrs, content, kept === node.marks ? node.marks : kept)
    );
  });
  return Fragment.from(children);
}

function identitiesAround(
  content: Fragment,
  ranges: readonly Range[]
): { inside: Set<string>; outside: Set<string> } {
  const inside = new Set<string>();
  const outside = new Set<string>();
  content.descendants((node, pos) => {
    if (!node.isText) return true;
    const end = pos + node.nodeSize;
    const covered = ranges
      .filter((range) => range.from < end && pos < range.to)
      .reduce((size, range) => size + Math.min(end, range.to) - Math.max(pos, range.from), 0);
    for (const mark of node.marks) {
      if (!RECORD_MARK_TYPES.has(mark.type.name)) continue;
      if (covered > 0) inside.add(identityOf(mark));
      if (covered < node.nodeSize) outside.add(identityOf(mark));
    }
    return false;
  });
  return { inside, outside };
}

function textUnder(content: Fragment, identity: string): string {
  let text = "";
  content.descendants((node) => {
    if (node.marks.some((mark) => identityOf(mark) === identity)) text += node.text ?? "";
    return true;
  });
  return text;
}

function undrawnIdentities(view: EditorView): Set<string> {
  const found = new Set<string>();
  const reader = undrawnOf(view);
  if (reader === undefined) return found;
  const walk = (node: UndrawnNode): void => {
    if (node.text !== undefined) {
      for (const mark of node.marks ?? []) found.add(`${mark.type} ${String(mark.attrs?.id)}`);
    }
    for (const child of node.content ?? []) walk(child);
  };
  walk(reader());
  return found;
}

function identitiesOfOwnCopy(view: EditorView): Set<string> {
  const own = arrivingIn(view)?.own ?? null;
  return own === null ? new Set() : identitiesAround(own.copy, []).outside;
}

function joinsTextUnder(view: EditorView, slice: Slice, identity: string): boolean {
  const carries = (node: ProseMirrorNode | null): boolean =>
    node?.marks.some((mark) => identityOf(mark) === identity) === true;
  const pieces: boolean[] = [];
  slice.content.descendants((node) => {
    if (node.isInline) pieces.push(carries(node));
    return true;
  });
  const { $from, $to } = view.state.selection;
  if (carries($from.nodeBefore)) while (pieces[0] === true) pieces.shift();
  if (carries($to.nodeAfter)) while (pieces.at(-1) === true) pieces.pop();
  return !pieces.includes(true);
}

export function withoutCopiedMarks(view: EditorView, slice: Slice, asText: boolean): Slice {
  const arrival = arrivingIn(view);
  if (arrival?.grid === true) return slice;
  const arrived = marksIn(slice.content);
  if (arrived.size === 0) return slice;
  const { state } = view;
  const selected = state.selection.ranges.map(({ $from, $to }) => ({
    from: $from.pos,
    to: $to.pos,
  }));
  const leaving = arrival?.kind === "drop" && !arrival.move ? [] : selected;
  const { inside, outside } = identitiesAround(state.doc.content, leaving);
  const undrawn = undrawnIdentities(view);
  const own = identitiesOfOwnCopy(view);
  const left = arrival?.kind === "paste" ? arrival.cut?.left.content : undefined;
  const removed: Mark[] = [];
  for (const [identity, marks] of arrived) {
    const elsewhere = outside.has(identity) || undrawn.has(identity);
    const putBack = asText || inside.has(identity) || own.has(identity);
    const rejoins =
      left !== undefined &&
      !undrawn.has(identity) &&
      own.has(identity) &&
      joinsTextUnder(view, slice, identity) &&
      textUnder(state.doc.content, identity) === textUnder(left, identity);
    if ((elsewhere && !rejoins) || !putBack) removed.push(...marks);
  }
  if (removed.length === 0) return slice;
  return new Slice(withoutMarks(slice.content, removed), slice.openStart, slice.openEnd);
}

function cellAt(
  table: ProseMirrorNode,
  map: TableMap,
  row: number,
  column: number
): { cell: ProseMirrorNode; offset: number } | null {
  const offset = map.map[row * map.width + column];
  const cell = table.nodeAt(offset);
  const role = cell?.type.spec.tableRole;
  return cell !== null && (role === "cell" || role === "header_cell") ? { cell, offset } : null;
}

function markedIn(cell: ProseMirrorNode, identity: string): string {
  let marked = "";
  cell.descendants((node) => {
    if (node.isLeaf && node.marks.some((mark) => identityOf(mark) === identity)) {
      marked += node.text ?? `\u0000${node.type.name} ${String(node.attrs.src)}\u0000`;
    }
    return true;
  });
  return marked;
}

interface ReplacedCell {
  row: number;
  column: number;
  before: ProseMirrorNode;
  after: ProseMirrorNode;
}

export function cellsWithoutCopiedMarks(
  view: EditorView,
  cells: __Area,
  written: PastedCells
): __Area {
  const { doc } = view.state;
  const table = doc.nodeAt(written.tableStart - 1);
  if (table === null) return cells;
  const map = TableMap.get(table);
  const arrived = new Map<string, Mark[]>();
  for (const row of cells.rows) {
    for (const [identity, marks] of marksIn(row)) {
      arrived.set(identity, [...(arrived.get(identity) ?? []), ...marks]);
    }
  }
  if (arrived.size === 0) return cells;
  const ranges: Range[] = [];
  const replaced: ReplacedCell[] = [];
  cells.rows.forEach((arriving, row) => {
    arriving.forEach((after, _offset, column) => {
      if (written.top + row >= map.height || written.left + column >= map.width) return;
      const found = cellAt(table, map, written.top + row, written.left + column);
      if (found === null) return;
      const start = written.tableStart + found.offset;
      ranges.push({ from: start + 1, to: start + found.cell.nodeSize - 1 });
      replaced.push({ row, column, before: found.cell, after });
    });
  });
  const { outside } = identitiesAround(doc.content, ranges);
  const undrawn = undrawnIdentities(view);
  const own = identitiesOfOwnCopy(view);
  const repetitionOf = (row: number, column: number) =>
    `${Math.floor(row / written.pastedHeight)},${Math.floor(column / written.pastedWidth)}`;
  const keeps = new Map<string, (row: number, column: number) => boolean>();
  for (const identity of arrived.keys()) {
    const stood = replaced.filter(({ before }) => markedIn(before, identity) !== "");
    const same = stood.filter(
      ({ before, after }) => markedIn(before, identity) === markedIn(after, identity)
    );
    const elsewhere = outside.has(identity) || undrawn.has(identity);
    const home = same[0] ?? stood[0] ?? (own.has(identity) ? { row: 0, column: 0 } : undefined);
    const kept = elsewhere || home === undefined ? undefined : repetitionOf(home.row, home.column);
    keeps.set(
      identity,
      (row, column) =>
        repetitionOf(row, column) === kept ||
        same.some((cell) => cell.row === row && cell.column === column)
    );
  }
  return {
    ...cells,
    rows: cells.rows.map((row, rowIndex) => {
      const fitted: ProseMirrorNode[] = [];
      row.forEach((cell, _offset, column) => {
        const removed = [...arrived].flatMap(([identity, marks]) =>
          keeps.get(identity)?.(rowIndex, column) ? [] : marks
        );
        fitted.push(removed.length === 0 ? cell : cell.copy(withoutMarks(cell.content, removed)));
      });
      return Fragment.from(fitted);
    }),
  };
}

export const recordMarkCopiesPlugin = $prose(
  () =>
    new Plugin({
      props: {
        transformPasted: (slice, view) =>
          withoutCopiedMarks(view, slice, arrivingIn(view)?.plain === true),
      },
    })
);

function isOneRun(content: Fragment): boolean {
  if (content.childCount !== 1) return false;
  const child = content.firstChild;
  if (child === null) return false;
  return child.isText || isOneRun(child.content);
}

function withoutOpenTypedBlocks(
  slice: Slice,
  isTypedBlock: (node: ProseMirrorNode) => boolean
): Fragment {
  const unwrap = (
    content: Fragment,
    depth: number,
    openFirst: boolean,
    openLast: boolean
  ): Fragment => {
    const nodes: ProseMirrorNode[] = [];
    content.forEach((node, _offset, index) => {
      const first = openFirst && index === 0 && depth <= slice.openStart;
      const last = openLast && index === content.childCount - 1 && depth <= slice.openEnd;
      if (!first && !last) {
        nodes.push(node);
        return;
      }
      const inner = unwrap(node.content, depth + 1, first, last);
      if (!isTypedBlock(node)) {
        nodes.push(node.copy(inner));
        return;
      }
      inner.forEach((child) => {
        nodes.push(child);
      });
    });
    return Fragment.from(nodes);
  };
  return unwrap(slice.content, 1, true, true);
}

const SPACES_AT_A_LINES_ENDS = /^[ \t]+|(?<![ \t])[ \t]+$/gm;

function lettersOf(node: ProseMirrorNode): string {
  if (node.type.name === "hardbreak") return "\n";
  const isCode = node.marks.some((mark) => mark.type.spec.code);
  return node.isText && !isCode ? String(node.text) : "x".repeat(node.nodeSize);
}

function lettersIn(content: Fragment): string {
  return content.content.map(lettersOf).join("");
}

function withoutSpacesAtLineEnds(content: Fragment): Fragment {
  let kept = Fragment.empty;
  let from = 0;
  for (const { index, 0: spaces } of lettersIn(content).matchAll(SPACES_AT_A_LINES_ENDS)) {
    kept = kept.append(content.cut(from, index));
    from = index + spaces.length;
  }
  return kept.append(content.cut(from));
}

function withoutSpacesAroundWords(content: Fragment): Fragment {
  const nodes: ProseMirrorNode[] = [];
  content.forEach((node) => {
    const within = node.isTextblock ? withoutSpacesAtLineEnds : withoutSpacesAroundWords;
    nodes.push(node.isLeaf || node.type.spec.code ? node : node.copy(within(node.content)));
  });
  return Fragment.from(nodes);
}

function lastTextblock(content: Fragment): ProseMirrorNode | null {
  const last = content.lastChild;
  if (last?.type.spec.tableRole !== undefined) return null;
  return last === null || last.isTextblock ? last : lastTextblock(last.content);
}

function spacesAtTheEnds(slice: Slice, content: Fragment): readonly [string, string] {
  const first = content.firstChild;
  const endsInWords = slice.openEnd > 0 || content.lastChild?.isTextblock;
  const last = endsInWords ? lastTextblock(content) : null;
  const opening = first?.type.name === "paragraph" ? lettersIn(first.content) : "";
  const before = opening.slice(0, opening.search(/[^ \t]|$/));
  const closing = last === null || last.type.spec.code ? "" : lettersIn(last.content);
  const unwritten = last === first ? closing.slice(before.length) : closing;
  return [before, unwritten.slice(unwritten.search(/(?<![ \t])[ \t]*$/))];
}

export function copiedText(
  slice: Slice,
  schema: Schema,
  serialize: (doc: ProseMirrorNode) => string,
  isTypedBlock: (node: ProseMirrorNode) => boolean
): string {
  const words = slice.content.textBetween(0, slice.content.size, "\n\n");
  const content = withoutOpenTypedBlocks(slice, isTypedBlock);
  let typed = false;
  content.descendants((node) => {
    typed ||= isTypedBlock(node);
    return !typed;
  });
  if (isOneRun(content) && !typed) return words;
  const unmarked = withoutMarks(content, [...marksIn(content).values()].flat());
  const trimmed = withoutSpacesAroundWords(unmarked);
  const doc = typed
    ? schema.topNodeType.create(null, trimmed)
    : schema.topNodeType.createAndFill(undefined, trimmed);
  if (doc === null) return words;
  const [before, behind] = spacesAtTheEnds(slice, content);
  return `${before}${serialize(doc).replace(/\n?$/, `${behind}$&`)}`;
}
