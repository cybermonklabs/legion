/**
 * Collaboration-aware ProseMirror plugin that stamps `blockId` onto blocks created by local edits,
 * by the one rule for a duplicated id that the head of `./block-ids.ts` states. The plugin half
 * lives apart from the schema half (`./block-ids.ts`) so that the display entry, which imports the
 * schema half, loads no `y-prosemirror`.
 *
 * How a paste, a drop or a cut came is the classifier's answer (`../../transfers.ts`), which each
 * of their transactions carries: the plugin reads it, and infers none of it from the state.
 *
 * While the progressive build runs, the blocks it has not drawn yet stand in the Yjs document
 * and not in the editor, so the plugin reads their ids too (`undrawnOf`, `../../undrawn-blocks`,
 * which the build publishes): an id one of those blocks holds is held outside the edit, and
 * every copy of it the edit made takes a new id, which is how a browser repairs the repeats of
 * its own edits before it sends them.
 */
import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import {
  AttrStep,
  Mapping,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { decideClipboardBlockIds } from "../../clipboard-html";
import { fragmentDiff } from "../../fragment-diff";
import { isTheDocumentsOwn } from "../../progressive-build";
import {
  type Arrival,
  arrivingIn,
  type OpenCut,
  removedHolders,
  transferOf,
} from "../../transfers";
import { type UndrawnNode, undrawnOf } from "../../undrawn-blocks";
import {
  BLOCK_ID_ATTR,
  blockIdOf,
  blockIdSchemas,
  isIdentifiedBlock,
  mintBlockId,
} from "./block-ids";

export const blockIdsPluginKey = new PluginKey<BlockIdCounts>("proof-block-ids");

export type BlockIdVisitCounter = (read: number) => void;

let visitCounter: BlockIdVisitCounter | null = null;

/**
 * Observes what each stamping pass reads, including the passes that stamp nothing and so
 * append no transaction to carry the count. Tests measure the plugin's cost with it; it
 * follows `setBlockIdGenerator`, `./block-ids.ts`'s existing test seam.
 */
export function setBlockIdVisitCounter(next: BlockIdVisitCounter | null): void {
  visitCounter = next;
}

/** How many nodes a pass has visited so far; shared by every walk of one pass. */
interface VisitCount {
  read: number;
}

/** A span of one document, in that document's own positions, as `nodesBetween` takes it. */
interface Span {
  from: number;
  to: number;
}

interface ChangedSpans {
  before: Span[];
  after: Span[];
}

function mergeSpans(spans: Span[], size: number): Span[] {
  const clamp = (pos: number): number => Math.min(Math.max(pos, 0), size);
  const sorted = spans
    .map(({ from, to }) => ({ from: clamp(Math.min(from, to)), to: clamp(Math.max(from, to)) }))
    .sort((a, b) => a.from - b.from);
  const merged: Span[] = [];
  for (const span of sorted) {
    const last = merged[merged.length - 1];
    if (last !== undefined && span.from <= last.to) last.to = Math.max(last.to, span.to);
    else merged.push({ ...span });
  }
  return merged;
}

function forEachInSpans(
  doc: ProseMirrorNode,
  spans: readonly Span[],
  visits: VisitCount,
  f: (node: ProseMirrorNode, pos: number) => void
): void {
  const seen = new Set<number>();
  for (const { from, to } of spans) {
    doc.nodesBetween(from, to, (node, pos) => {
      visits.read += 1;
      if (seen.has(pos)) return;
      seen.add(pos);
      f(node, pos);
    });
  }
}

/**
 * Where two documents differ, for a batch y-prosemirror applied: it writes a remote change as
 * one replace whose step map is of no finer grain than the region it covers, so the documents'
 * own content diff names the spans instead.
 */
export function diffSpans(before: ProseMirrorNode, after: ProseMirrorNode): ChangedSpans {
  const diff = fragmentDiff(before.content, after.content);
  if (diff === null) return { before: [], after: [] };
  return {
    before: [{ from: diff.start, to: diff.endA }],
    after: [{ from: diff.start, to: diff.endB }],
  };
}

function changedSpans(
  before: ProseMirrorNode,
  after: ProseMirrorNode,
  transactions: readonly Transaction[]
): ChangedSpans {
  if (transactions.some(isTheDocumentsOwn)) return diffSpans(before, after);
  const steps: Step[] = [];
  for (const tr of transactions) steps.push(...tr.steps);
  const mapping = new Mapping(steps.map((step) => step.getMap()));
  // `Mapping.invert` inverts every map the mapping holds, the bounds of a slice included, so
  // slicing before inverting would return the whole batch's inverse however few steps it names.
  // The inverses are built once instead, in application order for a walk back from any step:
  // `inverted` is `inv_last … inv_0`, and its last `index` maps are `inv_{index-1} … inv_0`.
  // Neither mapping carries mirrored maps, so `map` honours the bounds of a slice of either.
  const inverted = new Mapping(mapping.maps.map((map) => map.invert()).reverse());
  const oldSpans: Span[] = [];
  const newSpans: Span[] = [];
  steps.forEach((step, index) => {
    const back = inverted.slice(steps.length - index, steps.length);
    const forward = mapping.slice(index + 1);
    let moved = false;
    mapping.maps[index].forEach((oldStart, oldEnd, newStart, newEnd) => {
      moved = true;
      oldSpans.push({ from: back.map(oldStart, -1), to: back.map(oldEnd, 1) });
      newSpans.push({ from: forward.map(newStart, -1), to: forward.map(newEnd, 1) });
    });
    // An `AttrStep` moves nothing, so its map reports no span: the node it changes is the
    // span. A `DocAttrStep` changes the root, which carries no block id, and needs none.
    if (!moved && step instanceof AttrStep) {
      oldSpans.push({ from: back.map(step.pos, -1), to: back.map(step.pos + 1, 1) });
      newSpans.push({ from: forward.map(step.pos, -1), to: forward.map(step.pos + 1, 1) });
    }
  });
  return {
    before: mergeSpans(oldSpans, before.content.size),
    after: mergeSpans(newSpans, after.content.size),
  };
}

/**
 * How many blocks of the document carry each id, with what the plugin has read to keep it.
 *
 * `counts` is mutated from one value into the next rather than copied: a copy of every id of
 * the document on every transaction would cost what this plugin's walk no longer does. The
 * value that gave its map away is `spent`, and a second transaction applied from the same
 * state - a branch the editor almost never takes - rebuilds the counts rather than read a map
 * another document now describes.
 *
 * `undrawn` holds the ids of the blocks the progressive build has not drawn yet, read once for
 * the first edit that writes an id and kept until a remote transaction comes. A batch of the
 * build and another person's change both arrive as one (`isTheDocumentsOwn`), and they are the
 * only writes that move those blocks: a reader's own edit goes into the drawn run, which the build
 * writes to the Yjs document in the same dispatch, leaving the undrawn ones as they were.
 */
interface BlockIdCounts {
  counts: Map<string, number>;
  read: number;
  spent: boolean;
  undrawn: ReadonlySet<string> | null;
}

function adjustCount(counts: Map<string, number>, node: ProseMirrorNode, by: number): void {
  if (!isIdentifiedBlock(node)) return;
  const id = blockIdOf(node);
  if (id === null) return;
  const next = (counts.get(id) ?? 0) + by;
  if (next > 0) counts.set(id, next);
  else counts.delete(id);
}

function countEveryBlock(doc: ProseMirrorNode, visits: VisitCount): Map<string, number> {
  const counts = new Map<string, number>();
  doc.descendants((node) => {
    visits.read += 1;
    adjustCount(counts, node, 1);
  });
  return counts;
}

interface MissingBlock {
  pos: number;
  node: ProseMirrorNode;
}

const OUTSIDE = -1;

/**
 * Blocks of the changed spans with no id, and the copies the edit made of an id another block
 * holds: after an edit each id names one block, and a block the edit made takes a new id.
 *
 * Of the blocks sharing one id, the one `keeper` names keeps it. An id held outside the spans
 * is held by a block the edit did not touch, so every copy of it inside them gets a new one:
 * either `counts` shows it on more blocks than the spans hold, or `outside` says so, given how
 * many blocks of the spans hold it - a block the progressive build has not drawn yet, which the
 * counts of a document the build is still filling cannot show, or a paste's own rule
 * (`pasteRule`). Otherwise the id stays with its first block in document order, which is where
 * a split leaves it (the first half keeps the attrs both halves were copied from). A block
 * outside every span is never stamped: the edit did not put its id on two blocks.
 */
function blocksNeedingIds(
  doc: ProseMirrorNode,
  spans: readonly Span[],
  counts: ReadonlyMap<string, number>,
  keeper: (id: string) => number | undefined,
  outside: (id: string, here: number) => boolean,
  visits: VisitCount
): MissingBlock[] {
  const blocks: { pos: number; node: ProseMirrorNode; id: string | null }[] = [];
  const here = new Map<string, number>();
  forEachInSpans(doc, spans, visits, (node, pos) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    blocks.push({ pos, node, id });
    if (id !== null) here.set(id, (here.get(id) ?? 0) + 1);
  });
  const kept = new Map<string, number>();
  for (const { pos, id } of blocks) {
    if (id === null || kept.has(id)) continue;
    const heldOutside = outside(id, here.get(id) ?? 0);
    if ((counts.get(id) ?? 0) < 2 && !heldOutside) continue;
    if (heldOutside || (counts.get(id) ?? 0) > (here.get(id) ?? 0)) {
      kept.set(id, OUTSIDE);
      continue;
    }
    const held = keeper(id);
    const holderHere =
      held !== undefined && blocks.some((block) => block.id === id && block.pos === held);
    kept.set(id, holderHere ? held : pos);
  }
  return blocks
    .filter(({ pos, id }) => id === null || (kept.has(id) && kept.get(id) !== pos))
    .map(({ pos, node }) => ({ pos, node }));
}

