/**
 * Collaboration-aware ProseMirror plugin that stamps `blockId` onto blocks created by local edits.
 * The plugin half lives apart from the schema half (`./block-ids.ts`) so that the display entry,
 * which imports the schema half, loads no `y-prosemirror`.
 *
 * One rule decides a duplicated id, here and in the document service: after an edit each id
 * names one block; the block that held the id before the edit keeps it, and each block that the
 * edit made - a copy, a paste, the later half of a split, a block an insert wrote - gets a new
 * one. Where the edit does not show which block held the id, the first holder in document order
 * keeps it, which is what a load of a whole tree does here and what the server's settlement does
 * there.
 *
 * A cut and the next paste or drop in the same editor is a move: that paste keeps a block's id
 * where its clipboard names that cut and no block of the document holds the id at the paste. The
 * next paste or drop of any kind spends the cut, and an undo or a redo between them does not; a
 * later paste of the same cut, and a block copied from another document or another editor, get
 * new ids. A paste of plain text keeps an id its Markdown writes unless a block of the document
 * held that id before the paste.
 *
 * While the progressive build runs, the blocks it has not drawn yet stand in the Yjs document
 * and not in the editor, so the plugin reads their ids too (`undrawnOf`, `../../undrawn-blocks`,
 * which the build publishes): an id one of those blocks holds is held outside the edit, and
 * every copy of it the edit made takes a new id, which is how a browser repairs the repeats of
 * its own edits before it sends them.
 */
