import {
  Fragment,
  type Node as ProseMirrorNode,
  type ResolvedPos,
  Slice,
} from "@milkdown/kit/prose/model";
import type { Transaction } from "@milkdown/kit/prose/state";
import { ReplaceAroundStep, ReplaceStep, type Step } from "@milkdown/kit/prose/transform";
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

function withKeptIds(fragment: Fragment, keeps: (id: string) => boolean): Fragment {
  let changed = false;
  const nodes: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    const id = blockIdOf(node);
    const lost = holdsStrayBlockId(node) || (id !== null && !keeps(id));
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

function idsNoBlockHolds(copy: Fragment, doc: ProseMirrorNode): Set<string> {
  const ids = new Set<string>();
  copy.descendants((node) => {
    const id = blockIdOf(node);
    if (id !== null) ids.add(id);
  });
  if (ids.size === 0) return ids;
  doc.descendants((node) => {
    const id = blockIdOf(node);
    if (id !== null) ids.delete(id);
  });
  return ids;
}

interface RecordedCut {
  readonly moved: ReadonlySet<string>;
  readonly emptied: ReadonlySet<string>;
}

const recordedCuts = new WeakMap<OpenCut, RecordedCut>();

export function recordCut(tr: Transaction, cut: OpenCut, before: ChangedNodes): void {
  const moved = idsNoBlockHolds(cut.copy, tr.doc);
  const emptied = new Set<string>();
  before((node, pos) => {
    const id = node.isTextblock ? blockIdOf(node) : null;
    if (id === null) return;
    const { pos: at, deleted: gone } = tr.mapping.mapResult(pos, 1);
    if (!gone && tr.doc.nodeAt(at)?.content.size === 0) emptied.add(id);
  });
  recordedCuts.set(cut, { moved, emptied });
}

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

export function withPastedIds(nodes: Fragment, keeps: (id: string) => boolean): Fragment {
  return withKeptIds(nodes, keeps);
}

export function withoutStrayBlockIds(nodes: Fragment): Fragment {
  return withKeptIds(nodes, () => true);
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

interface PasteStep {
  readonly step: ReplaceStep | ReplaceAroundStep;
  readonly end: number;
  readonly before: ProseMirrorNode;
  readonly after: ProseMirrorNode;
  readonly later: readonly { readonly step: Step; readonly doc: ProseMirrorNode }[];
}

function pasteStep(transactions: readonly Transaction[], index: number): PasteStep | null {
  const pasted = transactions[index];
  const at = pasted.steps.findIndex(
    (step) => step instanceof ReplaceStep || step instanceof ReplaceAroundStep
  );
  if (at < 0) return null;
  const step = pasted.steps[at] as ReplaceStep | ReplaceAroundStep;
  const later: { step: Step; doc: ProseMirrorNode }[] = [];
  for (const tr of transactions.slice(index)) {
    tr.steps.forEach((next, i) => {
      if (tr !== pasted || i > at) later.push({ step: next, doc: tr.docs[i] });
    });
  }
  return {
    step,
    end: step instanceof ReplaceAroundStep ? step.gapFrom : step.to,
    before: pasted.docs[at],
    after: at + 1 < pasted.docs.length ? pasted.docs[at + 1] : pasted.doc,
    later,
  };
}

function rewritesMarkupAt(step: Step, doc: ProseMirrorNode, pos: number): boolean {
  if (!(step instanceof ReplaceAroundStep) || step.from !== pos || step.insert !== 1) return false;
  const { content, openStart, openEnd } = step.slice;
  return (
    doc.nodeAt(pos)?.nodeSize === step.to - pos &&
    step.gapFrom === pos + 1 &&
    step.gapTo === step.to - 1 &&
    openStart === 0 &&
    openEnd === 0 &&
    content.childCount === 1 &&
    content.child(0).content.size === 0
  );
}

function followed(paste: PasteStep, pos: number): number | null {
  let at = pos;
  for (const { step, doc } of paste.later) {
    if (rewritesMarkupAt(step, doc, at)) continue;
    const mapped = step.getMap().mapResult(at, 1);
    if (mapped.deleted) return null;
    at = mapped.pos;
  }
  return at;
}

function joinedPieces(
  paste: PasteStep,
  opened: readonly ProseMirrorNode[],
  moving: boolean
): Map<number, string | null> {
  const decided = new Map<number, string | null>();
  const { step, end, before, after } = paste;
  const decide = (pos: number, id: string | null): void => {
    const at = followed(paste, pos);
    if (at !== null) decided.set(at, id);
  };
  const ownAt = (up: number, around: ProseMirrorNode): string | null => {
    const slice = opened[up];
    return moving && slice !== undefined && (up === 0 || slice.type === around.type)
      ? blockIdOf(slice)
      : null;
  };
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
    if (!joinedLeft) return decided;
    const shared = $from.sharedDepth(end);
    for (let up = 0; $from.depth - up > shared && up < $left.depth; up += 1) {
      const depth = $from.depth - up;
      const around = $from.node(depth);
      const id = blockIdOf(around);
      const own = ownAt(up, around);
      if (
        id === null ||
        own === null ||
        blockIdOf($left.node($left.depth - up)) !== id ||
        $from.start(depth) !== $from.pos - up
      ) {
        break;
      }
      decide($left.before($left.depth - up), own);
    }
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
    const own = ownAt(up, around);
    if ($to.end(depth) === $to.pos + up && own === null) break;
    decide(kept, id);
    decide(split, own);
  }
  return decided;
}

function emptyTextblockReplaced(
  doc: ProseMirrorNode,
  from: number,
  to: number
): ResolvedPos | null {
  const $from = doc.resolve(from);
  if ($from.parent.isTextblock) {
    return from === to && $from.parent.content.size === 0 ? $from : null;
  }
  let node = $from.nodeAfter;
  if (node === null || from + node.nodeSize > to) return null;
  let pos = from;
  while (!node.isTextblock) {
    if (node.childCount !== 1) return null;
    node = node.child(0);
    pos += 1;
  }
  return node.content.size === 0 ? doc.resolve(pos + 1) : null;
}

function emptiedIds(
  doc: ProseMirrorNode,
  paste: PasteStep,
  counts: ReadonlyMap<string, number>,
  cut: RecordedCut | null
): Map<number, string | null> {
  const restamp = new Map<number, string | null>();
  if (cut === null) return restamp;
  const $from = emptyTextblockReplaced(paste.before, paste.step.from, paste.end);
  const own = $from === null ? null : blockIdOf($from.parent);
  if ($from === null || own === null || !cut.emptied.has(own) || counts.has(own)) return restamp;
  const start = paste.later.reduce((pos, { step }) => step.getMap().map(pos, -1), paste.step.from);
  const before = textblockFrom(doc, start);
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

export interface BlockIdTransfers {
  transformCopied(slice: Slice, view: EditorView): Slice;
  transformPasted(
    slice: Slice,
    view: EditorView,
    plain: boolean,
    keeps: (id: string) => boolean
  ): Slice;
  joinedIds(
    doc: ProseMirrorNode,
    transactions: readonly Transaction[],
    counts: ReadonlyMap<string, number>,
    arrival: Arrival
  ): ReadonlyMap<number, string | null>;
}

export function createBlockIdTransfers(): BlockIdTransfers {
  let opened: { arrival: Arrival; nodes: readonly ProseMirrorNode[] } | null = null;
  return {
    transformCopied(slice, view) {
      if (!cuttingIn(view)) return slice;
      const cut = view.state.tr.deleteSelection();
      const moved = idsNoBlockHolds(slice.content, cut.doc);
      const content = withKeptIds(slice.content, (id) => moved.has(id));
      return content === slice.content ? slice : new Slice(content, slice.openStart, slice.openEnd);
    },
    transformPasted(slice, view, plain, keeps) {
      const arrival = arrivingIn(view);
      let content = slice.content;
      if (arrival?.kind === "drop" && arrival.local) content = withoutStrayBlockIds(content);
      else if (!plain) content = withPastedIds(content, keeps);
      const decided =
        content === slice.content ? slice : new Slice(content, slice.openStart, slice.openEnd);
      if (arrival?.kind === "paste") {
        opened = { arrival, nodes: openedNodes(decided.content, decided.openStart) };
      }
      return decided;
    },
    joinedIds(doc, transactions, counts, arrival) {
      const index = transactions.findIndex((tr) => transferOf(tr) === arrival);
      const paste = index < 0 ? null : pasteStep(transactions, index);
      if (paste === null) return new Map();
      const joined = joinedPieces(
        paste,
        opened?.arrival === arrival ? opened.nodes : [],
        arrival.cut !== null
      );
      if (joined.size > 0) return joined;
      const cut = arrival.cut === null ? null : (recordedCuts.get(arrival.cut) ?? null);
      return emptiedIds(doc, paste, counts, cut);
    },
  };
}