/** The mapping of every step of `transactions`, in order. */
function mappingOf(transactions: readonly Transaction[]): Mapping {
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  return mapping;
}

/**
 * Where, in the document `transactions` produced, the block that held `id` in `before`
 * now starts: its old position mapped through every step, leaning past anything
 * inserted right at its start, so a copy inserted above it does not take its place. Only
 * the changed spans of `before` are read, and only when a duplicated id needs them: a block
 * outside them reaches the new document unchanged, where its copy is found instead.
 */
function holderAfter(
  before: ProseMirrorNode,
  spans: readonly Span[],
  transactions: readonly Transaction[],
  visits: VisitCount
): (id: string) => number | undefined {
  const mapping = mappingOf(transactions);
  let held: Map<string, number> | undefined;
  return (id) => {
    if (held === undefined) {
      const holders = new Map<string, number>();
      forEachInSpans(before, spans, visits, (node, pos) => {
        if (!isIdentifiedBlock(node)) return;
        const blockId = blockIdOf(node);
        if (blockId !== null && !holders.has(blockId)) holders.set(blockId, pos);
      });
      held = holders;
    }
    const pos = held.get(id);
    return pos === undefined ? undefined : mapping.map(pos, 1);
  };
}

/**
 * How many blocks with each id `transactions` wrote: each block their steps inserted - a paste, a
 * drop, a split, an insert of a copy - and each id an attribute step set, `setNodeMarkup`'s
 * among them, since its step carries the node with its new attributes. A step's own slice is
 * read and never the document, so typing, a delete and a move write no id and this costs them
 * nothing. The open nodes at the start of a step's slice join the blocks of the document there,
 * which keep their own attributes, so they write no block.
 */
