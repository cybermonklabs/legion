import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { changedSince, noteTransactions } from "./changed-document-range";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { RECORD_MARK_TYPES } from "./record-mark-retype";

type Placement = { pos: number; top: number };
type LocalPlacements = Map<string, Placement>;
type Group = { blocks: LocalPlacements; marks: LocalPlacements; top: number };
type PlacementMap = ReadonlyMap<string, Placement> & { readonly root?: HTMLElement };
export type EditorPlacements = {
  blocks: PlacementMap;
  marks: PlacementMap;
  /** Same identity while anchor membership, document order, and vertical offsets are unchanged.
   *  The maps still report current absolute positions, even after a position-only shift. */
  layout: object;
  /** True where this read measured every top-level block. */
  readEveryBlock: boolean;
};
type Index = Map<string, readonly number[]>;
type Kind = "blocks" | "marks";
const kinds = ["blocks", "marks"] as const;
/** What the last read measured, and the document and geometry it measured them in. */
type Snapshot = {
  doc: ProseMirrorNode;
  width: number;
  height: number;
  markOrigin: number;
  groups: Group[];
  positions: Float64Array;
  tops: Float64Array;
  bottoms: Float64Array;
  indexes: Record<Kind, Index>;
};
type Measured = Pick<Snapshot, "groups" | "indexes" | "positions" | "tops" | "bottoms">;
/** The most transactions a reader holds between two reads. While no read comes (a hidden
 *  editor, a background tab), each would keep its steps and documents; past this many the reader
 *  forgets its last read instead, and the next read measures every block. */
const PENDING_LIMIT = 64;

type PlacementView = Pick<EditorView, "dom" | "nodeDOM" | "posAtDOM" | "state">;
type Change = { from: number; oldEnd: number; newEnd: number };

function blockElement(view: PlacementView, index: number, pos: number): Element | null {
  // Ordinary top-level DOM is one element per block. Boundary decorations can add siblings.
  if (view.dom.children.length === view.state.doc.childCount) return view.dom.children.item(index);
  const element = view.nodeDOM(pos);
  return element?.nodeType === 1 ? (element as Element) : null;
}

function groupAt(
  node: ProseMirrorNode,
  block: Element | null,
  origin: number,
  visit?: () => void
): { group: Group; bottom: number } {
  const blocks: LocalPlacements = new Map();
  const marks: LocalPlacements = new Map();
  if (block === null) return { group: { blocks, marks, top: 0 }, bottom: 0 };
  const box = block.getBoundingClientRect();
  const top = box.top - origin;

  const blockElements = new Map<string, Element>();
  const markElements = new Map<string, Element>();
  const blockId = block.getAttribute("data-block-id");
  if (blockId) blockElements.set(blockId, block);
  for (const descendant of block.querySelectorAll("[data-block-id], [data-id]")) {
    const id = descendant.getAttribute("data-block-id");
    if (id && !blockElements.has(id)) blockElements.set(id, descendant);
    const mark = descendant.getAttribute("data-id");
    if (mark && !markElements.has(mark)) markElements.set(mark, descendant);
  }
  // A block or a mark with no box, such as one in a decision's option list while the caret is
  // outside the decision, has a box that reads as zeros, which would place it at the root's top
  // negated, a place each scroll moves. It takes the top of its nearest ancestor with a box,
  // inside its top-level block, and what it holds takes that top unread.
  const boxless = new Map<Element, number>();
  const boxTop = (element: Element): number => {
    if (element === block) return 0;
    if (boxless.size > 0) {
      for (let up = element.parentElement; up !== null && up !== block; up = up.parentElement) {
        const taken = boxless.get(up);
        if (taken !== undefined) return taken;
      }
    }
    const box = element.getBoundingClientRect();
    const zeros = box.top === 0 && box.bottom === 0 && box.width === 0 && box.height === 0;
    if (!zeros || element.getClientRects().length > 0) return box.top - origin - top;
    const taken = element.parentElement === null ? 0 : boxTop(element.parentElement);
    boxless.set(element, taken);
    return taken;
  };
  // A block or a mark a fold hides takes its fold's place, the top of the outermost hidden block
  // that holds it (`foldAnchor`), and each fold's box is read once: reading the box of what the
  // fold hides would make the browser lay out the hidden content, and would place it over the
  // visible blocks below the fold.
  const foldTops = new Map<Element, number>();
  const topOf = (element: Element): number => {
    if (element === block) return 0;
    const anchor = foldAnchor(element);
    if (!anchor.hasAttribute(OUTLINE_HIDDEN_ATTR)) return boxTop(element);
    let foldTop = foldTops.get(anchor);
    if (foldTop === undefined) {
      foldTop = boxTop(anchor);
      foldTops.set(anchor, foldTop);
    }
    return foldTop;
  };
  const measure = (descendant: ProseMirrorNode, pos: number) => {
    visit?.();
    const id = descendant.attrs.blockId;
    if (typeof id === "string" && !blocks.has(id)) {
      const element = blockElements.get(id);
      if (element) blocks.set(id, { pos, top: topOf(element) });
    }
    if (!descendant.isText) return;
    for (const mark of descendant.marks) {
      const id = mark.attrs.id;
      if (typeof id !== "string" || !RECORD_MARK_TYPES.has(mark.type.name) || marks.has(id))
        continue;
      const element = markElements.get(id);
      if (element) marks.set(id, { pos, top: topOf(element) });
    }
  };
  measure(node, 0);
  node.descendants((descendant, pos) => measure(descendant, pos + 1));
  return { group: { blocks, marks, top }, bottom: box.bottom - origin };
}

