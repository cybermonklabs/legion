import type { Ctx } from "@milkdown/kit/ctx";
import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import {
  AttrStep,
  Mapping,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { type $NodeSchema, $prose } from "@milkdown/kit/utils";
import {
  blockquoteSchema,
  bulletListSchema,
  headingSchema,
  hrSchema,
  htmlSchema,
  orderedListSchema,
  paragraphSchema,
} from "@milkdown/preset-commonmark";
import {
  extendListItemSchemaForTask,
  footnoteDefinitionSchema,
  tableCellSchema,
  tableHeaderRowSchema,
  tableHeaderSchema,
  tableRowSchema,
  tableSchema,
} from "@milkdown/preset-gfm";
import {
  createBlockIdTransfers,
  heldBeforeArrival,
  pastedIdKeeps,
  recordCut,
} from "../../block-id-transfers";
import { fragmentDiff } from "../../fragment-diff";
import { codeBlockSchemaExt, frontmatterSchema } from "../../milkdown-plugins";
import { isTheDocumentsOwn } from "../../progressive-build";
import { type Arrival, transferOf } from "../../transfers";
import { undrawnBlockIds } from "../../undrawn-blocks";
import {
  BLOCK_ID_ATTR,
  BLOCK_ID_NODES,
  blockIdOf,
  isIdentifiedBlock,
  mintBlockId,
  withBlockIdSpec,
} from "./block-ids";

export const blockIdsPluginKey = new PluginKey<BlockIdCounts>("proof-block-ids");

export type BlockIdVisitCounter = (read: number) => void;

let visitCounter: BlockIdVisitCounter | null = null;

export function setBlockIdVisitCounter(next: BlockIdVisitCounter | null): void {
  visitCounter = next;
}

interface VisitCount {
  read: number;
}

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

interface BlockIdCounts {
  counts: Map<string, number>;
  read: number;
  spent: boolean;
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

function documentCounts(state: EditorState): ReadonlyMap<string, number> {
  const value = blockIdsPluginKey.getState(state);
  return value === undefined || value.spent
    ? countEveryBlock(state.doc, { read: 0 })
    : value.counts;
}

/** Asks, of each block id that a paste parsed from clipboard HTML carries, in document order,
 *  whether its block keeps it (`pastedIdKeeps`, ../../block-id-transfers.ts): for the slice
 *  prosemirror-view parses, and for a paste that parses the HTML itself, as the paste of copied
 *  table cells does (../../clipboard-paste.ts). */
export function pastedBlockIdKeeps(view: EditorView): (id: string) => boolean {
  return pastedIdKeeps(view, () => documentCounts(view.state));
}

interface MissingBlock {
  pos: number;
  node: ProseMirrorNode;
}

const OUTSIDE = -1;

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

function mappingOf(transactions: readonly Transaction[]): Mapping {
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  return mapping;
}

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

function idsWritten(transactions: readonly Transaction[]): Map<string, number> {
  const written = new Map<string, number>();
  const write = (id: string | null): void => {
    if (id !== null) written.set(id, (written.get(id) ?? 0) + 1);
  };
  const inserted = (
    fragment: Fragment,
    openStart: number,
    carried: readonly (string | null)[]
  ): void => {
    fragment.forEach((node, _offset, index) => {
      const joined = index === 0 && openStart > 0;
      const last = index === fragment.childCount - 1 && carried.length > 0;
      const id = blockIdOf(node);
      if (!joined && !(last && id !== null && id === carried[0])) write(id);
      inserted(node.content, joined ? openStart - 1 : 0, last ? carried.slice(1) : []);
    });
  };
  for (const tr of transactions) {
    tr.steps.forEach((step, index) => {
      if (step instanceof AttrStep) {
        const value = step.value;
        if (step.attr === BLOCK_ID_ATTR && typeof value === "string" && value !== "") write(value);
      } else if (step instanceof ReplaceStep) {
        const $to = tr.docs[index].resolve(step.to);
        const carried: (string | null)[] = [];
        for (let depth = $to.depth - step.slice.openEnd + 1; depth <= $to.depth; depth += 1) {
          carried.push(blockIdOf($to.node(depth)));
        }
        inserted(step.slice.content, step.slice.openStart, carried);
      } else if (step instanceof ReplaceAroundStep) {
        inserted(step.slice.content, step.slice.openStart, []);
      }
    });
  }
  return written;
}

function restamped(
  tr: Transaction,
  counts: ReadonlyMap<string, number>,
  ids: ReadonlyMap<number, string | null>
): ReadonlyMap<string, number> {
  if (ids.size === 0) return counts;
  const moved = new Map(counts);
  for (const [pos, id] of ids) {
    const node = tr.doc.nodeAt(pos);
    if (node === null || (id !== null && blockIdOf(node) === id)) continue;
    const next = id ?? mintBlockId();
    adjustCount(moved, node, -1);
    moved.set(next, (moved.get(next) ?? 0) + 1);
    tr.setNodeMarkup(pos, undefined, { ...node.attrs, [BLOCK_ID_ATTR]: next });
  }
  return moved;
}

/**
 * The browser editor's block-id plugin, which keeps the rule for a duplicated id that
 * `BLOCK_ID_ATTR` states (./block-ids.ts) after each local transaction. It reads the
 * transaction's steps: of the blocks that hold one id, a block outside the spans the edit
 * changed keeps it, else the block that the old holder's position maps to (`holderAfter`), else
 * the first holder in document order, and every other holder gets a new id. An id that a block
 * the progressive build has not drawn yet holds is held outside the edit (../../undrawn-blocks.ts),
 * and a paste, a drop and a cut add their own rules (../../block-id-transfers.ts): the copy a cut
 * event writes to the clipboard carries only the ids of the blocks that cut deletes, and the
 * cut's record reads which of the blocks its clipboard carries may keep an id against the cut's
 * own transaction (`recordCut`), whatever ids that clipboard carries. Where a paste joins the
 * blocks around it, the block that keeps a joined block's id (`joinedIds`) keeps it over any
 * other holder the paste brings. A paste's ids go into the paste's own history event, so that its
 * undo and its redo give its blocks back the ids they had; every other id this plugin writes stays
 * out of the history. A remote (y-prosemirror) transaction is left alone, since the peer that
 * made its blocks stamped them, and so is a load of a whole document, which carries the ids it
 * was given.
 */
export function createBlockIdsPlugin(): Plugin<BlockIdCounts> {
  let editorView: EditorView | null = null;
  const transfers = createBlockIdTransfers();

  return new Plugin<BlockIdCounts>({
    key: blockIdsPluginKey,
    state: {
      init(_config, state) {
        const visits: VisitCount = { read: 0 };
        return { counts: countEveryBlock(state.doc, visits), read: visits.read, spent: false };
      },
      apply(tr, value) {
        if (!tr.docChanged) return value;
        const visits: VisitCount = { read: 0 };
        const spans = changedSpans(tr.before, tr.doc, [tr]);
        const transfer = transferOf(tr);
        if (transfer?.kind === "cut") {
          recordCut(
            tr,
            transfer.cut,
            (f) => forEachInSpans(tr.before, spans.before, visits, f),
            (f) => forEachInSpans(tr.doc, spans.after, visits, f)
          );
        }
        if (value.spent) {
          const counts = countEveryBlock(tr.doc, visits);
          return { counts, read: value.read + visits.read, spent: false };
        }
        forEachInSpans(tr.before, spans.before, visits, (node) =>
          adjustCount(value.counts, node, -1)
        );
        forEachInSpans(tr.doc, spans.after, visits, (node) => adjustCount(value.counts, node, 1));
        value.spent = true;
        return { counts: value.counts, read: value.read + visits.read, spent: false };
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
      transformPasted: (slice, view, plain) =>
        transfers.transformPasted(slice, view, plain, pastedBlockIdKeeps(view)),
      transformCopied: (slice, view) => transfers.transformCopied(slice, view),
    },
    appendTransaction(transactions, oldState, newState) {
      if (!transactions.some((tr) => tr.docChanged)) return null;
      const before = blockIdsPluginKey.getState(oldState);
      const after = blockIdsPluginKey.getState(newState);
      if (before === undefined || after === undefined) return null;
      const visits: VisitCount = { read: after.read - before.read };
      if (transactions.some((tr) => isTheDocumentsOwn(tr) || tr.getMeta("document-load"))) {
        visitCounter?.(visits.read);
        return null;
      }
      const written = idsWritten(transactions);
      const undrawn = written.size > 0 && editorView !== null ? undrawnBlockIds(editorView) : null;
      const spans = changedSpans(oldState.doc, newState.doc, transactions);
      const arrival = transactions
        .map(transferOf)
        .find((transfer): transfer is Arrival => transfer !== undefined && transfer.kind !== "cut");
      const tr = newState.tr;
      let counts: ReadonlyMap<string, number> = after.counts;
      const joined =
        arrival?.kind === "paste"
          ? transfers.joinedIds(tr.doc, transactions, oldState.selection, counts, arrival)
          : new Map<number, string | null>();
      counts = restamped(tr, counts, joined);
      const keptAt = new Map<string, number>();
      for (const [pos, id] of joined) if (id !== null) keptAt.set(id, pos);
      const heldBefore = heldBeforeArrival(arrival, written, counts, (f) =>
        forEachInSpans(oldState.doc, spans.before, visits, f)
      );
      const keeper = holderAfter(oldState.doc, spans.before, transactions, visits);
      const missing = blocksNeedingIds(
        tr.doc,
        spans.after,
        counts,
        (id) => keptAt.get(id) ?? keeper(id),
        (id, here) => (written.has(id) && undrawn?.has(id) === true) || heldBefore(id, here),
        visits
      );
      visitCounter?.(visits.read);
      if (missing.length === 0 && !tr.docChanged) return null;
      for (const { pos, node } of missing) {
        tr.setNodeMarkup(
          pos,
          undefined,
          { ...node.attrs, [BLOCK_ID_ATTR]: mintBlockId() },
          node.marks
        );
      }
      tr.setMeta(blockIdsPluginKey, { stamped: missing.length, read: visits.read });
      return arrival?.kind === "paste" ? tr : tr.setMeta("addToHistory", false);
    },
  });
}

export const blockIdsPlugin = $prose(() => createBlockIdsPlugin());

const editorSchemas: Record<(typeof BLOCK_ID_NODES)[number], $NodeSchema<string>> = {
  code_block: codeBlockSchemaExt,
  frontmatter: frontmatterSchema,
  paragraph: paragraphSchema,
  heading: headingSchema,
  blockquote: blockquoteSchema,
  bullet_list: bulletListSchema,
  ordered_list: orderedListSchema,
  list_item: extendListItemSchemaForTask,
  hr: hrSchema,
  html: htmlSchema,
  table: tableSchema,
  table_header_row: tableHeaderRowSchema,
  table_row: tableRowSchema,
  table_cell: tableCellSchema,
  table_header: tableHeaderSchema,
  footnote_definition: footnoteDefinitionSchema,
};

export const blockIdPlugins = [
  ...BLOCK_ID_NODES.map((name) =>
    editorSchemas[name].extendSchema((prev) => (ctx: Ctx) => withBlockIdSpec(prev(ctx)))
  ),
  blockIdsPlugin,
].flat();