function idsWritten(transactions: readonly Transaction[]): Map<string, number> {
  const written = new Map<string, number>();
  const inserted = (fragment: Fragment, openStart: number): void => {
    fragment.forEach((node, _offset, index) => {
      const joined = index === 0 && openStart > 0;
      const id = !joined && isIdentifiedBlock(node) ? blockIdOf(node) : null;
      if (id !== null) written.set(id, (written.get(id) ?? 0) + 1);
      inserted(node.content, joined ? openStart - 1 : 0);
    });
  };
  for (const tr of transactions) {
    for (const step of tr.steps) {
      if (step instanceof AttrStep) {
        const value = step.value;
        if (step.attr === BLOCK_ID_ATTR && typeof value === "string" && value !== "") {
          written.set(value, (written.get(value) ?? 0) + 1);
        }
      } else if (step instanceof ReplaceStep || step instanceof ReplaceAroundStep) {
        inserted(step.slice.content, step.slice.openStart);
      }
    }
  }
  return written;
}

/**
 * The ids of the blocks the progressive build of `view` has not drawn yet, or no id at all
 * where no build is running, which is every editor but one being built.
 *
 * Those blocks stand in the Yjs document and not in the editor (`undrawnOf`,
 * `../../undrawn-blocks`), so the counts of the document the editor holds do not show them,
 * and a copy of one of their ids would otherwise be left as the only holder the editor can see.
 * A state with no view - a headless parse - reads none of them.
 */