function orderOf(group: Group) {
  return kinds
    .flatMap((kind) => [...group[kind]].map(([id, { pos }]) => ({ kind, id, pos })))
    .sort((a, b) => a.pos - b.pos);
}

function sameGroupLayout(previous: Group, next: Group): boolean {
  // The host retains its maps while the layout identity holds, so measured moves must be exact.
  if (previous.top !== next.top) return false;
  let shift: number | undefined;
  let sameOrder = true;
  for (const kind of kinds) {
    if (previous[kind].size !== next[kind].size) return false;
    for (const [id, before] of previous[kind]) {
      const after = next[kind].get(id);
      if (after === undefined || before.top !== after.top) return false;
      const offset = after.pos - before.pos;
      shift ??= offset;
      if (shift !== offset) sameOrder = false;
    }
  }
  if (sameOrder) return true;
  const left = orderOf(previous);
  const right = orderOf(next);
  return left.every(
    ({ kind, id, pos }, index) =>
      right[index].kind === kind &&
      right[index].id === id &&
      (pos === left[index - 1]?.pos) === (right[index].pos === right[index - 1]?.pos)
  );
}

function indexGroups(groups: readonly Group[], visit?: () => void): Record<Kind, Index> {
  const indexes = { blocks: new Map<string, number[]>(), marks: new Map<string, number[]>() };
  for (const [index, group] of groups.entries()) {
    visit?.();
    for (const kind of kinds) {
      for (const id of group[kind].keys()) {
        const held = indexes[kind].get(id);
        if (held === undefined) indexes[kind].set(id, [index]);
        else held.push(index);
      }
    }
  }
  return indexes;
}

function updateIndexes(
  previous: Snapshot,
  groups: readonly Group[],
  from: number,
  end: number,
  visit?: () => void
): Record<Kind, Index> {
  // Splitting/joining blocks changes their ordinals, but not the geometry of the cached groups.
  if (groups.length !== previous.groups.length) return indexGroups(groups, visit);
  const indexes = { ...previous.indexes };
  for (let index = from; index < end; index++) {
    visit?.();
    for (const kind of kinds) {
      const before = previous.groups[index][kind];
      const after = groups[index][kind];
      for (const id of before.keys()) {
        if (after.has(id)) continue;
        if (indexes[kind] === previous.indexes[kind]) indexes[kind] = new Map(indexes[kind]);
        const rest = indexes[kind].get(id)?.filter((position) => position !== index);
        if (rest?.length) indexes[kind].set(id, rest);
        else indexes[kind].delete(id);
      }
      for (const id of after.keys()) {
        if (before.has(id)) continue;
        if (indexes[kind] === previous.indexes[kind]) indexes[kind] = new Map(indexes[kind]);
        const held = indexes[kind].get(id);
        indexes[kind].set(id, held ? [...held, index].sort((a, b) => a - b) : [index]);
      }
    }
  }
  return indexes;
}

/** A published map is a snapshot. Normal callers look up one ID; enumerating it is explicit. */
function project(snapshot: Snapshot, kind: Kind, root: HTMLElement, origin: number): PlacementMap {
  const index = snapshot.indexes[kind];
  const get = (id: string): Placement | undefined => {
    const slot = index.get(id)?.[0];
    if (slot === undefined) return undefined;
    const local = snapshot.groups[slot][kind].get(id);
    if (local === undefined) return undefined;
    return {
      pos: snapshot.positions[slot] + local.pos,
      top: snapshot.tops[slot] + local.top + origin,
    };
  };
  const materialize = () => {
    const entries = new Map<string, Placement>();
    for (const group of snapshot.groups) {
      for (const id of group[kind].keys()) {
        if (entries.has(id)) continue;
        const value = get(id);
        if (value !== undefined) entries.set(id, value);
      }
    }
    return entries;
  };
  const projection: PlacementMap = {
    root,
    size: index.size,
    get,
    has: (id) => index.has(id),
    entries: () => materialize().entries(),
    keys: () => materialize().keys(),
    values: () => materialize().values(),
    forEach: (visit, receiver) => {
      for (const [id, placement] of materialize()) visit.call(receiver, placement, id, projection);
    },
    [Symbol.iterator]: () => materialize().entries(),
  };
  return projection;
}