import {
  DOMSerializer,
  type Fragment,
  type Node as ProseMirrorNode,
} from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import {
  AttrStep,
  Mapping,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { COPY_TOKEN_ATTR, decideClipboardBlockIds } from "../../clipboard-html";
import { fragmentDiff } from "../../fragment-diff";
import { type UndrawnNode, undrawnOf } from "../../undrawn-blocks";
import {
  BLOCK_ID_ATTR,
  blockIdOf,
  blockIdSchemas,
  isIdentifiedBlock,
  mintBlockId,
} from "./block-ids";
import { uuidV4 } from "./uuid";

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
  if (transactions.some(isRemote)) return diffSpans(before, after);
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
 * The editor's open cut: the token its clipboard HTML carries, and the blocks it removed, each
 * as its id and its place among the elements of that HTML carrying that id. The next paste or
 * drop the editor receives spends it, and a later cut replaces it.
 */
export interface OpenCut {
  readonly token: string;
  readonly removed: ReadonlyMap<string, ReadonlySet<number>>;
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
 * build and another person's change both arrive as one (`isRemote`), and they are the only
 * writes that move those blocks: a reader's own edit goes into the drawn run, which the build
 * writes to the Yjs document in the same dispatch, leaving the undrawn ones as they were.
 *
 * `cut` is the editor's open cut, which a local transaction with `uiEvent` `cut` sets. It lives
 * in the state, so a transaction applied and discarded opens none, and an undo or a redo, which
 * carries no `uiEvent`, leaves it as it was.
 */
interface BlockIdCounts {
  counts: Map<string, number>;
  read: number;
  spent: boolean;
  undrawn: ReadonlySet<string> | null;
  cut: OpenCut | null;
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

function isRemote(tr: Transaction): boolean {
  const meta = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
  return meta?.isChangeOrigin === true;
}

/**
 * The block ids `transactions` wrote: the id of each block their steps inserted - a paste, a
 * drop, a split, an insert of a copy - and each id an attribute step set, `setNodeMarkup`'s
 * among them, since its step carries the node with its new attributes. A step's own slice is
 * read and never the document, so typing, a delete and a move write no id and this costs them
 * nothing.
 */
function idsWritten(transactions: readonly Transaction[]): Set<string> {
  const written = new Set<string>();
  const inserted = (fragment: Fragment): void => {
    fragment.forEach((node) => {
      if (isIdentifiedBlock(node)) {
        const id = blockIdOf(node);
        if (id !== null) written.add(id);
      }
      inserted(node.content);
    });
  };
  for (const tr of transactions) {
    for (const step of tr.steps) {
      if (step instanceof AttrStep) {
        const value = step.value;
        if (step.attr === BLOCK_ID_ATTR && typeof value === "string" && value !== "") {
          written.add(value);
        }
      } else if (step instanceof ReplaceStep || step instanceof ReplaceAroundStep) {
        inserted(step.slice.content);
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

/** How the blocks of the changed spans of the document before an edit held one id: how many,
 *  and whether one of them still stands after it - its start not deleted, as a split's first
 *  half or a block whose text alone the edit changed. */
interface HeldBefore {
  count: number;
  stands: boolean;
}

function heldBefore(
  before: ProseMirrorNode,
  spans: readonly Span[],
  mapping: Mapping,
  visits: VisitCount
): Map<string, HeldBefore> {
  const held = new Map<string, HeldBefore>();
  forEachInSpans(before, spans, visits, (node, pos) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    if (id === null) return;
    const entry = held.get(id) ?? { count: 0, stands: false };
    entry.count += 1;
    if (!mapping.mapResult(pos, 1).deleted) entry.stands = true;
    held.set(id, entry);
  });
  return held;
}

/** What a paste or a drop's parse said of what it brings, for its transaction's rule: whether it
 *  came as plain text, the document it was parsed over, and whether it is a drag of this editor's
 *  own (`view.dragging`). */
interface Arriving {
  asText: boolean;
  doc: ProseMirrorNode;
  localDrag: boolean;
}

/**
 * The ids of the blocks a paste or a drop writes that their own rule gives a new id, given how
 * many blocks of the new document's changed spans hold each (`here`), beside the count rule of
 * `blocksNeedingIds`, which this decides before.
 *
 * - A paste of plain text keeps an id its Markdown writes unless a block of the document held
 *   it before the paste: one outside the paste, which the count rule reads, or one the paste
 *   replaced - so a paste of a typed block's Markdown over its only holder gives it a new id,
 *   while a cut and a plain-text paste of it keeps its id, since no block holds it then.
 * - A drag of this editor's own keeps an inserted block's id only where the document held that
 *   id before the drop, which a drag that moves does, since it deletes the block in the same
 *   transaction; a drag that copies a block whose source another person deleted meanwhile
 *   brings an id the document no longer held, and that copy takes a new id.
 *
 * An HTML paste and a drop from outside the editor are decided on their HTML before any parse
 * (`transformPastedHTML`), and take neither rule.
 */
function pasteRule(
  arriving: Arriving,
  written: ReadonlySet<string>,
  counts: ReadonlyMap<string, number>,
  before: () => Map<string, HeldBefore>
): (id: string, here: number) => boolean {
  return (id, here) => {
    if (!written.has(id)) return false;
    const outside = (counts.get(id) ?? 0) - here;
    const replaced = before().get(id);
    if (arriving.asText) {
      return outside === 0 && replaced !== undefined && !replaced.stands;
    }
    return outside === 0 && replaced === undefined;
  };
}

/** The blocks of `fragment` that carry an id, in document order: the order in which the
 *  schema's serializer writes the element of each, `data-block-id` on it. */
function identifiedBlocks(fragment: Fragment): { node: ProseMirrorNode; id: string }[] {
  const blocks: { node: ProseMirrorNode; id: string }[] = [];
  fragment.descendants((node) => {
    if (!isIdentifiedBlock(node)) return true;
    const id = blockIdOf(node);
    if (id !== null) blocks.push({ node, id });
    return true;
  });
  return blocks;
}

/** The last fragment this editor serialized for the clipboard, with the token it wrote on it. */
interface Copied {
  token: string;
  blocks: readonly { node: ProseMirrorNode; id: string }[];
}

/**
 * The cut `tr` makes: the token of the copy it follows, and each block of the old document whose
 * whole node a range the cut deleted holds, as its id and its place among the elements of the
 * copy's HTML carrying that id. A cut of a cell selection empties the cells and leaves the
 * table, its rows and its cells standing, so it holds the ids of their contents alone.
 */
function cutOf(tr: Transaction, copied: Copied | null, spans: readonly Span[]): OpenCut | null {
  if (copied === null) return null;
  const removed = new Map<string, Set<number>>();
  forEachInSpans(tr.before, spans, { read: 0 }, (node, pos) => {
    if (!isIdentifiedBlock(node)) return;
    const id = blockIdOf(node);
    if (id === null) return;
    if (!tr.mapping.mapResult(pos, 1).deleted) return;
    if (!tr.mapping.mapResult(pos + node.nodeSize, -1).deleted) return;
    let place = 0;
    for (const block of copied.blocks) {
      if (block.node === node) {
        const places = removed.get(id) ?? new Set<number>();
        places.add(place);
        removed.set(id, places);
        return;
      }
      if (block.id === id) place += 1;
    }
  });
  return { token: copied.token, removed };
}

/**
 * A paste or a drop event's hand-off: the open cut its handling took off the editor, for that
 * paste's or drop's own parse alone, which takes it at its first call of `transformPastedHTML`
 * or `transformPasted`. `deferred` is set where a paste of the event is put off to a later task
 * (`deferPaste`), which then holds the hand-off.
 */
interface Scope {
  cut: OpenCut | null;
  event: Event;
  taken: boolean;
  deferred: boolean;
}

/** What one editor's paste and drop rule holds between its props and the readers outside the
 *  plugin (`deferPaste`, `pasteInScope`, `cutNamedByThePaste`). */
interface PasteChannel {
  defer(event: Event): void;
  inScope<T>(event: Event, run: () => T): T;
  named(): OpenCut | null;
}

const channels = new WeakMap<EditorView, PasteChannel>();

/**
 * Puts off the paste of `event` to a later task, which pastes it inside `pasteInScope` with the
 * same event: called during the event's handling, it hands that later paste the open cut the
 * event took off the editor. A new paste or drop event drops that hand-off first.
 */
export function deferPaste(view: EditorView, event: Event): void {
  channels.get(view)?.defer(event);
}

/** Runs `run`, a paste of `event` that `deferPaste` put off, with the hand-off the event's
 *  handling held for it, where no later paste or drop event dropped it. */
export function pasteInScope<T>(view: EditorView, event: Event, run: () => T): T {
  const channel = channels.get(view);
  return channel === undefined ? run() : channel.inScope(event, run);
}

/** The open cut that the clipboard HTML of the paste or drop being applied names, where its
 *  parse was handed that cut; null for any other paste or drop. */
export function cutNamedByThePaste(view: EditorView): OpenCut | null {
  return channels.get(view)?.named() ?? null;
}

/** The open cut `state` holds, spent or not. */
export function openCutOf(state: EditorState): OpenCut | null {
  return blockIdsPluginKey.getState(state)?.cut ?? null;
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
 * A paste brings blocks from the clipboard, and prosemirror-view puts every paste and drop
 * through `parseFromClipboard`, which calls `transformPastedHTML` on its HTML before any parse
 * and `transformPasted` on its slice. The plugin's `clipboardSerializer` writes a fresh token on
 * the editor's own copy, and a cut (`uiEvent` `cut`) makes that copy the open cut, with the
 * blocks it removed (`cutOf`). The plugin's `handleDOMEvents.paste` and `.drop`, which run
 * before prosemirror-view's own handlers and every later plugin's, take the open cut off the
 * editor for each paste or drop event and run the event's handling once more, inside, under a
 * guard that has this plugin's handler decline it, so the event's parse - prosemirror-view's
 * own, or one a later plugin puts off (`deferPaste`) - is the one handed the cut. That parse
 * decides its ids once, on the HTML (`decideClipboardBlockIds`): where the HTML names the cut
 * it was handed, an element the cut removed whose id no block holds keeps its `data-block-id`;
 * every other element loses it, and its block takes a new id. Every reader of that paste reads
 * the decided HTML: ProseMirror's parse, Milkdown's paste rules after it, and the clipboard's
 * grid reader, which reads the HTML again through the same props (`./clipboard-paste.ts`). A
 * paste code makes with no event spends the open cut at its own parse. A paste of plain text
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
  let copied: Copied | null = null;
  const spentCuts = new WeakSet<OpenCut>();
  /** The open hand-off scope: an event's inner handling, or a put-off paste of one. */
  let scope: Scope | null = null;
  /** Whether this plugin's own handler is running the event's handling again. */
  let handling = false;
  /** The hand-off of an event whose paste was put off, until that paste or the next event. */
  let held: { cut: OpenCut | null; event: Event } | null = null;
  // `decided`, `named` and `arriving` are a paste's or a drop's own record: each is set by its
  // parse and read by the dispatch in the same synchronous run, and a microtask clears it.
  /** The decided form of the HTML the paste being parsed brought, for a reader that reads that
   *  HTML again before its transaction is applied. */
  let decided: { raw: string; result: string } | null = null;
  /** The open cut the HTML of the paste or drop being applied named. */
  let named: OpenCut | null = null;
  let arriving: Arriving | null = null;

  const takeOpenCut = (state: EditorState): OpenCut | null => {
    const cut = openCutOf(state);
    if (cut === null || spentCuts.has(cut)) return null;
    spentCuts.add(cut);
    return cut;
  };

  /** The cut the parse calling this is handed, at its first call of the two props. */
  const takeHandOff = (state: EditorState): OpenCut | null => {
    if (scope !== null) {
      if (scope.taken) return null;
      scope.taken = true;
      return scope.cut;
    }
    return takeOpenCut(state);
  };

  const forgetPaste = (): void => {
    decided = null;
    named = null;
    arriving = null;
  };

  const handOff = (view: EditorView, event: Event): boolean => {
    if (handling) return false;
    held = null;
    forgetPaste();
    const ownScope: Scope = { cut: takeOpenCut(view.state), event, taken: false, deferred: false };
    const outer = scope;
    scope = ownScope;
    handling = true;
    try {
      view.dispatchEvent(event);
    } finally {
      handling = false;
      scope = outer;
    }
    if (ownScope.deferred && !ownScope.taken) held = { cut: ownScope.cut, event };
    return true;
  };

  const channel: PasteChannel = {
    defer(event) {
      if (scope !== null && scope.event === event) scope.deferred = true;
    },
    inScope(event, run) {
      const cut = held !== null && held.event === event ? held.cut : null;
      held = null;
      forgetPaste();
      const outer = scope;
      scope = { cut, event, taken: false, deferred: false };
      try {
        return run();
      } finally {
        scope = outer;
      }
    },
    named: () => named,
  };

  const clipboardSerializer = {
    serializeFragment(
      fragment: Fragment,
      options: { document?: Document } = {},
      target?: HTMLElement | DocumentFragment
    ): HTMLElement | DocumentFragment {
      const schema = fragment.firstChild?.type.schema ?? editorView?.state.schema;
      if (schema === undefined)
        return target ?? (options.document ?? document).createDocumentFragment();
      const dom = DOMSerializer.fromSchema(schema).serializeFragment(fragment, options, target);
      const token = uuidV4();
      for (const child of Array.from(dom.childNodes)) {
        if (child.nodeType === 1) (child as Element).setAttribute(COPY_TOKEN_ATTR, token);
      }
      copied = { token, blocks: identifiedBlocks(fragment) };
      return dom;
    },
  } as unknown as DOMSerializer;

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
          cut: null,
        };
      },
      apply(tr, value) {
        const event = tr.getMeta("uiEvent");
        if (event === "paste" || event === "drop") decided = null;
        if (!tr.docChanged) return value;
        const visits: VisitCount = { read: 0 };
        const remote = isRemote(tr);
        // A batch of the progressive build and another person's change both come as remote
        // transactions, and they are what moves the blocks the build has not drawn.
        const undrawn = remote ? null : value.undrawn;
        const cutting = !remote && event === "cut";
        if (value.spent) {
          const counts = countEveryBlock(tr.doc, visits);
          const cut = cutting
            ? cutOf(tr, copied, changedSpans(tr.before, tr.doc, [tr]).before)
            : value.cut;
          return { counts, read: value.read + visits.read, spent: false, undrawn, cut };
        }
        const spans = changedSpans(tr.before, tr.doc, [tr]);
        const cut = cutting ? cutOf(tr, copied, spans.before) : value.cut;
        forEachInSpans(tr.before, spans.before, visits, (node) =>
          adjustCount(value.counts, node, -1)
        );
        forEachInSpans(tr.doc, spans.after, visits, (node) => adjustCount(value.counts, node, 1));
        value.spent = true;
        return { counts: value.counts, read: value.read + visits.read, spent: false, undrawn, cut };
      },
    },
    view(view) {
      editorView = view;
      channels.set(view, channel);
      return {
        destroy() {
          channels.delete(view);
          editorView = null;
        },
      };
    },
    props: {
      clipboardSerializer,
      handleDOMEvents: {
        paste: handOff,
        drop: handOff,
      },
      transformPastedHTML(html, view) {
        if (decided !== null && decided.raw === html) return decided.result;
        const cut = takeHandOff(view.state);
        let keeps = (_id: string, _place: number): boolean => false;
        if (cut !== null) {
          const value = blockIdsPluginKey.getState(view.state);
          const counts =
            value === undefined || value.spent
              ? countEveryBlock(view.state.doc, { read: 0 })
              : value.counts;
          const undrawn = undrawnIds(view);
          keeps = (id, place) =>
            cut.removed.get(id)?.has(place) === true &&
            (counts.get(id) ?? 0) === 0 &&
            !undrawn.has(id);
        }
        const decision = decideClipboardBlockIds(html, cut?.token ?? null, keeps);
        const record = { raw: html, result: decision.html };
        const namedNow = decision.named ? cut : null;
        decided = record;
        named = namedNow;
        queueMicrotask(() => {
          if (decided === record) decided = null;
          if (named === namedNow) named = null;
        });
        return decision.html;
      },
      transformPasted(slice, view, plain) {
        takeHandOff(view.state);
        const record: Arriving = {
          asText: plain,
          doc: view.state.doc,
          localDrag: view.dragging !== null,
        };
        arriving = record;
        queueMicrotask(() => {
          if (arriving === record) arriving = null;
        });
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
      if (transactions.some((tr) => isRemote(tr) || tr.getMeta("document-load"))) {
        visitCounter?.(visits.read);
        return null;
      }
      const written = idsWritten(transactions);
      if (written.size > 0 && after.undrawn === null) after.undrawn = undrawnIds(editorView);
      const undrawn = after.undrawn;
      const spans = changedSpans(oldState.doc, newState.doc, transactions);
      const record = arriving;
      const drop = transactions.some((tr) => tr.getMeta("uiEvent") === "drop");
      // A text paste's transaction is the one dispatched over the document its parse read: the
      // clipboard's handler dispatches it with no meta of its own, so that Milkdown's
      // generic-transaction plugins (the list order's sync) read it as any edit.
      const textPaste =
        record?.asText === true && transactions.some((tr) => tr.before === record.doc);
      const pasted = record !== null && (textPaste || (drop && record.localDrag)) ? record : null;
      if (pasted !== null) arriving = null;
      let holders: Map<string, HeldBefore> | undefined;
      const ownRule =
        pasted === null
          ? () => false
          : pasteRule(pasted, written, after.counts, () => {
              holders ??= heldBefore(oldState.doc, spans.before, mappingOf(transactions), visits);
              return holders;
            });
      const keeper = holderAfter(oldState.doc, spans.before, transactions, visits);
      const missing = blocksNeedingIds(
        newState.doc,
        spans.after,
        after.counts,
        keeper,
        (id, here) => (written.has(id) && undrawn?.has(id) === true) || ownRule(id, here),
        visits
      );
      visitCounter?.(visits.read);
      if (missing.length === 0) return null;
      let tr = newState.tr;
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