function undrawnIds(view: EditorView | null): Set<string> {
  const ids = new Set<string>();
  const reader = view === null ? undefined : undrawnOf(view);
  if (reader === undefined) return ids;
  const walk = (node: UndrawnNode): void => {
    const id = node.attrs?.[BLOCK_ID_ATTR];
    if (typeof id === "string" && id !== "") ids.add(id);
    for (const child of node.content ?? []) walk(child);
  };
  walk(reader());
  return ids;
}

/** How many blocks of `spans` of `doc` hold each id that `wanted` names. */
function holdersIn(
  doc: ProseMirrorNode,
  spans: readonly Span[],
  visits: VisitCount,
  wanted: ReadonlyMap<string, number>
): Map<string, number> {
  const held = new Map<string, number>();
  forEachInSpans(doc, spans, visits, (node) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    if (id !== null && wanted.has(id)) held.set(id, (held.get(id) ?? 0) + 1);
  });
  return held;
}

/**
 * The ids of the blocks a paste of plain text or a drop of this editor's own drag writes that
 * their own rule gives a new id, given how many blocks of the new document's changed spans hold
 * each (`here`), beside the count rule of `blocksNeedingIds`, which this decides before.
 * `before` counts the blocks of the old document's changed spans that hold each id written.
 *
 * - A paste of plain text keeps an id its Markdown writes unless a block of the document held
 *   it before the paste: one outside the paste, which the count rule reads, or one the paste
 *   removed, by the cut's rule (`removedHolders`, ../../transfers.ts): the old document's spans
 *   held the id on more blocks than the new one's hold beside the blocks the paste wrote. So a
 *   paste of a typed block's Markdown over its only holder gives it a new id, while a cut and a
 *   plain-text paste of it keeps its id, since no block holds it then.
 * - A drag of this editor's own keeps an inserted block's id only where the document held that
 *   id before the drop, which a drag that moves does, since it deletes the block in the same
 *   transaction; a drag that copies a block whose source another person deleted meanwhile
 *   brings an id the document no longer held, and that copy takes a new id.
 *
 * An HTML paste and a drop from outside the editor are decided on their HTML before any parse
 * (`transformPastedHTML`), and take neither rule.
 */
