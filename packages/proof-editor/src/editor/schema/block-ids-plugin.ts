import type { Ctx } from "@milkdown/kit/ctx";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { AttrStep, Mapping, type Step } from "@milkdown/kit/prose/transform";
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
import { ySyncPluginKey } from "y-prosemirror";
import { fragmentDiff } from "../../fragment-diff";
import { codeBlockSchemaExt, frontmatterSchema } from "../../milkdown-plugins";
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
  if (transactions.some(isRemote)) return diffSpans(before, after);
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
    if (id === null || (counts.get(id) ?? 0) < 2 || kept.has(id)) continue;
    if ((counts.get(id) ?? 0) > (here.get(id) ?? 0)) {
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

function holderAfter(
  before: ProseMirrorNode,
  spans: readonly Span[],
  transactions: readonly Transaction[],
  visits: VisitCount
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

export function isRemote(tr: Transaction): boolean {
  const meta = tr.getMeta(ySyncPluginKey) as { isChangeOrigin?: boolean } | undefined;
  return meta?.isChangeOrigin === true;
}

export function createBlockIdsPlugin(): Plugin<BlockIdCounts> {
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
        if (value.spent) {
          const counts = countEveryBlock(tr.doc, visits);
          return { counts, read: value.read + visits.read, spent: false };
        }
        const spans = changedSpans(tr.before, tr.doc, [tr]);
        forEachInSpans(tr.before, spans.before, visits, (node) =>
          adjustCount(value.counts, node, -1)
        );
        forEachInSpans(tr.doc, spans.after, visits, (node) => adjustCount(value.counts, node, 1));
        value.spent = true;
        return { counts: value.counts, read: value.read + visits.read, spent: false };
      },
    },
    appendTransaction(transactions, oldState, newState) {
      if (!transactions.some((tr) => tr.docChanged)) return null;
      const before = blockIdsPluginKey.getState(oldState);
      const after = blockIdsPluginKey.getState(newState);
      if (before === undefined || after === undefined) return null;
      const visits: VisitCount = { read: after.read - before.read };
      if (transactions.some((tr) => isRemote(tr) || tr.getMeta("document-load"))) {
        visitCounter?.(visits.read);
        return null;
      }
      const spans = changedSpans(oldState.doc, newState.doc, transactions);
      const keeper = holderAfter(oldState.doc, spans.before, transactions, visits);
      const missing = blocksNeedingIds(newState.doc, spans.after, after.counts, keeper, visits);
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
