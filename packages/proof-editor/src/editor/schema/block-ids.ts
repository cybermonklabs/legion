/**
 * Stable block identity.
 *
 * Every block node carries a `blockId` attribute: a uuid minted when the block is
 * created and kept through edits, moves, splits (the first half keeps the id, the
 * second half gets a new one) and merges. The id renders to the DOM as
 * `data-block-id` and travels through collaboration as an ordinary Yjs element
 * attribute; it is never written to markdown. Hosts use it to point at a block -
 * deep links, anchors, references - without quoting its text.
 *
 * The attribute is named `blockId`, not `id`: Milkdown's heading already has an
 * `id` attribute (its anchor slug, regenerated from the heading text).
 *
 * One rule decides a duplicated id, here and in the document service: after an edit each id
 * names one block; the block that held the id before the edit keeps it, and each block that the
 * edit made - a copy, a paste, the later half of a split, a block an insert wrote - gets a new
 * one. Where the edit does not show which block held the id, the first holder in document order
 * keeps it, which is what a load of a whole tree does here and what the server's settlement does
 * there.
 *
 * Minting happens in two places. The browser editor stamps the blocks local transactions make,
 * in an `appendTransaction` plugin that reads what the transaction changed and nothing else;
 * remote (y-prosemirror) transactions are left alone, since the peer that created the block
 * stamped it, and a document loaded from the server carries whatever ids the server gave it.
 * The headless engine stamps everything `parseMarkdown` produces (`withBlockIds`).
 *
 * While the progressive build runs, the blocks it has not drawn yet stand in the Yjs document
 * and not in the editor, so the plugin reads their ids too (`undrawnOf`, `../../undrawn-blocks`,
 * which the build publishes): an id one of those blocks holds is held outside the edit, and
 * every copy of it the edit made takes a new id, which is how a browser repairs the repeats of
 * its own edits before it sends them.
 */
import type { Ctx } from '@milkdown/kit/ctx';
import { Plugin, PluginKey } from '@milkdown/kit/prose/state';
import type { Fragment, Node as ProseMirrorNode, DOMOutputSpec, TagParseRule } from '@milkdown/kit/prose/model';
import type { Transaction } from '@milkdown/kit/prose/state';
import { AttrStep, Mapping, ReplaceAroundStep, ReplaceStep } from '@milkdown/kit/prose/transform';
import type { Step } from '@milkdown/kit/prose/transform';
import type { NodeSchema } from '@milkdown/kit/transformer';
import { $prose } from '@milkdown/kit/utils';
import type { $NodeSchema } from '@milkdown/kit/utils';
import { withDomAttributes } from './dom-attributes';
import { uuidV4 } from './uuid';
import { undrawnOf } from '../../undrawn-blocks';
import type { UndrawnNode } from '../../undrawn-blocks';
import {
  blockquoteSchema,
  bulletListSchema,
  headingSchema,
  hrSchema,
  htmlSchema,
  orderedListSchema,
  paragraphSchema,
} from '@milkdown/preset-commonmark';
import {
  extendListItemSchemaForTask,
  footnoteDefinitionSchema,
  tableCellSchema,
  tableHeaderRowSchema,
  tableHeaderSchema,
  tableRowSchema,
  tableSchema,
} from '@milkdown/preset-gfm';
import { codeBlockSchemaExt } from 'proof-sdk-upstream/src/editor/schema/code-block-ext';
import { frontmatterSchema } from 'proof-sdk-upstream/src/editor/schema/frontmatter';
import { ySyncPluginKey } from 'y-prosemirror';
import type { EditorView } from '@milkdown/kit/prose/view';

export const BLOCK_ID_ATTR = 'blockId';
export const BLOCK_ID_DOM_ATTR = 'data-block-id';

export type BlockIdGenerator = () => string;

const defaultGenerator: BlockIdGenerator = uuidV4;
let generator: BlockIdGenerator = defaultGenerator;

/** Replaces the id generator - tests and fixture generators use a deterministic one. */
export function setBlockIdGenerator(next: BlockIdGenerator | null): void {
  generator = next ?? defaultGenerator;
}

export function mintBlockId(): string {
  return generator();
}

export function isIdentifiedBlock(node: ProseMirrorNode): boolean {
  return node.isBlock && node.type.name !== 'doc' && BLOCK_ID_ATTR in node.type.spec.attrs!;
}

export function blockIdOf(node: ProseMirrorNode): string | null {
  const value = node.attrs[BLOCK_ID_ATTR];
  return typeof value === 'string' && value !== '' ? value : null;
}