function pasteRule(
  plainText: boolean,
  written: ReadonlyMap<string, number>,
  counts: ReadonlyMap<string, number>,
  before: () => ReadonlyMap<string, number>
): (id: string, here: number) => boolean {
  return (id, here) => {
    const wrote = written.get(id) ?? 0;
    if (wrote === 0 || (counts.get(id) ?? 0) !== here) return false;
    if (!plainText) return !before().has(id);
    return removedHolders([id], before(), new Map([[id, here - wrote]])).has(id);
  };
}

/** The ids of the blocks of `fragment`, in document order: the order in which the schema's
 *  serializer writes the element of each, `data-block-id` on it. */
function identifiedIds(fragment: Fragment): string[] {
  const ids: string[] = [];
  fragment.descendants((node) => {
    const id = isIdentifiedBlock(node) ? blockIdOf(node) : null;
    if (id !== null) ids.push(id);
    return true;
  });
  return ids;
}

/** What each cut removed, by the cut: each id, with its places among the elements of the cut's
 *  clipboard HTML that carry it. */
const removedByCuts = new WeakMap<OpenCut, ReadonlyMap<string, ReadonlySet<number>>>();

/**
 * The ids the cut `tr` makes removed, by the cut's rule (`removedHolders`, ../../transfers.ts):
 * each its copy holds that fewer blocks of the document hold after the cut than before it, read
 * by ids over the cut's changed spans and never by where its steps start or end, so a text cut
 * across blocks, whose last block's end stands, and a cut of cells, whose cells stand emptied,
 * remove what they took. An id the copy holds once is at its one place. Places matter only for
 * an id the copy holds more than once: its places follow the cut's holders of it in document
 * order, each one whose start the cut deleted.
 */
function removedByCut(
  tr: Transaction,
  cut: OpenCut,
  spans: ChangedSpans,
  visits: VisitCount
): ReadonlyMap<string, ReadonlySet<number>> {
  const copied = new Map<string, number>();
  for (const id of identifiedIds(cut.copy)) copied.set(id, (copied.get(id) ?? 0) + 1);
  const removed = new Map<string, ReadonlySet<number>>();
  const lost = removedHolders(
    copied.keys(),
    holdersIn(tr.before, spans.before, visits, copied),
    holdersIn(tr.doc, spans.after, visits, copied)
  );
  for (const id of lost) {
    if (copied.get(id) === 1) {
      removed.set(id, new Set([0]));
      continue;
    }
    const places = new Set<number>();
    let place = 0;
    forEachInSpans(tr.before, spans.before, visits, (node, pos) => {
      if (!isIdentifiedBlock(node) || blockIdOf(node) !== id) return;
      if (tr.mapping.mapResult(pos, 1).deleted) places.add(place);
      place += 1;
    });
    removed.set(id, places);
  }
  return removed;
}

/** The textblock of `doc` that holds `pos`, or else the first that starts after it. */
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

/**
 * A paste joins the slice's open blocks with the document's blocks at a selection inside one
 * paragraph: ProseMirror leaves the attributes of each block it joins on the block before the
 * selection and the slice's on the block after it, whatever each holds, and where the paragraph
 * holds no text it may put the slice's blocks in place of the paragraph and the blocks around it.
 * So, over `holderAfter`'s answer:
 *
 * - after every paste, the document paragraph keeps its own id with its own text: on the block
 *   before the selection where its text stands before it, as a split leaves it, else on the block
 *   after the selection where its text stands after it, and so does each block around the
 *   paragraph that the join split, a list item whose content starts at the selection. Each block
 *   before the selection whose id goes after it takes the id of the slice's open block at its
 *   depth (`opened`, innermost first) where the paste is a cut's move, which the paste kept, and
 *   a new one otherwise;
 * - after a cut's move alone, where the paragraph held no text because the cut took its text
 *   (`cut`, the ids the cut's copy holds, holds its id) and the paste took it away, its id goes
 *   on the block the paste put where it stood, with each block around it that the paste took
 *   away; an empty paragraph the cut did not empty is left to the rules of any paste, as a copy
 *   pasted there is.
 *
 * Stamps those ids on `tr`, a new one where the paste kept none, and answers the counts after.
 */
