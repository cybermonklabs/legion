import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { type Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { Mapping } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { BLOCK_ID_ATTR, blockIdOf, isIdentifiedBlock } from "./editor/schema/block-ids";
import { type Arrival, arrivingIn, type OpenCut, removedHolders } from "./transfers";
import { undrawnBlockIds } from "./undrawn-blocks";

/** Calls `f` once for each node inside the spans an edit changed, on one side of the edit, as the
 *  block-id plugin reads and counts them. */
export type ChangedNodes = (f: (node: ProseMirrorNode, pos: number) => void) => void;

function holdersIn(nodes: ChangedNodes, wanted: ReadonlyMap<string, number>): Map<string, number> {
  const held = new Map<string, number>();
  nodes((node) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    if (id !== null && wanted.has(id)) held.set(id, (held.get(id) ?? 0) + 1);
  });
  return held;
}

function withKeptIds(
  fragment: Fragment,
  keeps: (node: ProseMirrorNode, id: string) => boolean
): Fragment {
  let changed = false;
  const nodes: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    const id = blockIdOf(node);
    const lost = id !== null && !keeps(node, id);
    const content = withKeptIds(node.content, keeps);
    if (!lost && content === node.content) {
      nodes.push(node);
      return;
    }
    changed = true;
    nodes.push(
      lost
        ? node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: null }, content, node.marks)
        : node.copy(content)
    );
  });
  return changed ? Fragment.from(nodes) : fragment;
}

function identifiedIds(fragment: Fragment): string[] {
  const ids: string[] = [];
  withKeptIds(fragment, (node, id) => {
    if (isIdentifiedBlock(node)) ids.push(id);
    return true;
  });
  return ids;
}

const removedByCuts = new WeakMap<OpenCut, ReadonlyMap<string, ReadonlySet<number>>>();

/**
 * Records what the cut `cut`, which `tr` makes, removed for that cut's move: each id that a block
 * of its copy holds, read as `transformPasted` reads a pasted slice, and that fewer blocks hold
 * after the cut than before it (`removedHolders`), with the places, among that id's holders in the
 * copy in document order, of the holders the cut deleted. `before` and `after` read the spans `tr`
 * changed. Those spans hold the copy's blocks in the copy's order, after the ancestors of the cut
 * that the copy leaves out, as the copy of a whole block inside another leaves out the outer one:
 * the copy's holders of an id are the last of the spans' holders, and the ancestors take no place.
 */
export function recordCut(
  tr: Transaction,
  cut: OpenCut,
  before: ChangedNodes,
  after: ChangedNodes
): void {
  const copied = new Map<string, number>();
  for (const id of identifiedIds(cut.copy)) copied.set(id, (copied.get(id) ?? 0) + 1);
  const removed = new Map<string, ReadonlySet<number>>();
  const held = holdersIn(before, copied);
  const lost = removedHolders(copied.keys(), held, holdersIn(after, copied));
  for (const id of lost) {
    const copies = copied.get(id) ?? 0;
    if (copies === 1) {
      removed.set(id, new Set([0]));
      continue;
    }
    const places = new Set<number>();
    let place = copies - (held.get(id) ?? 0);
    before((node, pos) => {
      if (!isIdentifiedBlock(node) || blockIdOf(node) !== id) return;
      if (place >= 0 && tr.mapping.mapResult(pos, 1).deleted) places.add(place);
      place += 1;
    });
    removed.set(id, places);
  }
  removedByCuts.set(cut, removed);
}

/**
 * Whether `arrival`, a paste of plain text or a drop of the editor's own drag, holds an id it
 * wrote (`written`) outside itself, so that its block takes a new id: where the arrival's blocks
 * are all the blocks that hold the id (`counts`, `here`), a block of the document held it before
 * the arrival, read from the spans the arrival changed (`before`); a plain-text paste over that
 * holder keeps it only where the paste removed it. Every other arrival holds none outside.
 */
