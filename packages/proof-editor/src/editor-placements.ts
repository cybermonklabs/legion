import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { changedTopLevelBlocks } from "./changed-document-range";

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
};
type Index = Map<string, readonly number[]>;
type Kind = "blocks" | "marks";
const kinds = ["blocks", "marks"] as const;
type Snapshot = {
  groups: Group[];
  positions: Float64Array;
  tops: Float64Array;
  indexes: Record<Kind, Index>;
};
const recordMarks = { proofComment: true, proofSuggestion: true, dispatchAsk: true };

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
  const measure = (descendant: ProseMirrorNode, pos: number) => {
    visit?.();
    const id = descendant.attrs.blockId;
    if (typeof id === "string" && !blocks.has(id)) {
      const element = blockElements.get(id);
      if (element) {
        blocks.set(id, {
          pos,
          top: element === block ? 0 : element.getBoundingClientRect().top - origin - top,
        });
      }
    }
    if (!descendant.isText) return;
    for (const mark of descendant.marks) {
      const id = mark.attrs.id;
      if (typeof id !== "string" || !Object.hasOwn(recordMarks, mark.type.name) || marks.has(id))
        continue;
      const element = markElements.get(id);
      if (element) marks.set(id, { pos, top: element.getBoundingClientRect().top - origin - top });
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
  let previousDoc: ProseMirrorNode | undefined;
  let previousWidth = 0;
  let previousHeight = 0;
  let previousMarkOrigin = 0;
  let published: EditorPlacements = { blocks: new Map(), marks: new Map(), layout: {} };
  let pending: Transaction[] = [];
  let previous: Snapshot | undefined;

  function note(transaction: Transaction): void {
    if (previousDoc !== undefined && transaction.docChanged) pending.push(transaction);
  }

  const plugin = $prose(
    () =>
      new Plugin({
        state: {
          init: () => null,
          apply(transaction) {
            note(transaction);
            return null;
          },
        },
      })
  );

  function read(view: PlacementView, markRoot: HTMLElement): EditorPlacements {
    const doc = view.state.doc;
    const { top: origin, width, height } = view.dom.getBoundingClientRect();
    const markOrigin = origin - markRoot.getBoundingClientRect().top;
    const transactions = pending;
    pending = [];
    if (
      doc === previousDoc &&
      previousWidth === width &&
      previousHeight === height &&
      previousMarkOrigin === markOrigin
    ) {
      return published;
    }

    const change =
      previousDoc &&
      previousWidth === width &&
      transactions[0]?.before === previousDoc &&
      transactions.at(-1)?.doc === doc
        ? changedTopLevelBlocks(previousDoc, doc, transactions)
        : undefined;
    const positions = new Float64Array(doc.childCount);
    const tops = new Float64Array(doc.childCount);
    let groups: Group[];
    let indexes: Record<Kind, Index>;
    let layoutChanged = true;
    if (change && previous && previousDoc) {
      const { from, oldEnd, newEnd } = change;
      layoutChanged = oldEnd !== newEnd || previousMarkOrigin !== markOrigin;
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
      const moved = doc.content.size - previousDoc.content.size;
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
      groups = [];
      doc.forEach((node, pos, index) => {
        const group = groupAt(node, blockElement(view, index, pos), origin, visit);
        groups.push(group);
        positions[index] = pos;
        tops[index] = group.top;
      });
      indexes = indexGroups(groups, visitIndex);
    }
    previous = { groups, indexes, positions, tops };
    previousDoc = doc;
    previousWidth = width;
    previousHeight = height;
    previousMarkOrigin = markOrigin;
    published = {
      blocks: project(previous, "blocks", view.dom, 0),
      marks: project(previous, "marks", markRoot, markOrigin),
      layout: layoutChanged ? {} : published.layout,
    };
    return published;
  }

  return { note, plugin, read };
}
