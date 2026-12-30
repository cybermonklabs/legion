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
import { type Arrival, arrivingIn, type OpenCut, removedHolders, transferOf } from "./transfers";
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
  doc: ProseMirrorNode,
  ranges: readonly Range[]
): { inside: Set<string>; outside: Set<string> } {
  const inside = new Set<string>();
  const outside = new Set<string>();
  doc.descendants((node, pos) => {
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

const cutMarks = new WeakMap<OpenCut, ReadonlySet<string>>();

function keptByCut(arrival: Arrival | null, identity: string): boolean {
  const cut = arrival?.cut ?? null;
  return cut !== null && cutMarks.get(cut)?.has(identity) === true;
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
  const { inside, outside } = identitiesAround(state.doc, leaving);
  const undrawn = undrawnIdentities(view);
  const removed: Mark[] = [];
  for (const [identity, marks] of arrived) {
    const elsewhere = outside.has(identity) || undrawn.has(identity);
    const putBack = asText || inside.has(identity) || keptByCut(arrival, identity);
    if (elsewhere || !putBack) removed.push(...marks);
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

function cellsHolding(table: ProseMirrorNode): Map<string, Set<string>> {
  const map = TableMap.get(table);
  const holding = new Map<string, Set<string>>();
  for (let row = 0; row < map.height; row += 1) {
    for (let column = 0; column < map.width; column += 1) {
      cellAt(table, map, row, column)?.cell.descendants((node) => {
        if (!node.isText) return true;
        for (const mark of node.marks) {
          if (!RECORD_MARK_TYPES.has(mark.type.name)) continue;
          const cells = holding.get(identityOf(mark)) ?? new Set<string>();
          cells.add(`${row},${column}`);
          holding.set(identityOf(mark), cells);
        }
        return true;
      });
    }
  }
  return holding;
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
  const replaced: Range[] = [];
  for (let row = written.top; row < Math.min(written.top + cells.height, map.height); row += 1) {
    for (
      let column = written.left;
      column < Math.min(written.left + cells.width, map.width);
      column += 1
    ) {
      const found = cellAt(table, map, row, column);
      if (found === null) continue;
      const start = written.tableStart + found.offset;
      replaced.push({ from: start + 1, to: start + found.cell.nodeSize - 1 });
    }
  }
  const { outside } = identitiesAround(doc, replaced);
  const undrawn = undrawnIdentities(view);
  const before = cellsHolding(table);
  const lost = new Map<string, (row: number, column: number) => boolean>();
  for (const identity of arrived.keys()) {
    const held = before.get(identity) ?? new Set<string>();
    const stood = (row: number, column: number) =>
      held.has(`${written.top + row},${written.left + column}`);
    let anyStood = false;
    for (let row = 0; row < cells.height; row += 1) {
      for (let column = 0; column < cells.width; column += 1) anyStood ||= stood(row, column);
    }
    if (anyStood) lost.set(identity, (row, column) => !stood(row, column));
    else if (outside.has(identity) || undrawn.has(identity)) lost.set(identity, () => true);
    else if (keptByCut(arrivingIn(view), identity))
      lost.set(
        identity,
        (row, column) => row >= written.pastedHeight || column >= written.pastedWidth
      );
    else lost.set(identity, () => true);
  }
  return {
    ...cells,
    rows: cells.rows.map((row, rowIndex) => {
      const fitted: ProseMirrorNode[] = [];
      row.forEach((cell, _offset, column) => {
        const removed = [...arrived].flatMap(([identity, marks]) =>
          lost.get(identity)?.(rowIndex, column) ? marks : []
        );
        fitted.push(removed.length === 0 ? cell : cell.copy(withoutMarks(cell.content, removed)));
      });
      return Fragment.from(fitted);
    }),
  };
}

function charactersUnder(
  doc: ProseMirrorNode,
  wanted: ReadonlyMap<string, unknown>
): Map<string, number> {
  const held = new Map<string, number>();
  doc.descendants((node) => {
    if (!node.isText) return true;
    for (const mark of node.marks) {
      const identity = identityOf(mark);
      if (!wanted.has(identity)) continue;
      held.set(identity, (held.get(identity) ?? 0) + node.nodeSize);
    }
    return false;
  });
  return held;
}

export const recordMarkCopiesPlugin = $prose(
  () =>
    new Plugin({
      props: {
        transformPasted: (slice, view) =>
          withoutCopiedMarks(view, slice, arrivingIn(view)?.plain === true),
      },
      appendTransaction(transactions) {
        for (const tr of transactions) {
          const transfer = transferOf(tr);
          if (transfer?.kind !== "cut") continue;
          const copied = marksIn(transfer.cut.copy);
          cutMarks.set(
            transfer.cut,
            removedHolders(
              copied.keys(),
              charactersUnder(tr.before, copied),
              charactersUnder(tr.doc, copied)
            )
          );
        }
        return null;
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
  if (typed) return serialize(schema.topNodeType.create(null, unmarked));
  const doc = schema.topNodeType.createAndFill(undefined, unmarked);
  return doc === null ? words : serialize(doc);
}