function samePlace(a: number, b: number): boolean {
  return Math.abs(a - b) <= 0.5;
}

function lastBottom(view: PlacementView, origin: number): number {
  const { doc } = view.state;
  const last = doc.lastChild;
  const element = last && blockElement(view, doc.childCount - 1, doc.content.size - last.nodeSize);
  return element ? element.getBoundingClientRect().bottom - origin : 0;
}

/** Every block's group: the first read, and each read that cannot tell which blocks moved. */
function readEveryGroup(
  view: PlacementView,
  origin: number,
  visit?: () => void,
  visitIndex?: () => void
): Measured {
  const { doc } = view.state;
  const positions = new Float64Array(doc.childCount);
  const tops = new Float64Array(doc.childCount);
  const bottoms = new Float64Array(doc.childCount);
  const groups: Group[] = [];
  doc.forEach((node, pos, index) => {
    const read = groupAt(node, blockElement(view, index, pos), origin, visit);
    groups.push(read.group);
    positions[index] = pos;
    tops[index] = read.group.top;
    bottoms[index] = read.bottom;
  });
  return { groups, indexes: indexGroups(groups, visitIndex), positions, tops, bottoms };
}

/**
 * How far the blocks that a read of the blocks of `change` alone keeps may have moved unseen
 * (`unseen`), and the shift that moves the blocks below the change; undefined where they did not
 * stand still, and only a read of every block places them.
 *
 * Such a read measures the blocks of `change`, keeps each block above them where the last read put
 * it, and moves each block below them by the boundary's shift, the move of the first of them. It
 * relies on three things:
 * - The block above the change keeps its top and its bottom (above the first block nothing can
 *   move): a block above it that moved with no resize, as a margin moves it, moves it too.
 * - The last block's bottom moves by the boundary's shift, so the blocks below the change moved
 *   as one. The last block's bottom stands for the root's height, because the editor's minimum
 *   height holds the root still on a short document.
 * - Each reported block (`reported`, from `moved`) outside the change stands where this read
 *   places it: the block observer reports each block whose box resized, so a block that no report
 *   names kept its size. The browser reports sizes after a frame's animation-frame callbacks, so
 *   a report can come after the read that measured the resize, the read of a line that an edit
 *   wrapped or of a block it added, and such a block stands where that read put it.
 * Each holds within half a pixel, because box reads round. What they absorb, the larger of the
 * moves of the block above's top and bottom, the last bottom's move past the shift, and the
 * largest move of a reported block, summed, is `unseen`.
 */
function outsideMove(
  view: PlacementView,
  previous: Snapshot,
  { from, oldEnd, newEnd }: Change,
  reported: ReadonlySet<Element>,
  origin: number
): { shift: number; unseen: number } | undefined {
  const { doc } = view.state;
  const moved = doc.content.size - previous.doc.content.size;
  let unseen = 0;
  if (from > 0) {
    const above = blockElement(view, from - 1, previous.positions[from - 1]);
    if (above === null) return undefined;
    const box = above.getBoundingClientRect();
    unseen = Math.max(
      Math.abs(box.top - origin - previous.tops[from - 1]),
      Math.abs(box.bottom - origin - previous.bottoms[from - 1])
    );
    if (unseen > 0.5) return undefined;
  }
  let shift = 0;
  if (oldEnd < previous.groups.length) {
    const boundary = blockElement(view, newEnd, previous.positions[oldEnd] + moved);
    if (boundary === null) return undefined;
    const box = boundary.getBoundingClientRect();
    shift = box.top - origin - previous.tops[oldEnd];
    const bottom = newEnd === doc.childCount - 1 ? box.bottom - origin : lastBottom(view, origin);
    const apart = Math.abs(bottom - previous.bottoms[previous.groups.length - 1] - shift);
    if (apart > 0.5) return undefined;
    unseen += apart;
  }
  let reportedApart = 0;
  for (const element of reported) {
    if (element.parentNode !== view.dom) continue;
    const index = doc.resolve(view.posAtDOM(element, 0)).index(0);
    if (index >= from && index < newEnd) continue;
    const below = index >= newEnd;
    const old = below ? index - newEnd + oldEnd : index;
    if (old >= previous.groups.length) return undefined;
    const offset = below ? shift : 0;
    const pos = previous.positions[old] + (below ? moved : 0);
    if (blockElement(view, index, pos) !== element) return undefined;
    const box = element.getBoundingClientRect();
    const apart = Math.max(
      Math.abs(box.top - origin - previous.tops[old] - offset),
      Math.abs(box.bottom - origin - previous.bottoms[old] - offset)
    );
    if (apart > 0.5) return undefined;
    reportedApart = Math.max(reportedApart, apart);
  }
  return { shift, unseen: unseen + reportedApart };
}