export function heldBeforeArrival(
  arrival: Arrival | undefined,
  written: ReadonlyMap<string, number>,
  counts: ReadonlyMap<string, number>,
  before: ChangedNodes
): (id: string, here: number) => boolean {
  const plainText = arrival?.kind === "paste" && arrival.plain;
  const localDrop = arrival?.kind === "drop" && arrival.local && !arrival.handle;
  if (!plainText && !localDrop) return () => false;
  let held: Map<string, number> | undefined;
  return (id, here) => {
    const wrote = written.get(id) ?? 0;
    if (wrote === 0 || (counts.get(id) ?? 0) !== here) return false;
    held ??= holdersIn(before, written);
    if (!plainText) return !held.has(id);
    return removedHolders([id], held, new Map([[id, here - wrote]])).has(id);
  };
}

/**
 * Asks, of each block id that a paste or a drop parsed from clipboard HTML carries, in document
 * order, whether its block keeps it: only where the arrival is the move of the open cut its
 * clipboard names, that cut removed the id at this place among the id's holders (`recordCut`), and
 * no block of the document holds it, drawn (`counts`) or not yet drawn. Every other block loses
 * its id, and the block-id plugin gives it a new one.
 */
export function pastedIdKeeps(
  view: EditorView,
  counts: () => ReadonlyMap<string, number>
): (id: string) => boolean {
  const arrival = arrivingIn(view);
  const removed = arrival?.cut ? removedByCuts.get(arrival.cut) : undefined;
  if (removed === undefined) return () => false;
  const places = new Map<string, number>();
  let held: ReadonlyMap<string, number> | undefined;
  let undrawn: ReadonlySet<string> | undefined;
  return (id) => {
    const place = places.get(id) ?? 0;
    places.set(id, place + 1);
    if (removed.get(id)?.has(place) !== true) return false;
    held ??= counts();
    undrawn ??= undrawnBlockIds(view);
    return (held.get(id) ?? 0) === 0 && !undrawn.has(id);
  };
}

/**
 * `nodes`, which a paste or a drop parsed from clipboard HTML, without the block id of each node
 * that is not a block, and without each block id that `keeps` (`pastedIdKeeps`), asked of the
 * blocks in document order, refuses. Every node is read, and the children of a node whatever
 * content its type allows, as a cut's record reads its copy (`recordCut`): a node that is not a
 * block takes no place among an id's holders there either.
 */
export function withPastedIds(nodes: Fragment, keeps: (id: string) => boolean): Fragment {
  return withKeptIds(nodes, (node, id) => isIdentifiedBlock(node) && keeps(id));
}

function textblockFrom(
  doc: ProseMirrorNode,
  pos: number
): { node: ProseMirrorNode; pos: number } | null {
  const $pos = doc.resolve(pos);
  if ($pos.parent.isTextblock) return { node: $pos.parent, pos: $pos.before() };
  let found: { node: ProseMirrorNode; pos: number } | null = null;
  doc.nodesBetween(pos, doc.content.size, (node, at) => {
    if (found !== null) return false;
    if (!node.isTextblock) return true;
    if (at >= pos) found = { node, pos: at };
    return false;
  });
  return found;
}

