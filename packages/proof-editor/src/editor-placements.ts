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
  /** Whether this read measured every block: the first read, one after a width change or a size
   *  change no transaction made, and one that cannot follow the transactions since the last read
   *  (a step that can change the whole drawing, or more than `PENDING_LIMIT` of them). False
   *  where it measured only the changed blocks, or nothing because nothing it reads changed. */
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
  indexes: Record<Kind, Index>;
};
/** The most transactions a reader holds between two reads. While no read comes (a hidden
 *  editor, a background tab), each would keep its steps and documents; past this many the reader
 *  forgets its last read instead, and the next read measures every block. */
const PENDING_LIMIT = 64;

type PlacementView = Pick<EditorView, "dom" | "nodeDOM" | "state">;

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
): Group {
  const blocks: LocalPlacements = new Map();
  const marks: LocalPlacements = new Map();
  const top = block === null ? 0 : block.getBoundingClientRect().top - origin;
  if (block === null) return { blocks, marks, top };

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
  // A block or a mark a fold hides takes its fold's place, the top of the outermost hidden block
  // that holds it (`foldAnchor`), and each fold's box is read once: reading the box of what the
  // fold hides would make the browser lay out the hidden content, and would place it over the
  // visible blocks below the fold.
  const foldTops = new Map<Element, number>();
  const topOf = (element: Element): number => {
    if (element === block) return 0;
    const anchor = foldAnchor(element);
    if (!anchor.hasAttribute(OUTLINE_HIDDEN_ATTR)) {
      return element.getBoundingClientRect().top - origin - top;
    }
    let foldTop = foldTops.get(anchor);
    if (foldTop === undefined) {
      foldTop = anchor === block ? 0 : anchor.getBoundingClientRect().top - origin - top;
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
  return { blocks, marks, top };
}

function orderOf(group: Group) {
  return kinds
    .flatMap((kind) => [...group[kind]].map(([id, { pos }]) => ({ kind, id, pos })))
    .sort((a, b) => a.pos - b.pos);
}

function sameGroupLayout(previous: Group, next: Group): boolean {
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

export function createPlacementReader(visit?: () => void, visitIndex?: () => void) {
  let published: EditorPlacements = {
    blocks: new Map(),
    marks: new Map(),
    layout: {},
    readEveryBlock: false,
  };
  let pending: Transaction[] = [];
  let previous: Snapshot | undefined;

  function note(transaction: Transaction): void {
    if (previous === undefined || !transaction.docChanged) return;
    if (pending.length === PENDING_LIMIT) {
      previous = undefined;
      pending = [];
      return;
    }
    pending.push(transaction);
  }

  const plugin = noteTransactions(note);

  function read(view: PlacementView, markRoot: HTMLElement): EditorPlacements {
    const doc = view.state.doc;
    const { top: origin, width, height } = view.dom.getBoundingClientRect();
    const markOrigin = origin - markRoot.getBoundingClientRect().top;
    const transactions = pending;
    pending = [];
    if (
      doc === previous?.doc &&
      previous.width === width &&
      previous.height === height &&
      previous.markOrigin === markOrigin
    ) {
      // Nothing measured: the last read's snapshot, which may have read every block, stands.
      if (published.readEveryBlock) published = { ...published, readEveryBlock: false };
      return published;
    }

    const change =
      previous?.width === width ? changedSince(previous.doc, doc, transactions) : undefined;
    const positions = new Float64Array(doc.childCount);
    const tops = new Float64Array(doc.childCount);
    let groups: Group[];
    let indexes: Record<Kind, Index>;
    let layoutChanged = true;
    let readEveryBlock = false;
    if (change && previous) {
      const { from, oldEnd, newEnd } = change;
      layoutChanged = oldEnd !== newEnd || previous.markOrigin !== markOrigin;
      let pos = doc.resolve(0).posAtIndex(from);
      const edited: Group[] = [];
      positions.set(previous.positions.subarray(0, from));
      tops.set(previous.tops.subarray(0, from));
      for (let index = from; index < newEnd; index++) {
        const node = doc.child(index);
        const group = groupAt(node, blockElement(view, index, pos), origin, visit);
        edited.push(group);
        positions[index] = pos;
        tops[index] = group.top;
        pos += node.nodeSize;
        if (!layoutChanged && !sameGroupLayout(previous.groups[index], group)) {
          layoutChanged = true;
        }
      }
      const boundary = oldEnd < previous.groups.length && blockElement(view, newEnd, pos);
      const shift = boundary
        ? boundary.getBoundingClientRect().top - origin - previous.tops[oldEnd]
        : 0;
      if (shift !== 0) layoutChanged = true;
      const moved = doc.content.size - previous.doc.content.size;
      // Translate the untouched suffix as numeric columns, not by rebuilding placement records.
      if (shift === 0) tops.set(previous.tops.subarray(oldEnd), newEnd);
      if (moved === 0) positions.set(previous.positions.subarray(oldEnd), newEnd);
      if (shift !== 0 || moved !== 0) {
        for (let index = newEnd, oldIndex = oldEnd; index < doc.childCount; index++, oldIndex++) {
          if (shift !== 0) tops[index] = previous.tops[oldIndex] + shift;
          if (moved !== 0) positions[index] = previous.positions[oldIndex] + moved;
        }
      }
      groups = previous.groups.slice();
      groups.splice(from, oldEnd - from, ...edited);
      indexes = updateIndexes(previous, groups, from, newEnd, visitIndex);
    } else {
      // At first draw or a width/height change not caused by a transaction, every block can reflow.
      readEveryBlock = true;
      groups = [];
      doc.forEach((node, pos, index) => {
        const group = groupAt(node, blockElement(view, index, pos), origin, visit);
        groups.push(group);
        positions[index] = pos;
        tops[index] = group.top;
      });
      indexes = indexGroups(groups, visitIndex);
    }
    previous = { doc, width, height, markOrigin, groups, indexes, positions, tops };
    published = {
      blocks: project(previous, "blocks", view.dom, 0),
      marks: project(previous, "marks", markRoot, markOrigin),
      layout: layoutChanged ? {} : published.layout,
      readEveryBlock,
    };
    return published;
  }

  return { note, plugin, read };
}
