import type { Ctx } from "@milkdown/kit/ctx";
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
import { decideClipboardBlockIds } from "../../clipboard-html";
import { fragmentDiff } from "../../fragment-diff";
import { codeBlockSchemaExt, frontmatterSchema } from "../../milkdown-plugins";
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

function identifiedIds(fragment: Fragment): string[] {
  const ids: string[] = [];
  fragment.descendants((node) => {
    const id = isIdentifiedBlock(node) ? blockIdOf(node) : null;
    if (id !== null) ids.push(id);
    return true;
  });
  return ids;
}

const removedByCuts = new WeakMap<OpenCut, ReadonlyMap<string, ReadonlySet<number>>>();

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

function openedNodes(content: Fragment, openStart: number): ProseMirrorNode[] {
  const nodes: ProseMirrorNode[] = [];
  let node = content.firstChild;
  for (let depth = 1; depth <= openStart && node !== null; depth += 1) {
    nodes.unshift(node);
    node = node.firstChild;
  }
  return nodes;
}

export function createBlockIdsPlugin(): Plugin<BlockIdCounts> {
  let editorView: EditorView | null = null;
  let decided: { arrival: Arrival | null; raw: string; result: string } | null = null;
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