function restoreJoinedIds(
  tr: Transaction,
  selection: EditorState["selection"],
  mapping: Mapping,
  counts: ReadonlyMap<string, number>,
  opened: readonly ProseMirrorNode[],
  cut: ReadonlySet<string> | null
): ReadonlyMap<string, number> {
  const { $from, $to } = selection;
  const paragraph = $from.parent;
  const own = blockIdOf(paragraph);
  if (!(selection instanceof TextSelection) || $to.parent !== paragraph || own === null) {
    return counts;
  }
  const before = textblockFrom(tr.doc, mapping.map($from.pos, -1));
  if (before === null) return counts;
  const after = textblockFrom(tr.doc, mapping.map($to.pos, 1));
  const $before = tr.doc.resolve(before.pos + 1);
  const restamp = new Map<number, string | null>();
  const textAfter = $to.parentOffset < paragraph.content.size;
  if ($from.parentOffset === 0 && textAfter && after !== null && after.pos !== before.pos) {
    // A closed slice put before the paragraph joined nothing: the paragraph stands as it was.
    if (blockIdOf(before.node) !== own) return counts;
    const $after = tr.doc.resolve(after.pos + 1);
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
        // A block holding content before the selection keeps its id on the block before it,
        // where ProseMirror left it.
        $from.start($from.depth - up) !== $from.pos - up
      ) {
        break;
      }
      const slice = opened[up];
      restamp.set(kept, id);
      restamp.set(split, cut === null || slice?.type !== around.type ? null : blockIdOf(slice));
    }
  } else {
    if (
      cut === null ||
      !cut.has(own) ||
      blockIdOf(before.node) === own ||
      counts.has(own) ||
      $before.depth !== $from.depth
    ) {
      return counts;
    }
    restamp.set(before.pos, own);
    for (let up = 1; up < $from.depth; up += 1) {
      const around = $from.node($from.depth - up);
      const id = blockIdOf(around);
      if (id === null || counts.has(id) || $before.node($before.depth - up).type !== around.type)
        break;
      restamp.set($before.before($before.depth - up), id);
    }
  }
  const moved = new Map(counts);
  for (const [pos, id] of restamp) {
    const node = tr.doc.nodeAt(pos);
    if (node === null) continue;
    const next = id ?? mintBlockId();
    adjustCount(moved, node, -1);
    moved.set(next, (moved.get(next) ?? 0) + 1);
    tr.setNodeMarkup(pos, undefined, { ...node.attrs, [BLOCK_ID_ATTR]: next });
  }
  return moved;
}

/** The open nodes at the start of a slice's `content`, innermost first. */
function openedNodes(content: Fragment, openStart: number): ProseMirrorNode[] {
  const nodes: ProseMirrorNode[] = [];
  let node = content.firstChild;
  for (let depth = 1; depth <= openStart && node !== null; depth += 1) {
    nodes.unshift(node);
    node = node.firstChild;
  }
  return nodes;
}