/** The groups of the blocks `change` names, measured, with the previous read's groups for the
 *  rest, those below the change moved by `shift` (`outsideMove`). */
function readChangedGroups(
  view: PlacementView,
  previous: Snapshot,
  { from, oldEnd, newEnd }: Change,
  shift: number,
  origin: number,
  visit?: () => void,
  visitIndex?: () => void
): { measured: Measured; layoutChanged: boolean } {
  const { doc } = view.state;
  const positions = new Float64Array(doc.childCount);
  const tops = new Float64Array(doc.childCount);
  const bottoms = new Float64Array(doc.childCount);
  positions.set(previous.positions.subarray(0, from));
  tops.set(previous.tops.subarray(0, from));
  bottoms.set(previous.bottoms.subarray(0, from));
  const edited: Group[] = [];
  let layoutChanged = oldEnd !== newEnd || shift !== 0;
  let pos = doc.resolve(0).posAtIndex(from);
  for (let index = from; index < newEnd; index++) {
    const node = doc.child(index);
    const read = groupAt(node, blockElement(view, index, pos), origin, visit);
    edited.push(read.group);
    positions[index] = pos;
    tops[index] = read.group.top;
    bottoms[index] = read.bottom;
    pos += node.nodeSize;
    if (!layoutChanged && !sameGroupLayout(previous.groups[index], read.group)) {
      layoutChanged = true;
    }
  }
  const moved = doc.content.size - previous.doc.content.size;
  // Translate the untouched suffix as numeric columns, not by rebuilding placement records.
  if (shift === 0) {
    tops.set(previous.tops.subarray(oldEnd), newEnd);
    bottoms.set(previous.bottoms.subarray(oldEnd), newEnd);
  }
  if (moved === 0) positions.set(previous.positions.subarray(oldEnd), newEnd);
  if (shift !== 0 || moved !== 0) {
    for (let index = newEnd, oldIndex = oldEnd; index < doc.childCount; index++, oldIndex++) {
      if (shift !== 0) {
        tops[index] = previous.tops[oldIndex] + shift;
        bottoms[index] = previous.bottoms[oldIndex] + shift;
      }
      if (moved !== 0) positions[index] = previous.positions[oldIndex] + moved;
    }
  }
  const groups = previous.groups.slice();
  groups.splice(from, oldEnd - from, ...edited);
  const indexes = updateIndexes(previous, groups, from, newEnd, visitIndex);
  return { measured: { groups, indexes, positions, tops, bottoms }, layoutChanged };
}

/**
 * The reader of the editor's placements: the first position and the top of each identified block
 * and each record mark. Its first read, and each read that cannot tell which blocks moved, reads
 * every top-level block. Another read measures only the blocks that the transactions since the
 * last read changed (`note`, which `plugin` calls), and keeps the rest where earlier reads put
 * them, those below the change moved by the boundary's shift, where `outsideMove` finds that
 * nothing else moved; a read with no transaction and no move answers the last read's places.
 *
 * It sees no move itself. The block observer (`watch`) tells it which blocks resized (`moved`),
 * and a caller that knows of a move that no block's resize shows, such as a font face that
 * arrives, has it read every block (`forget`).
 */
