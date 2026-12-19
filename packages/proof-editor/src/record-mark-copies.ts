/**
 * A comment's, a suggestion's or an ask's mark (`proofComment`, `proofSuggestion`,
 * `dispatchAsk`) stays on the text that held it, as a block id stays on its block: where text
 * arrives from the clipboard or a drop, the editor removes such a mark from the arriving text
 * while the mark's id still covers other text of the document. So a copy of commented text does
 * not show the comment, and the server, which takes the first span of a mark that covers two
 * places, keeps reading the original's.
 *
 * The arriving text is a paste's slice, a drop's slice and the cells a grid paste writes, and the
 * rule decides on them before they are inserted: the plugin's `transformPasted`, which
 * prosemirror-view calls for every paste and every drop before any handler inserts it, decides on
 * the slice; the clipboard's own reparse of a plain-text paste and its grid cells are decided by
 * the clipboard handler through `withoutCopiedMarks` and `cellsWithoutCopiedMarks`
 * (./clipboard-paste.ts). The paste then inserts what was decided, in its own one step, so an undo
 * takes the paste back whole and a redo puts back what the paste inserted. Every other edit keeps
 * its marks as before: typing inside a comment's words, a split, a join, an undo or a redo, a
 * peer's update, a document import, a move of table rows or columns, and a transaction that code
 * builds to delete marked text and insert a copy of it.
 *
 * The other text of a mark is its text outside what the paste replaces (the selection) or the
 * drag moves away (a drag that moves deletes its selection), with the text of the blocks the
 * progressive build has not drawn yet, which stand in the Yjs document and not in the editor
 * (`undrawnOf`). Where a mark's id covers no other text, the arriving text may be the comment's own
 * text put back, and the mark is kept only where the editor can tell it is: a paste or a drop
 * that is the editor's open cut's move, where that cut removed text under the mark
 * (./transfers.ts), a drag that moves text under it, a paste over the original's words that
 * replaces them, and a paste of plain text, whose markdown its writer wrote. Any other paste or
 * drop is a copy and loses it: a copy pasted after its original was deleted would otherwise bring
 * an orphan's mark back for the server to attach. How the text arrived - a paste, a paste onto
 * selected cells, a drop of this editor's own drag or one from outside it - is the classifier's
 * answer (./transfers.ts), never read off the selection.
 *
 * The editor's copy writes its plain text without these marks (`copiedText`), so a paste of that
 * text brings none back.
 */