/**
 * Stamps ids on blocks created by local transactions. Remote transactions and the
 * initial document load are left to their origin (the peer or the server).
 *
 * The plugin reads only what an edit changed. Its state holds how many blocks of the
 * document carry each id: `init` counts them over the whole document, which is the load and
 * happens once, and `apply` lowers the counts for the blocks of the changed spans of the old
 * document and raises them for those of the new one. A pass then stamps within those spans
 * alone - a block with no id, and a copy of an id the counts show on another block, which
 * the old holder keeps (`holderAfter`). A block outside them is left as it is, a peer's
 * block with no id included: no local edit created it, and the server stamps it.
 *
 * While the progressive build runs, a block the batches have not drawn is in the Yjs document
 * and not in the editor, so an id a copy brings is read against those blocks too
 * (`undrawnIds`), for the ids the transaction wrote and no others: typing writes no id and
 * reads none of them. The plugin keeps what it read there until the next batch or the next
 * change of another person's, each of which arrives as a remote transaction. It takes the view
 * from its own `view()` hook, since `appendTransaction` is given none.
 *
 * A cut's transaction carries the open cut it makes (../../transfers.ts), and `apply` records
 * what it removed (`removedByCut`). A paste or a drop that is that cut's move (`Arrival.cut`)
 * decides its ids once, on its HTML, at its first `transformPastedHTML`
 * (`decideClipboardBlockIds`): an element the cut removed whose id no block holds keeps its
 * `data-block-id`; every element of any other paste or drop, and every other element, loses it,
 * and its block takes a new id. Every reader of that paste reads the decided HTML: ProseMirror's
 * parse, Milkdown's paste rules after it, and the clipboard's grid reader, which reads the HTML
 * again through the same props (`./clipboard-paste.ts`). Every paste puts the document's blocks
 * that ProseMirror joins with the slice at the selection back under their own ids, and such a
 * paste puts its own blocks back there with theirs (`restoreJoinedIds`). A paste of plain text
 * and a drag of the editor's own take their own rule in `appendTransaction` (`pasteRule`).
 *
 * The pass reports what it costs: `read` is the number of nodes it visited, its state's
 * walks for this batch included. Nodes visited, not blocks found: a walk that reads less is
 * the point. The count reaches a stamping pass's transaction as the meta `{ stamped, read }`
 * under `blockIdsPluginKey`, and every pass, stamping or not, through
 * `setBlockIdVisitCounter`.
 */