function readBlockId(dom: unknown): string | null {
  if (typeof dom !== 'object' || dom === null || !('getAttribute' in dom)) return null;
  const value = (dom as Element).getAttribute(BLOCK_ID_DOM_ATTR);
  return value === null || value === '' ? null : value;
}


function withDomBlockId(spec: DOMOutputSpec, blockId: string | null): DOMOutputSpec {
  return blockId === null ? spec : withDomAttributes(spec, { [BLOCK_ID_DOM_ATTR]: blockId });
}

function withParsedBlockId(rule: TagParseRule): TagParseRule {
  if (!('tag' in rule)) return rule;
  const { getAttrs, attrs: staticAttrs, ...rest } = rule as TagParseRule & {
    getAttrs?: (dom: HTMLElement) => Record<string, unknown> | false | null;
    attrs?: Record<string, unknown>;
  };
  return {
    ...rest,
    getAttrs: (dom: HTMLElement) => {
      const base = getAttrs ? getAttrs(dom) : (staticAttrs ?? null);
      if (base === false) return false;
      return { ...(base ?? {}), [BLOCK_ID_ATTR]: readBlockId(dom) };
    },
  } as TagParseRule;
}

export function withBlockIdSpec(spec: NodeSchema): NodeSchema {
  const toDOM = spec.toDOM;
  return {
    ...spec,
    attrs: { ...(spec.attrs ?? {}), [BLOCK_ID_ATTR]: { default: null } },
    parseDOM: spec.parseDOM?.map(withParsedBlockId),
    toDOM: toDOM ? (node) => withDomBlockId(toDOM(node), blockIdOf(node)) : undefined,
  };
}

function extend<T extends string>(schema: $NodeSchema<T>): $NodeSchema<T> {
  return schema.extendSchema((prev) => (ctx: Ctx) => withBlockIdSpec(prev(ctx)));
}

export const blockIdSchemas = [
  codeBlockSchemaExt,
  frontmatterSchema,
  paragraphSchema,
  headingSchema,
  blockquoteSchema,
  bulletListSchema,
  orderedListSchema,
  extendListItemSchemaForTask,
  hrSchema,
  htmlSchema,
  tableSchema,
  tableHeaderRowSchema,
  tableRowSchema,
  tableCellSchema,
  tableHeaderSchema,
  footnoteDefinitionSchema,
].map(extend);

export const blockIdsPluginKey = new PluginKey<BlockIdCounts>('proof-block-ids');

export type BlockIdVisitCounter = (read: number) => void;

let visitCounter: BlockIdVisitCounter | null = null;

/**
 * Observes what each stamping pass reads, including the passes that stamp nothing and so
 * append no transaction to carry the count. Tests measure the plugin's cost with it; it
 * follows `setBlockIdGenerator`, this file's existing test seam.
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
  f: (node: ProseMirrorNode, pos: number) => void,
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
function diffSpans(before: ProseMirrorNode, after: ProseMirrorNode): ChangedSpans {
  const start = before.content.findDiffStart(after.content);
  const end = start === null ? null : before.content.findDiffEnd(after.content);
  if (start === null || end === null) return { before: [], after: [] };
  const overlap = start - Math.min(end.a, end.b);
  const grow = overlap > 0 ? overlap : 0;
  return {
    before: [{ from: start, to: end.a + grow }],
    after: [{ from: start, to: end.b + grow }],
  };
}

function changedSpans(
  before: ProseMirrorNode,
  after: ProseMirrorNode,
  transactions: readonly Transaction[],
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
 * either `counts` shows it on more blocks than the spans hold, or `undrawn` says a block the
 * progressive build has not drawn yet holds it - one that stands in the Yjs document and not in
 * the editor, which the counts of a document the build is still filling cannot show. Otherwise
 * the id stays with its first block in document order, which is where a split leaves it (the
 * first half keeps the attrs both halves were copied from). A block outside every span is never
 * stamped: the edit did not put its id on two blocks.
 */