function joinedParagraphIds(
  doc: ProseMirrorNode,
  selection: Selection,
  mapping: Mapping,
  counts: ReadonlyMap<string, number>,
  opened: readonly ProseMirrorNode[],
  cut: ReadonlySet<string> | null
): Map<number, string | null> {
  const restamp = new Map<number, string | null>();
  const { $from, $to } = selection;
  const paragraph = $from.parent;
  const own = blockIdOf(paragraph);
  if (!(selection instanceof TextSelection) || $to.parent !== paragraph || own === null) {
    return restamp;
  }
  const before = textblockFrom(doc, mapping.map($from.pos, -1));
  if (before === null) return restamp;
  const after = textblockFrom(doc, mapping.map($to.pos, 1));
  const $before = doc.resolve(before.pos + 1);
  const textAfter = $to.parentOffset < paragraph.content.size;
  if ($from.parentOffset === 0 && textAfter && after !== null && after.pos !== before.pos) {
    if (blockIdOf(before.node) !== own) return restamp;
    const $after = doc.resolve(after.pos + 1);
    restamp.set(after.pos, own);
    restamp.set(before.pos, cut === null || opened[0] === undefined ? null : blockIdOf(opened[0]));
    for (let up = 1; up < Math.min($from.depth, $before.depth, $after.depth); up += 1) {
      const around = $from.node($from.depth - up);
      const id = blockIdOf(around);
      const split = $before.before($before.depth - up);
      const kept = $after.before($after.depth - up);
      if (
        id === null ||
        split === kept ||
        blockIdOf($before.node($before.depth - up)) !== id ||
        $after.node($after.depth - up).type !== around.type ||
        $from.start($from.depth - up) !== $from.pos - up
      ) {
        break;
      }
      const slice = opened[up];
      restamp.set(kept, id);
      restamp.set(split, cut === null || slice?.type !== around.type ? null : blockIdOf(slice));
    }
    return restamp;
  }
  if (
    cut === null ||
    !cut.has(own) ||
    blockIdOf(before.node) === own ||
    counts.has(own) ||
    $before.depth !== $from.depth
  ) {
    return restamp;
  }
  restamp.set(before.pos, own);
  for (let up = 1; up < $from.depth; up += 1) {
    const around = $from.node($from.depth - up);
    const id = blockIdOf(around);
    if (id === null || counts.has(id) || $before.node($before.depth - up).type !== around.type)
      break;
    restamp.set($before.before($before.depth - up), id);
  }
  return restamp;
}

function openedNodes(content: Fragment, openStart: number): ProseMirrorNode[] {
  const nodes: ProseMirrorNode[] = [];
  let node = content.firstChild;
  for (let depth = 1; depth <= openStart && node !== null; depth += 1) {
    nodes.unshift(node);
    node = node.firstChild;
  }
  return nodes;
}

/** One block-id plugin's reading of the pastes and drops it sees, which its props and its
 *  `appendTransaction` hand on. */
export interface BlockIdTransfers {
  /**
   * `slice`, a paste's or a drop's as prosemirror-view parsed it, decided by `withPastedIds` with
   * `keeps` where prosemirror-view parsed it from clipboard HTML, the open ancestors that the
   * clipboard's `data-pm-slice` names included: unchanged where it parsed plain text (`plain`),
   * whose ids the plugin decides once the text is in, or where the slice is the drag of this view's
   * own drop. A paste's slice is noted for `joinedIds` by the nodes it opens on its first side.
   */
  transformPasted(
    slice: Slice,
    view: EditorView,
    plain: boolean,
    keeps: (id: string) => boolean
  ): Slice;
  /**
   * The ids the paste `arrival` gives, by position in `doc`, the document after it, to the
   * paragraph of the document it joined (`selection`, mapped through `mapping`) and the blocks
   * around it, null for a new id: that paragraph keeps its own id with its own text, its text
   * before the caret keeping it as a split does, and its text after the caret where none of it
   * stands before the caret, wherever that lands; the pasted text it joins takes a new id, or the
   * id its cut's move keeps.
   */
  joinedIds(
    doc: ProseMirrorNode,
    selection: Selection,
    mapping: Mapping,
    counts: ReadonlyMap<string, number>,
    arrival: Arrival
  ): ReadonlyMap<number, string | null>;
}

/** The reading of the pastes and drops one block-id plugin sees. */
export function createBlockIdTransfers(): BlockIdTransfers {
  let opened: { arrival: Arrival; nodes: readonly ProseMirrorNode[] } | null = null;
  return {
    transformPasted(slice, view, plain, keeps) {
      const arrival = arrivingIn(view);
      let decided = slice;
      if (!plain && !(arrival?.kind === "drop" && arrival.local)) {
        const content = withPastedIds(slice.content, keeps);
        if (content !== slice.content) decided = new Slice(content, slice.openStart, slice.openEnd);
      }
      if (arrival?.kind === "paste") {
        opened = { arrival, nodes: openedNodes(decided.content, decided.openStart) };
      }
      return decided;
    },
    joinedIds(doc, selection, mapping, counts, arrival) {
      return joinedParagraphIds(
        doc,
        selection,
        mapping,
        counts,
        opened?.arrival === arrival ? opened.nodes : [],
        arrival.cut === null ? null : new Set(identifiedIds(arrival.cut.copy))
      );
    },
  };
}
