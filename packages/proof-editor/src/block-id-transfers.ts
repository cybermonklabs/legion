import {
  type Attrs,
  Fragment,
  type Node as ProseMirrorNode,
  Slice,
} from "@milkdown/kit/prose/model";
import { type Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import type { Mapping } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { BLOCK_ID_ATTR, blockIdOf, isIdentifiedBlock } from "./editor/schema/block-ids";
import { type Arrival, arrivingIn, type OpenCut, removedHolders } from "./transfers";
import { undrawnBlockIds } from "./undrawn-blocks";

/** Calls `f` once for each node inside the spans an edit changed, on one side of the edit, as the
 *  block-id plugin reads and counts them. */
export type ChangedNodes = (f: (node: ProseMirrorNode, pos: number) => void) => void;

function holdersIn(
  nodes: ChangedNodes,
  wanted: Pick<ReadonlySet<string>, "has">
): Map<string, number> {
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
    const lost = id !== null && !(isIdentifiedBlock(node) && keeps(node, id));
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
  withKeptIds(fragment, (_node, id) => {
    ids.push(id);
    return true;
  });
  return ids;
}

/**
 * `copy`, what a cut copied, with the block id of each copied block whose source the cut deletes
 * (`mapping`) and with no other block id. The source of a copied block is the one block of `doc`,
 * the document the cut reads, that holds the same attrs object: slicing, cutting and copying a node
 * keep that object, so this holds for every kind of copy, a text selection's with its parents and
 * a node or a cell selection's without them, where counting holders in order would not. A copied
 * block whose attrs object no block or more than one block of `doc` holds, as the two halves of a
 * split do until the later one takes a new id, keeps no id.
 */
export function markedCopy(copy: Fragment, doc: ProseMirrorNode, mapping: Mapping): Fragment {
  const at = new Map<Attrs, number | null>();
  doc.descendants((node, pos) => {
    if (!isIdentifiedBlock(node) || blockIdOf(node) === null) return;
    at.set(node.attrs, at.has(node.attrs) ? null : pos);
  });
  return withKeptIds(copy, (node) => {
    const pos = at.get(node.attrs);
    return pos !== undefined && pos !== null && mapping.mapResult(pos, 1).deleted;
  });
}

interface RecordedCut {
  readonly moved: ReadonlySet<string>;
  readonly emptied: ReadonlySet<string>;
}

const recordedCuts = new WeakMap<OpenCut, RecordedCut>();

/**
 * Records what the cut `cut`, which `tr` makes, does to block ids. It moves each id that its copy
 * keeps once marked against `tr` (`markedCopy`) and that fewer blocks hold after the cut than
 * before it (`removedHolders`), since a cut can delete a block's start and open a block of the
 * same id and text in its place. It empties each textblock of the spans it changed that it leaves
 * in place with no content, into which a paste of the cut can join (`joinedIds`). `before` and
 * `after` read the spans `tr` changed.
 */
export function recordCut(
  tr: Transaction,
  cut: OpenCut,
  before: ChangedNodes,
  after: ChangedNodes
): void {
  const kept = new Set(identifiedIds(markedCopy(cut.copy, tr.before, tr.mapping)));
  const emptied = new Set<string>();
  before((node, pos) => {
    const id = node.isTextblock && isIdentifiedBlock(node) ? blockIdOf(node) : null;
    if (id === null) return;
    const { pos: at, deleted } = tr.mapping.mapResult(pos, 1);
    if (!deleted && tr.doc.nodeAt(at)?.content.size === 0) emptied.add(id);
  });
  recordedCuts.set(cut, {
    moved: removedHolders(kept, holdersIn(before, kept), holdersIn(after, kept)),
    emptied,
  });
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
 * Asks, of each block id that a paste or a drop parsed from clipboard HTML carries, whether its
 * block keeps it: only where the arrival is the move of the open cut its clipboard names, that cut
 * moved the id (`recordCut`), and no block of the document holds it, drawn (`counts`) or not yet
 * drawn. Every other block loses its id, and the block-id plugin gives it a new one; where two
 * arriving blocks keep one id, the plugin's rule for a held id leaves it on the first.
 */
export function pastedIdKeeps(
  view: EditorView,
  counts: () => ReadonlyMap<string, number>
): (id: string) => boolean {
  const arrival = arrivingIn(view);
  const moved = arrival?.cut ? recordedCuts.get(arrival.cut)?.moved : undefined;
  if (moved === undefined) return () => false;
  let held: ReadonlyMap<string, number> | undefined;
  let undrawn: ReadonlySet<string> | undefined;
  return (id) => {
    if (!moved.has(id)) return false;
    held ??= counts();
    undrawn ??= undrawnBlockIds(view);
    return (held.get(id) ?? 0) === 0 && !undrawn.has(id);
  };
}

/**
 * `nodes`, which a paste or a drop parsed from clipboard HTML, without the block id of each node
 * that is not a block, and without each block id that `keeps` (`pastedIdKeeps`), asked of the
 * blocks in document order, refuses. Every node is read, and the children of a node whatever
 * content its type allows, as a cut's copy is marked (`markedCopy`).
 */
export function withPastedIds(nodes: Fragment, keeps: (id: string) => boolean): Fragment {
  return withKeptIds(nodes, (_node, id) => keeps(id));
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
  cut: RecordedCut | null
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
    !cut.emptied.has(own) ||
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
   * id its cut's move keeps. Where the paste's cut emptied that paragraph (`recordCut`) and the
   * paste replaced it, the pasted text in its place takes its id, and each block around that text
   * the id of the block of its type around the paragraph, while no block holds that id.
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
        arrival.cut === null ? null : (recordedCuts.get(arrival.cut) ?? null)
      );
    },
  };
}