export function createPlacementReader(visit?: () => void, visitIndex?: () => void) {
  let published: EditorPlacements = {
    blocks: new Map(),
    marks: new Map(),
    layout: {},
    readEveryBlock: false,
  };
  let pending: Transaction[] = [];
  let previous: Snapshot | undefined;
  let reported = new Set<Element>();
  /** What `outsideMove` absorbed in each read since the last read of every block, summed: a move
   *  under half a pixel that no report names passes each read's checks, and such moves add up.
   *  A read that would take the sum past half a pixel reads every block. */
  let drift = 0;
  const watchers = new Set<() => void>();

  function note(transaction: Transaction): void {
    if (previous === undefined || !transaction.docChanged) return;
    // A transaction tried on a state the view never takes (`state.apply`, to see whether an edit
    // throws) is noted too, and the next one the view takes starts from the document before it.
    while (pending.length > 0 && pending[pending.length - 1].doc !== transaction.before) {
      pending.pop();
    }
    if (pending.length === PENDING_LIMIT) {
      previous = undefined;
      pending = [];
      return;
    }
    pending.push(transaction);
  }

  const plugin = noteTransactions(note);

  /** Tells the reader that the boxes of `blocks`, children of the editor's root, resized: its next
   *  read reads every block, unless each of them the root still holds is one that the
   *  transactions since the last read changed, or stands where that read places it
   *  (`outsideMove`). */
  function moved(blocks: Iterable<Element>): void {
    if (previous === undefined) return;
    for (const block of blocks) reported.add(block);
  }

  /** Has the next read read every block, and calls the `onMoved` of each watch. */
  function forget(): void {
    previous = undefined;
    pending = [];
    reported.clear();
    for (const watcher of watchers) watcher();
  }

  /** Watches the border box of each element child of `dom`, the editor's root, a child added
   *  later included: each resize tells the reader which blocks moved (`moved`) and calls
   *  `onMoved`. Answers the function that stops this watch. */
  function watch(
    dom: HTMLElement,
    onMoved: () => void,
    onMeasured?: (start: number, end: number) => void
  ): () => void {
    const editorWindow = dom.ownerDocument.defaultView;
    if (editorWindow === null) return () => {};
    const sizes = new editorWindow.ResizeObserver((entries) => {
      const started = onMeasured === undefined ? 0 : performance.now();
      moved(entries.map((entry) => entry.target));
      onMoved();
      onMeasured?.(started, performance.now());
    });
    const children = new editorWindow.MutationObserver((records) => {
      const started = onMeasured === undefined ? 0 : performance.now();
      for (const record of records) {
        for (const node of record.removedNodes) {
          if (node.nodeType === 1) sizes.unobserve(node as Element);
        }
        for (const node of record.addedNodes) {
          if (node.nodeType === 1 && node.parentNode === dom) {
            sizes.observe(node as Element, { box: "border-box" });
          }
        }
      }
      onMeasured?.(started, performance.now());
    });
    for (const child of dom.children) sizes.observe(child, { box: "border-box" });
    children.observe(dom, { childList: true });
    const watcher = () => onMoved();
    watchers.add(watcher);
    return () => {
      sizes.disconnect();
      children.disconnect();
      watchers.delete(watcher);
    };
  }

  function read(view: PlacementView, markRoot: HTMLElement): EditorPlacements {
    const doc = view.state.doc;
    const { top: origin, width, height } = view.dom.getBoundingClientRect();
    const markOrigin = origin - markRoot.getBoundingClientRect().top;
    const transactions = pending;
    pending = [];
    const reports = reported;
    reported = new Set();
    const last = previous;
    let measured: Measured | undefined;
    let layoutChanged = true;
    // A subpixel width change can reflow a mark without changing any block's height.
    if (last !== undefined && last.width === width) {
      // With no transaction the change is the empty one after the last block, so `outsideMove`
      // finds whether any block resized and whether the last block kept its box.
      const end = doc.childCount;
      const change =
        transactions.length > 0
          ? changedSince(last.doc, doc, transactions)
          : doc === last.doc &&
              samePlace(last.height, height) &&
              samePlace(last.markOrigin, markOrigin)
            ? { from: end, oldEnd: end, newEnd: end }
            : undefined;
      const outside = change && outsideMove(view, last, change, reports, origin);
      if (change !== undefined && outside !== undefined && drift + outside.unseen <= 0.5) {
        drift += outside.unseen;
        if (transactions.length === 0) {
          if (published.readEveryBlock) published = { ...published, readEveryBlock: false };
          return published;
        }
        const ranged = readChangedGroups(
          view,
          last,
          change,
          outside.shift,
          origin,
          visit,
          visitIndex
        );
        measured = ranged.measured;
        layoutChanged = ranged.layoutChanged || last.markOrigin !== markOrigin;
      }
    }
    if (measured === undefined) drift = 0;
    previous = {
      doc,
      width,
      height,
      markOrigin,
      ...(measured ?? readEveryGroup(view, origin, visit, visitIndex)),
    };
    published = {
      blocks: project(previous, "blocks", view.dom, 0),
      marks: project(previous, "marks", markRoot, markOrigin),
      layout: layoutChanged ? {} : published.layout,
      readEveryBlock: measured === undefined,
    };
    return published;
  }

  return { note, plugin, read, moved, forget, watch };
}