import {
  Fragment,
  type Mark,
  type Node as ProseMirrorNode,
  type Schema,
  Slice,
} from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { type __Area, TableMap } from "@milkdown/kit/prose/tables";
import { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { RECORD_MARK_TYPES } from "./record-mark-retype";
import { type Arrival, arrivingIn, type OpenCut, removedHolders, transferOf } from "./transfers";
import { type UndrawnNode, undrawnOf } from "./undrawn-blocks";

/**
 * The cells a grid paste writes, which the clipboard's grid paths name (./clipboard-paste.ts):
 * the table, by the position its content starts at, the first row and column written, and the
 * size of the pasted grid before it was repeated to fill the selection.
 */
export interface PastedCells {
  tableStart: number;
  top: number;
  left: number;
  pastedWidth: number;
  pastedHeight: number;
}

/** A record mark's identity: its type and its `id`. */
function identityOf(mark: Mark): string {
  return `${mark.type.name} ${String(mark.attrs.id)}`;
}

/** A range of the document before the paste, in its positions. */
interface Range {
  from: number;
  to: number;
}

/** Each record mark `fragment` holds, by its identity. */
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

/** `fragment` without `marks` on any of its nodes. */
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

/** The identities of the record marks on the text of `doc` inside `ranges`, and of those on its
 *  text outside them. */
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

/** The identities of the record marks on the text of the blocks `view`'s progressive build has
 *  not drawn yet. */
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

/** The identities of the record marks on the text each cut removed, by the cut. */
const cutMarks = new WeakMap<OpenCut, ReadonlySet<string>>();

/** Whether `arrival` is the editor's open cut's move, where that cut removed text under the mark
 *  `identity`. */
function keptByCut(arrival: Arrival | null, identity: string): boolean {
  const cut = arrival?.cut ?? null;
  return cut !== null && cutMarks.get(cut)?.has(identity) === true;
}

/**
 * `slice`, arriving in `view` by a paste or a drop, without each record mark whose id covers
 * other text of the document, or that the editor cannot tell is its own text put back
 * (`asText`: a paste of plain text, whose markdown its writer wrote, keeps its marks there). A
 * paste onto selected cells is a grid, which `cellsWithoutCopiedMarks` decides cell by cell; a
 * drop is never one, whatever the selection.
 */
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

/** The rows and columns of the cells of `table` whose text holds a record mark of each
 *  identity. */
function cellsHolding(table: ProseMirrorNode): Map<string, Set<string>> {
  const map = TableMap.get(table);
  const holding = new Map<string, Set<string>>();
  for (let row = 0; row < map.height; row += 1) {
    for (let column = 0; column < map.width; column += 1) {
      table.nodeAt(map.map[row * map.width + column])?.descendants((node) => {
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

/**
 * The cells a grid paste writes into `view`'s table, without the record marks a copy does not
 * keep, read by row and column: one edit writes the same marked text more than once there, since
 * the grid repeats the pasted cells to fill the selection. The cells at the rows and columns that
 * held a mark's text before the paste keep it. Where none of them is among the cells the paste
 * writes, every written cell loses it while it covers other text; where it covers none, the cells
 * of the grid's first repetition, from the top-left written cell as many rows and columns as the
 * pasted grid, keep it only where the paste names the open cut that removed text under it. Every
 * other written cell loses it.
 */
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
      const offset = map.map[row * map.width + column];
      const cell = table.nodeAt(offset);
      if (cell === null) continue;
      const start = written.tableStart + offset;
      replaced.push({ from: start + 1, to: start + cell.nodeSize - 1 });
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

/** How many characters of `doc`'s text carry a record mark of each identity `wanted` names. */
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

/**
 * Decides each paste's and each drop's slice (`withoutCopiedMarks`) before any handler inserts it,
 * and records, for each cut, the record marks it removed, which its move reads: by the cut's rule
 * (`removedHolders`, ./transfers.ts), each mark its copy holds that fewer characters of the
 * document carry after the cut than before it.
 */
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

/** Whether `content` is one run of text, following single children down, as
 *  `@milkdown/plugin-clipboard`'s copy reads a slice it writes as its words alone. */
function isOneRun(content: Fragment): boolean {
  if (content.childCount !== 1) return false;
  const child = content.firstChild;
  if (child === null) return false;
  return child.isText || isOneRun(child.content);
}

/** `slice`'s content with each typed block that an open side of the slice cuts, below `openStart`
 *  on its first side and `openEnd` on its last, put down as its content: a copy of words inside
 *  a typed block holds that block open, as `Selection.content()` holds every parent of the
 *  selection. */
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

/**
 * The plain text the editor's copy of `slice` writes: Markdown through `serialize`, with each
 * typed block's written id (`{#k}`) and without any comment, suggestion or ask span, so a paste of
 * it brings no record mark back and keeps a typed block's id by the block-id plugin's rule for
 * plain text. Only a typed block the copy holds whole writes its directive: a typed block around
 * the copied words is written as the words it holds, since its directive would put the block,
 * its id and its attributes around part of its words wherever the text is pasted. One run of text
 * is its words alone, as Milkdown's copy writes it, unless the copy holds a typed block whole: a
 * typed block holding one plain paragraph is Markdown too, or it would copy as its words alone.
 */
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
  const doc = schema.topNodeType.createAndFill(undefined, content);
  if (doc === null) return words;
  const unmarked = new Transform(doc);
  for (const name of RECORD_MARK_TYPES) {
    const type = schema.marks[name];
    if (type !== undefined) unmarked.removeMark(0, doc.content.size, type);
  }
  return serialize(unmarked.doc);
}