export function createBlockIdsPlugin(): Plugin<BlockIdCounts> {
  let editorView: EditorView | null = null;
  /** The decided form of the HTML a paste or a drop brought, for a reader of the same paste that
   *  reads that HTML again before its transaction is applied. */
  let decided: { arrival: Arrival | null; raw: string; result: string } | null = null;
  /** The open blocks at the start of the slice a paste parsed, innermost first, whose places
   *  ProseMirror's join gives the document's blocks (`restoreJoinedIds`). */
  let opened: { arrival: Arrival; nodes: readonly ProseMirrorNode[] } | null = null;

  return new Plugin<BlockIdCounts>({
    key: blockIdsPluginKey,
    state: {
      init(_config, state) {
        const visits: VisitCount = { read: 0 };
        return {
          counts: countEveryBlock(state.doc, visits),
          read: visits.read,
          spent: false,
          undrawn: null,
        };
      },
      apply(tr, value) {
        if (!tr.docChanged) return value;
        const visits: VisitCount = { read: 0 };
        // A batch of the progressive build and another person's change both come as remote
        // transactions, and they are what moves the blocks the build has not drawn.
        const undrawn = isTheDocumentsOwn(tr) ? null : value.undrawn;
        const spans = changedSpans(tr.before, tr.doc, [tr]);
        const transfer = transferOf(tr);
        if (transfer?.kind === "cut") {
          removedByCuts.set(transfer.cut, removedByCut(tr, transfer.cut, spans, visits));
        }
        if (value.spent) {
          const counts = countEveryBlock(tr.doc, visits);
          return { counts, read: value.read + visits.read, spent: false, undrawn };
        }
        forEachInSpans(tr.before, spans.before, visits, (node) =>
          adjustCount(value.counts, node, -1)
        );
        forEachInSpans(tr.doc, spans.after, visits, (node) => adjustCount(value.counts, node, 1));
        value.spent = true;
        return { counts: value.counts, read: value.read + visits.read, spent: false, undrawn };
      },
    },
    view(view) {
      editorView = view;
      return {
        destroy() {
          editorView = null;
        },
      };
    },
    props: {
      transformPastedHTML(html, view) {
        const arrival = arrivingIn(view);
        if (decided !== null && decided.arrival === arrival && decided.raw === html) {
          return decided.result;
        }
        const removed = arrival?.cut ? removedByCuts.get(arrival.cut) : undefined;
        let keeps: ((id: string, place: number) => boolean) | null = null;
        if (removed !== undefined) {
          const value = blockIdsPluginKey.getState(view.state);
          const counts =
            value === undefined || value.spent
              ? countEveryBlock(view.state.doc, { read: 0 })
              : value.counts;
          const undrawn = undrawnIds(view);
          keeps = (id, place) =>
            removed.get(id)?.has(place) === true && (counts.get(id) ?? 0) === 0 && !undrawn.has(id);
        }
        const result = decideClipboardBlockIds(html, keeps);
        decided = { arrival, raw: html, result };
        return result;
      },
      transformPasted(slice, view) {
        const arrival = arrivingIn(view);
        if (arrival?.kind === "paste") {
          opened = { arrival, nodes: openedNodes(slice.content, slice.openStart) };
        }
        return slice;
      },
    },
    appendTransaction(transactions, oldState, newState) {
      if (!transactions.some((tr) => tr.docChanged)) return null;
      const before = blockIdsPluginKey.getState(oldState);
      const after = blockIdsPluginKey.getState(newState);
      // This plugin's own state, so both are there; the key's type does not know it.
      if (before === undefined || after === undefined) return null;
      const visits: VisitCount = { read: after.read - before.read };
      if (transactions.some((tr) => isTheDocumentsOwn(tr) || tr.getMeta("document-load"))) {
        visitCounter?.(visits.read);
        return null;
      }
      const written = idsWritten(transactions);
      if (written.size > 0 && after.undrawn === null) after.undrawn = undrawnIds(editorView);
      const undrawn = after.undrawn;
      const spans = changedSpans(oldState.doc, newState.doc, transactions);
      const arrival = transactions
        .map(transferOf)
        .find((transfer): transfer is Arrival => transfer !== undefined && transfer.kind !== "cut");
      let tr = newState.tr;
      let counts: ReadonlyMap<string, number> = after.counts;
      if (arrival?.kind === "paste") {
        counts = restoreJoinedIds(
          tr,
          oldState.selection,
          mappingOf(transactions),
          counts,
          opened?.arrival === arrival ? opened.nodes : [],
          arrival.cut === null ? null : new Set(identifiedIds(arrival.cut.copy))
        );
      }
      const plainText = arrival?.kind === "paste" && arrival.plain;
      // A block's handle only ever moves, and under shared undo its move arrives in parts
      // (../../shared-undo.ts), whose insert no longer finds the block its first part took.
      const localDrop = arrival?.kind === "drop" && arrival.local && !arrival.handle;
      let held: Map<string, number> | undefined;
      const ownRule =
        plainText || localDrop
          ? pasteRule(plainText, written, counts, () => {
              held ??= holdersIn(oldState.doc, spans.before, visits, written);
              return held;
            })
          : () => false;
      const keeper = holderAfter(oldState.doc, spans.before, transactions, visits);
      const missing = blocksNeedingIds(
        tr.doc,
        spans.after,
        counts,
        keeper,
        (id, here) => (written.has(id) && undrawn?.has(id) === true) || ownRule(id, here),
        visits
      );
      visitCounter?.(visits.read);
      if (missing.length === 0 && !tr.docChanged) return null;
      for (const { pos, node } of missing) {
        tr = tr.setNodeMarkup(
          pos,
          undefined,
          { ...node.attrs, [BLOCK_ID_ATTR]: mintBlockId() },
          node.marks
        );
      }
      return tr
        .setMeta("addToHistory", false)
        .setMeta(blockIdsPluginKey, { stamped: missing.length, read: visits.read });
    },
  });
}

export const blockIdsPlugin = $prose(() => createBlockIdsPlugin());

export const blockIdPlugins = [...blockIdSchemas, blockIdsPlugin].flat();
