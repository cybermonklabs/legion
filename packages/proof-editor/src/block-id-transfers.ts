import {
  type Attrs,
  Fragment,
  type Node as ProseMirrorNode,
  Slice,
} from "@milkdown/kit/prose/model";
import { type Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { Mapping, ReplaceAroundStep, ReplaceStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { BLOCK_ID_ATTR, blockIdOf, holdsStrayBlockId } from "./editor/schema/block-ids";
import {
  type Arrival,
  arrivingIn,
  cuttingIn,
  type OpenCut,
  removedHolders,
  transferOf,
} from "./transfers";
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
    const lost = holdsStrayBlockId(node) || (id !== null && !keeps(node, id));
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

function deletesSource(doc: ProseMirrorNode, mapping: Mapping): (node: ProseMirrorNode) => boolean {
  const at = new Map<Attrs, number | null>();
  doc.descendants((node, pos) => {
    if (blockIdOf(node) === null) return;
    at.set(node.attrs, at.has(node.attrs) ? null : pos);
  });
  return (node) => {
    const pos = at.get(node.attrs);
    return pos !== undefined && pos !== null && mapping.mapResult(pos, 1).deleted;
  };
}

const clipboardCopies = new WeakMap<Fragment, Fragment>();

interface RecordedCut {
  readonly moved: ReadonlyMap<string, readonly boolean[]>;
  readonly emptied: ReadonlySet<string>;
}

const recordedCuts = new WeakMap<OpenCut, RecordedCut>();

/**
 * Records what the cut `cut`, which `tr` makes, does to block ids, read against `tr` itself. Of the
 * blocks its clipboard carries, a block whose source `tr` deletes may keep its id at the cut's
 * paste, where fewer blocks hold that id after the cut than before it (`removedHolders`), since a
 * cut can delete a block's start and open a block of the same id and text in its place; every other
 * block of the clipboard may not, whatever id it carries, as a clipboard serialized with no cut
 * event carries them all. The record keeps, for each id the cut moved, whether each block of the
 * clipboard that carries it, in document order, may keep it. The source of a copied block is the
 * one block of the document the cut reads that holds the same attrs object: slicing, cutting and
 * copying a node keep that object, so this holds for every kind of copy, a text selection's with
 * its parents and a node or a cell selection's without them, where counting holders in order would
 * not; a copied block whose attrs object no block or more than one block holds, as the two halves
 * of a split do until the later one takes a new id, has no source the cut deletes. The cut empties
 * each textblock of the spans it changed that it leaves in place with no content, into which a
 * paste of the cut can join (`joinedIds`). `before` and `after` read the spans `tr` changed.
 */
export function recordCut(
  tr: Transaction,
  cut: OpenCut,
  before: ChangedNodes,
  after: ChangedNodes
): void {
  const deleted = deletesSource(tr.before, tr.mapping);
  const carried = new Map<string, boolean[]>();
  withKeptIds(clipboardCopies.get(cut.copy) ?? cut.copy, (node, id) => {
    const keeps = deleted(node);
    const holders = carried.get(id);
    if (holders === undefined) carried.set(id, [keeps]);
    else holders.push(keeps);
    return keeps;
  });
  const kept = new Set<string>();
  for (const [id, holders] of carried) if (holders.includes(true)) kept.add(id);
  const moved = new Map<string, readonly boolean[]>();
  for (const id of removedHolders(kept, holdersIn(before, kept), holdersIn(after, kept))) {
    moved.set(id, carried.get(id) ?? []);
  }
  const emptied = new Set<string>();
  before((node, pos) => {
    const id = node.isTextblock ? blockIdOf(node) : null;
    if (id === null) return;
    const { pos: at, deleted: gone } = tr.mapping.mapResult(pos, 1);
    if (!gone && tr.doc.nodeAt(at)?.content.size === 0) emptied.add(id);
  });
  recordedCuts.set(cut, { moved, emptied });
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
 * clipboard names, the cut moved the id and the block of the clipboard it comes from may keep it
 * (`recordCut`), and no block of the document holds it, drawn (`counts`) or not yet drawn. Every
 * other block loses its id, and the block-id plugin gives it a new one; where two arriving blocks
 * keep one id, the plugin's rule for a held id leaves it on the first.
 */
export function pastedIdKeeps(
  view: EditorView,
  counts: () => ReadonlyMap<string, number>
): (id: string) => boolean {
  const arrival = arrivingIn(view);
  const moved = arrival?.cut ? recordedCuts.get(arrival.cut)?.moved : undefined;
  if (moved === undefined) return () => false;
  const seen = new Map<string, number>();
  let held: ReadonlyMap<string, number> | undefined;
  let undrawn: ReadonlySet<string> | undefined;
  return (id) => {
    const holder = seen.get(id) ?? 0;
    seen.set(id, holder + 1);
    if (moved.get(id)?.[holder] !== true) return false;
    held ??= counts();
    undrawn ??= undrawnBlockIds(view);
    return (held.get(id) ?? 0) === 0 && !undrawn.has(id);
  };
}

/**
 * `nodes`, which a paste or a drop parsed from clipboard HTML, without the block id of each node
 * that is not a block (`holdsStrayBlockId`), and without each block id that `keeps`
 * (`pastedIdKeeps`), asked of the blocks in document order, refuses. Every node is read, and the
 * children of a node whatever content its type allows, as a cut's copy is read (`recordCut`).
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

function joinedPieces(
  pasted: Transaction,
  later: readonly Transaction[],
  opened: readonly ProseMirrorNode[],
  moving: boolean
): Map<number, string | null> {
  const decided = new Map<number, string | null>();
  const index = pasted.steps.findIndex(
    (step) => step instanceof ReplaceStep || step instanceof ReplaceAroundStep
  );
  if (index < 0) return decided;
  const step = pasted.steps[index] as ReplaceStep | ReplaceAroundStep;
  const before = pasted.docs[index];
  const after = index + 1 < pasted.docs.length ? pasted.docs[index + 1] : pasted.doc;
  const toDoc = pasted.mapping.slice(index + 1);
  for (const tr of later) toDoc.appendMapping(tr.mapping);
  const decide = (pos: number, id: string | null): void => {
    const { pos: at, deleted } = toDoc.mapResult(pos, 1);
    if (!deleted) decided.set(at, id);
  };
  const end = step instanceof ReplaceAroundStep ? step.gapFrom : step.to;
  const $from = before.resolve(step.from);
  const $to = before.resolve(end);
  const $left = after.resolve(step.from);
  const $right = after.resolve(step.getMap().map(end, 1));
  if (!$to.parent.isTextblock || !$right.parent.isTextblock) return decided;
  const joinedLeft = $from.parent.isTextblock && $left.parent.isTextblock;
  if (joinedLeft && $left.before() === $right.before()) return decided;
  if (!joinedLeft || $from.before() !== $to.before()) {
    const right = blockIdOf($to.parent);
    const suffix = $to.parentOffset < $to.parent.content.size;
    if (right !== null && suffix) decide($right.before(), right);
    return decided;
  }
  for (let up = 0; up < Math.min($from.depth, $left.depth, $right.depth); up += 1) {
    const depth = $from.depth - up;
    const around = $from.node(depth);
    const id = blockIdOf(around);
    const split = $left.before($left.depth - up);
    const kept = $right.before($right.depth - up);
    if (
      id === null ||
      split === kept ||
      blockIdOf($left.node($left.depth - up)) !== id ||
      (up > 0 && $right.node($right.depth - up).type !== around.type) ||
      $from.start(depth) !== $from.pos - up
    ) {
      break;
    }
    const slice = opened[up];
    const own =
      moving && slice !== undefined && (up === 0 || slice.type === around.type)
        ? blockIdOf(slice)
        : null;
    if ($to.end(depth) === $to.pos + up && own === null) break;
    decide(kept, id);
    decide(split, own);
  }
  return decided;
}

function emptiedIds(
  doc: ProseMirrorNode,
  selection: Selection,
  mapping: Mapping,
  counts: ReadonlyMap<string, number>,
  cut: RecordedCut | null
): Map<number, string | null> {
  const restamp = new Map<number, string | null>();
  const { $from, $to } = selection;
  const paragraph = $from.parent;
  const own = blockIdOf(paragraph);
  if (
    cut === null ||
    !(selection instanceof TextSelection) ||
    $to.parent !== paragraph ||
    own === null ||
    paragraph.content.size > 0 ||
    !cut.emptied.has(own) ||
    counts.has(own)
  ) {
    return restamp;
  }
  const before = textblockFrom(doc, mapping.map($from.pos, -1));
  if (before === null) return restamp;
  const $before = doc.resolve(before.pos + 1);
  if ($before.depth !== $from.depth) return restamp;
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

/** One block-id plugin's reading of the copies, pastes and drops it sees, which its props and its
 *  `appendTransaction` hand on. */
export interface BlockIdTransfers {
  /**
   * `slice`, a copy `view` serializes, with the block id of each copied block whose source the cut
   * deletes, and with no other block id, where `view` is handling a cut (`cuttingIn`): the cut
   * prosemirror-view then dispatches deletes the selection on the same state. Every other copy is
   * `slice` itself. The cut's record reads what the clipboard carries (`recordCut`).
   */
  transformCopied(slice: Slice, view: EditorView): Slice;
  /**
   * `slice`, a paste's or a drop's as prosemirror-view parsed it, decided by `withPastedIds` with
   * `keeps` where prosemirror-view parsed it from clipboard HTML, the open ancestors that the
   * clipboard's `data-pm-slice` names included. Where it parsed plain text (`plain`) the slice is
   * unchanged, and the plugin decides its ids once the text is in. The drag of this view's own drop
   * keeps every block's id and loses each id a node that is no block carries. A paste's slice is
   * noted for `joinedIds` by the nodes it opens on its first side.
   */
  transformPasted(
    slice: Slice,
    view: EditorView,
    plain: boolean,
    keeps: (id: string) => boolean
  ): Slice;
  /**
   * The ids the paste `arrival` gives, by position in `doc`, the document after `transactions`, to
   * the blocks its first replace step joins with the content it inserts, null for a new id. The
   * step's left piece keeps the attrs of the block it starts in, and its right piece takes the
   * pasted content's. A textblock the step's end falls in keeps its id with its text after that end,
   * wherever that lands, unless the left piece holds some of its text before the start; the pasted
   * text that the left piece then holds takes a new id, or the id its cut's move keeps, and so does
   * each block around it that the step joined, from the block's start. Where the textblock held no
   * text after the end, the left piece takes the id its cut's move keeps, where there is one, and
   * the right piece the textblock's. Where the step joins nothing and the paste's cut emptied the
   * paragraph of the selection (`selection`, `recordCut`), which the paste then replaced, the pasted
   * text in its place takes its id, and each block around that text the id of the block of its type
   * around the paragraph, while no block holds that id (`counts`).
   */
  joinedIds(
    doc: ProseMirrorNode,
    transactions: readonly Transaction[],
    selection: Selection,
    counts: ReadonlyMap<string, number>,
    arrival: Arrival
  ): ReadonlyMap<number, string | null>;
}

/** The reading of the copies, pastes and drops one block-id plugin sees. */
export function createBlockIdTransfers(): BlockIdTransfers {
  let opened: { arrival: Arrival; nodes: readonly ProseMirrorNode[] } | null = null;
  return {
    transformCopied(slice, view) {
      if (!cuttingIn(view)) return slice;
      const cut = view.state.tr.deleteSelection();
      const content = withKeptIds(slice.content, deletesSource(cut.before, cut.mapping));
      if (content === slice.content) return slice;
      clipboardCopies.set(slice.content, content);
      return new Slice(content, slice.openStart, slice.openEnd);
    },
    transformPasted(slice, view, plain, keeps) {
      const arrival = arrivingIn(view);
      let content = slice.content;
      if (arrival?.kind === "drop" && arrival.local) content = withKeptIds(content, () => true);
      else if (!plain) content = withPastedIds(content, keeps);
      const decided =
        content === slice.content ? slice : new Slice(content, slice.openStart, slice.openEnd);
      if (arrival?.kind === "paste") {
        opened = { arrival, nodes: openedNodes(decided.content, decided.openStart) };
      }
      return decided;
    },
    joinedIds(doc, transactions, selection, counts, arrival) {
      const index = transactions.findIndex((tr) => transferOf(tr) === arrival);
      if (index < 0) return new Map();
      const joined = joinedPieces(
        transactions[index],
        transactions.slice(index + 1),
        opened?.arrival === arrival ? opened.nodes : [],
        arrival.cut !== null
      );
      if (joined.size > 0) return joined;
      const mapping = new Mapping();
      for (const tr of transactions) mapping.appendMapping(tr.mapping);
      const cut = arrival.cut === null ? null : (recordedCuts.get(arrival.cut) ?? null);
      return emptiedIds(doc, selection, mapping, counts, cut);
    },
  };
}