function blocksNeedingIds(
  doc: ProseMirrorNode,
  spans: readonly Span[],
  counts: ReadonlyMap<string, number>,
  keeper: (id: string) => number | undefined,
  undrawn: (id: string) => boolean,
  visits: VisitCount,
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
    const outside = undrawn(id);
    if ((counts.get(id) ?? 0) < 2 && !outside) continue;
    if (outside || (counts.get(id) ?? 0) > (here.get(id) ?? 0)) {
      kept.set(id, OUTSIDE);
      continue;
    }
    const held = keeper(id);
    const holderHere = held !== undefined && blocks.some((block) => block.id === id && block.pos === held);
    kept.set(id, holderHere ? held : pos);
  }
  return blocks
    .filter(({ pos, id }) => id === null || (kept.has(id) && kept.get(id) !== pos))
    .map(({ pos, node }) => ({ pos, node }));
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
  visits: VisitCount,
): (id: string) => number | undefined {
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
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

/** A copy of `doc` with every block identified; the input is returned unchanged when nothing is missing. */
export function withBlockIds(doc: ProseMirrorNode, mint: BlockIdGenerator = mintBlockId): ProseMirrorNode {
  const seen = new Set<string>();
  let changed = false;
  const visit = (node: ProseMirrorNode): ProseMirrorNode => {
    let attrs = node.attrs;
    if (isIdentifiedBlock(node)) {
      const id = blockIdOf(node);
      if (id === null || seen.has(id)) {
        attrs = { ...attrs, [BLOCK_ID_ATTR]: mint() };
        changed = true;
      }
      seen.add(attrs[BLOCK_ID_ATTR] as string);
    }
    if (node.isLeaf) {
      return attrs === node.attrs ? node : node.type.create(attrs, null, node.marks);
    }
    const children: ProseMirrorNode[] = [];
    let childChanged = false;
    node.forEach((child) => {
      const next = visit(child);
      if (next !== child) childChanged = true;
      children.push(next);
    });
    if (attrs === node.attrs && !childChanged) return node;
    return node.type.create(attrs, children, node.marks);
  };
  const result = visit(doc);
  return changed ? result : doc;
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
        if (step.attr === BLOCK_ID_ATTR && typeof value === 'string' && value !== '') {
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
    if (typeof id === 'string' && id !== '') ids.add(id);
    for (const child of node.content ?? []) walk(child);
  };
  walk(reader());
  return ids;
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
 * The pass reports what it costs: `read` is the number of nodes it visited, its state's
 * walks for this batch included. Nodes visited, not blocks found: a walk that reads less is
 * the point. The count reaches a stamping pass's transaction as the meta `{ stamped, read }`
 * under `blockIdsPluginKey`, and every pass, stamping or not, through
 * `setBlockIdVisitCounter`.
 */
export function createBlockIdsPlugin(): Plugin<BlockIdCounts> {
  let editorView: EditorView | null = null;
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
        const undrawn = isRemote(tr) ? null : value.undrawn;
        if (value.spent) {
          const counts = countEveryBlock(tr.doc, visits);
          return { counts, read: value.read + visits.read, spent: false, undrawn };
        }
        const spans = changedSpans(tr.before, tr.doc, [tr]);
        forEachInSpans(tr.before, spans.before, visits, (node) => adjustCount(value.counts, node, -1));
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
    appendTransaction(transactions, oldState, newState) {
      if (!transactions.some((tr) => tr.docChanged)) return null;
      const before = blockIdsPluginKey.getState(oldState);
      const after = blockIdsPluginKey.getState(newState);
      // This plugin's own state, so both are there; the key's type does not know it.
      if (before === undefined || after === undefined) return null;
      const visits: VisitCount = { read: after.read - before.read };
      if (transactions.some((tr) => isRemote(tr) || tr.getMeta('document-load'))) {
        visitCounter?.(visits.read);
        return null;
      }
      const written = idsWritten(transactions);
      if (written.size > 0 && after.undrawn === null) after.undrawn = undrawnIds(editorView);
      const undrawn = after.undrawn;
      const heldUndrawn = (id: string): boolean =>
        written.has(id) && undrawn !== null && undrawn.has(id);
      const spans = changedSpans(oldState.doc, newState.doc, transactions);
      const keeper = holderAfter(oldState.doc, spans.before, transactions, visits);
      const missing = blocksNeedingIds(
        newState.doc,
        spans.after,
        after.counts,
        keeper,
        heldUndrawn,
        visits,
      );
      visitCounter?.(visits.read);
      if (missing.length === 0) return null;
      let tr = newState.tr;
      for (const { pos, node } of missing) {
        tr = tr.setNodeMarkup(pos, undefined, { ...node.attrs, [BLOCK_ID_ATTR]: mintBlockId() }, node.marks);
      }
      return tr
        .setMeta('addToHistory', false)
        .setMeta(blockIdsPluginKey, { stamped: missing.length, read: visits.read });
    },
  });
}

export const blockIdsPlugin = $prose(() => createBlockIdsPlugin());

export const blockIdPlugins = [...blockIdSchemas, blockIdsPlugin].flat();
