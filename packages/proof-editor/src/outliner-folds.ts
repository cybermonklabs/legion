import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import type { Node } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  type EditorState,
  NodeSelection,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping, StepMap } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { blockIdOf } from "./editor/schema/block-ids";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { fragmentDiff, isInlineChange } from "./fragment-diff";
import { firstChildRow, outlineRowAt, ownsOutlineRows } from "./outliner-row-types";
import { hasOutlineRows } from "./outliner-rows";
import {
  hasSection,
  itemAt,
  type OutlineNode,
  type SiblingView,
  sectionEnd,
} from "./outliner-structure";
import { type ZoomRange, zoomActive, zoomedRange, zoomKeepsRow } from "./outliner-zoom";
import { BUILD_BATCH_META, domObserverOf } from "./progressive-build";
import { selectedRows, setRowSelection } from "./row-selection";
import { syncSkipsViewState } from "./sync-view-states";

interface FoldRange {
  from: number;
  to: number;
}

interface FoldState {
  folds: ReadonlyMap<number, ReadonlySet<string> | undefined>;
  ends: ReadonlyMap<number, number>;
  decorations: FoldDecorations;
  pending: ReadonlySet<string>;
}

export type CapturedFolds = ReadonlyMap<string, ReadonlySet<string> | undefined>;

export interface OutlineFoldStore {
  read(): ReadonlySet<string>;
  keep(folded: readonly string[], opened: readonly string[]): void;
}

type FoldChange =
  | { toggle: number }
  | { reveal: number }
  | { restore: FoldState["folds"]; pending?: ReadonlySet<string> }
  | { finish: true };
const noPendingFolds: ReadonlySet<string> = new Set();
export const outlineFoldsKey = new PluginKey<FoldState>("outline-folds");
const readerFoldStores = new WeakMap<EditorView, OutlineFoldStore>();

function firstFoldedChild(node: Node, outlined: boolean): number | undefined {
  if (outlined) return ownsOutlineRows(node) ? firstChildRow(node) : undefined;
  return node.type.name === "list_item" ? 1 : undefined;
}

export function canFold(doc: Node, pos: number, outlined = false): boolean {
  const node = doc.nodeAt(pos);
  if (!node) return false;
  const first = firstFoldedChild(node, outlined);
  return first === undefined ? hasSection(doc, pos) : node.childCount > first;
}

export function foldRange(doc: Node, pos: number, outlined = false): FoldRange | undefined {
  const node = doc.nodeAt(pos);
  if (!node || !canFold(doc, pos, outlined)) return undefined;
  const first = firstFoldedChild(node, outlined);
  if (first !== undefined) {
    const firstSize = first === 0 ? 0 : node.child(0).nodeSize;
    return { from: pos + 1 + firstSize, to: pos + node.nodeSize - 1 };
  }
  return { from: pos + node.nodeSize, to: sectionEnd(doc, pos) };
}

function sectionBlocks(doc: Node, pos: number, end = sectionEnd(doc, pos)): OutlineNode[] {
  const $pos = doc.resolve(pos);
  const blocks: OutlineNode[] = [];
  let at = pos + ($pos.nodeAfter?.nodeSize ?? 0);
  for (let index = $pos.index() + 1; at < end; index++) {
    const node = $pos.parent.child(index);
    blocks.push({ node, pos: at });
    at += node.nodeSize;
  }
  return blocks;
}

function hiddenBlocks(
  doc: Node,
  pos: number,
  held: ReadonlySet<string> | undefined,
  outlined: boolean,
  end?: number
): OutlineNode[] {
  const node = doc.nodeAt(pos);
  if (node?.type.name === "heading") {
    if (!held) return [];
    return sectionBlocks(doc, pos, end).filter((block) => {
      const id = blockIdOf(block.node);
      return id !== null && held.has(id);
    });
  }
  const blocks: OutlineNode[] = [];
  const first = node === null ? undefined : firstFoldedChild(node, outlined);
  if (node && first !== undefined) {
    node.forEach((child, offset, index) => {
      if (index >= first) blocks.push({ node: child, pos: pos + 1 + offset });
    });
  }
  return blocks;
}

function foldEnd(doc: Node, pos: number, outlined: boolean): number {
  const node = doc.nodeAt(pos);
  return node && firstFoldedChild(node, outlined) !== undefined
    ? pos + node.nodeSize - 1
    : sectionEnd(doc, pos);
}

function outsideEveryFold(ends: ReadonlyMap<number, number>, from: number, to: number): boolean {
  for (const [pos, end] of ends) if (to > pos && from <= end) return false;
  return true;
}

function changedSpan(before: Node, after: Node): FoldRange | undefined {
  const from = before.content.findDiffStart(after.content);
  if (from === null) return undefined;
  const end = before.content.findDiffEnd(after.content);
  return { from, to: Math.max(from, end?.a ?? from) };
}

function reaches(doc: Node, pos: number, span: FoldRange, outlined: boolean): boolean {
  if (span.to < pos) return false;
  const range = foldRange(doc, pos, outlined);
  return range !== undefined && span.from <= range.to;
}

function idsInside(doc: Node, pos: number, outlined: boolean): (string | null)[] {
  const blocks =
    doc.nodeAt(pos)?.type.name === "heading"
      ? sectionBlocks(doc, pos)
      : hiddenBlocks(doc, pos, undefined, outlined);
  const ids: (string | null)[] = [];
  for (const block of blocks) {
    ids.push(blockIdOf(block.node));
    block.node.descendants((node) => {
      if (!node.isBlock) return false;
      ids.push(blockIdOf(node));
      return !node.isTextblock;
    });
  }
  return ids;
}

function changedInside(
  before: Node,
  was: number,
  after: Node,
  pos: number,
  outlined: boolean
): boolean {
  const had = idsInside(before, was, outlined);
  const has = idsInside(after, pos, outlined);
  const known = new Set(had);
  return has.length !== had.length || has.some((id) => !known.has(id));
}

function onlyHeadingLevelsChanged(before: Node, after: Node): boolean {
  if (before === after) return true;
  if (before.type.name === "heading" && before.type === after.type) {
    return before.type
      .create({ ...before.attrs, level: after.attrs.level }, before.content, before.marks)
      .eq(after);
  }
  if (before.isLeaf) return before.eq(after);
  if (!before.sameMarkup(after) || before.childCount !== after.childCount) return false;
  for (let index = 0; index < before.childCount; index++) {
    if (!onlyHeadingLevelsChanged(before.child(index), after.child(index))) return false;
  }
  return true;
}

const hiddenAttrs = { hidden: "until-found", [OUTLINE_HIDDEN_ATTR]: "" };

type DecorationTree = readonly (number | DecorationSet)[];

const BaseDecorationSet = DecorationSet as unknown as new (
  local: readonly Decoration[],
  children: DecorationTree
) => DecorationSet;

function treeOf(set: DecorationSet): DecorationTree {
  const withTree = set as unknown as { readonly children: DecorationTree };
  return withTree.children;
}

function byPosition(a: Decoration, b: Decoration): number {
  return a.from - b.from || a.to - b.to;
}

function firstAfter(sorted: readonly Decoration[], pos: number, edge: "from" | "to"): number {
  let low = 0;
  let high = sorted.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if (sorted[middle][edge] > pos) high = middle;
    else low = middle + 1;
  }
  return low;
}

function topLevelBlocks(doc: Node): Map<number, number> {
  const blocks = new Map<number, number>();
  doc.forEach((node, offset) => {
    blocks.set(offset, offset + node.nodeSize);
  });
  return blocks;
}

class FoldDecorations extends BaseDecorationSet {
  constructor(
    readonly top: readonly Decoration[],
    readonly nested: DecorationSet
  ) {
    super(top, treeOf(nested));
  }

  override forChild(offset: number, node: Node) {
    return this.nested.forChild(offset, node);
  }

  override map(
    mapping: Mapping,
    doc: Node,
    options?: Parameters<DecorationSet["map"]>[2]
  ): FoldDecorations {
    const blocks = topLevelBlocks(doc);
    const top: Decoration[] = [];
    for (const decoration of this.top) {
      const from = mapping.mapResult(decoration.from, 1);
      const to = mapping.mapResult(decoration.to, -1);
      if (!from.deleted && !to.deleted && blocks.get(from.pos) === to.pos)
        top.push(Decoration.node(from.pos, to.pos, hiddenAttrs));
      else options?.onRemove?.(decoration.spec);
    }
    let nested = this.nested.map(mapping, doc, options);
    const lifted = nested.find().filter((hidden) => blocks.get(hidden.from) === hidden.to);
    if (lifted.length > 0) {
      top.push(...lifted);
      nested = nested.remove(lifted);
    }
    return new FoldDecorations(top.sort(byPosition), nested);
  }

  mapAround(mapping: Mapping, from: number, doc: Node): FoldDecorations {
    const first = firstAfter(this.top, from, "to");
    const nestedMoves = this.nested.find(from).length > 0;
    if (first === this.top.length && !nestedMoves) return this;
    const top = this.top.slice(0, first);
    for (let index = first; index < this.top.length; index++) {
      const decoration = this.top[index];
      const start = mapping.mapResult(decoration.from, 1);
      const end = mapping.mapResult(decoration.to, -1);
      if (!start.deleted && !end.deleted && start.pos < end.pos)
        top.push(Decoration.node(start.pos, end.pos, hiddenAttrs));
    }
    return new FoldDecorations(top, nestedMoves ? this.nested.map(mapping, doc) : this.nested);
  }

  hides(pos: number): boolean {
    const last = firstAfter(this.top, pos, "from") - 1;
    if (last >= 0 && pos < this.top[last].to) return true;
    return this.nested.find(pos, pos).some((decoration) => pos < decoration.to);
  }
}

const noHiddenBlocks = new FoldDecorations([], DecorationSet.empty);

function foldDecorations(doc: Node, hidden: readonly (readonly OutlineNode[])[]): FoldDecorations {
  const blocks = topLevelBlocks(doc);
  const top: Decoration[] = [];
  const deeper: Decoration[] = [];
  for (const fold of hidden) {
    for (const { node, pos } of fold) {
      const decoration = Decoration.node(pos, pos + node.nodeSize, hiddenAttrs);
      (blocks.has(pos) ? top : deeper).push(decoration);
    }
  }
  return new FoldDecorations(top.sort(byPosition), DecorationSet.create(doc, deeper));
}

function keptFolds(tr: Transaction, previous: FoldState, before: Node): FoldState | undefined {
  const after = tr.doc;
  let kept = previous;
  const diff = tr.docChanged ? fragmentDiff(before.content, after.content) : null;
  if (diff !== null) {
    const { start: from, endA: to, endB: toAfter } = diff;
    const inline = isInlineChange(before, after, from, to, toAfter);
    if (!inline && !outsideEveryFold(previous.ends, from, to)) return undefined;
    let moves = false;
    for (const at of previous.ends.values()) moves ||= at > from;
    if (moves) {
      const mapping = new Mapping([new StepMap([from, to - from, toAfter - from])]);
      const folds = new Map<number, ReadonlySet<string> | undefined>();
      for (const [pos, holds] of previous.folds) folds.set(mapping.map(pos), holds);
      const ends = new Map<number, number>();
      for (const [pos, at] of previous.ends) ends.set(mapping.map(pos), mapping.map(at));
      kept = {
        ...previous,
        folds,
        ends,
        decorations: previous.decorations.mapAround(mapping, from, after),
      };
    }
  }
  const caret = tr.selection.empty ? tr.selection.from : undefined;
  if (caret !== undefined && kept.decorations.hides(caret)) return undefined;
  return kept;
}

function grownByBatch(
  tr: Transaction,
  folds: FoldState["folds"],
  before: Node
): FoldState["folds"] | undefined {
  const start = before.content.size;
  let grown: Map<number, ReadonlySet<string> | undefined> | undefined;
  for (const [pos, holds] of folds) {
    if (!holds) continue;
    const end = sectionEnd(tr.doc, pos);
    if (end <= start) continue;
    const joined = new Set(holds);
    for (let index = before.childCount, at = start; at < end; index++) {
      const block = tr.doc.child(index);
      const id = blockIdOf(block);
      if (id) joined.add(id);
      at += block.nodeSize;
    }
    grown ??= new Map(folds);
    grown.set(pos, joined);
  }
  return grown;
}

const shownByZoom = new WeakMap<
  FoldState,
  {
    readonly row: number;
    readonly from: number;
    readonly to: number;
    readonly shown: DecorationSet;
  }
>();

function zoomOpening(zoom: ZoomRange | undefined, fold: number): ZoomRange | undefined {
  return zoom !== undefined && (fold === zoom.row || fold < zoom.from) ? zoom : undefined;
}

function zoomOpens(zoom: ZoomRange | undefined, fold: number, from: number, to: number): boolean {
  const opening = zoomOpening(zoom, fold);
  return opening !== undefined && from < opening.to && to > opening.from;
}

function shownFolds(state: EditorState): DecorationSet {
  const folds = outlineFoldsKey.getState(state);
  if (folds === undefined) return DecorationSet.empty;
  const zoom = zoomedRange(state);
  if (zoom === undefined) return folds.decorations;
  const cached = shownByZoom.get(folds);
  if (cached?.row === zoom.row && cached.from === zoom.from && cached.to === zoom.to)
    return cached.shown;
  let opened = false;
  const hidden: OutlineNode[][] = [];
  const outlined = hasOutlineRows(state);
  for (const [pos, holds] of folds.folds) {
    const end = folds.ends.get(pos) ?? foldEnd(state.doc, pos, outlined);
    const blocks = hiddenBlocks(state.doc, pos, holds, outlined, end);
    const kept = blocks.filter(
      (block) => !zoomOpens(zoom, pos, block.pos, block.pos + block.node.nodeSize)
    );
    opened ||= kept.length !== blocks.length;
    hidden.push(kept);
  }
  const shown = opened ? foldDecorations(state.doc, hidden) : folds.decorations;
  shownByZoom.set(folds, { row: zoom.row, from: zoom.from, to: zoom.to, shown });
  return shown;
}

export function foldHides(state: EditorState, pos: number): boolean {
  const shown = shownFolds(state);
  if (shown instanceof FoldDecorations) return shown.hides(pos);
  return shown.find(pos, pos).some((hidden) => hidden.from <= pos && pos < hidden.to);
}

export function visibleSiblings(state: EditorState): SiblingView {
  const folds = outlineFoldsKey.getState(state)?.folds;
  const zoom = zoomedRange(state);
  const hidden = new Set<number>();
  for (const [fold, holds] of folds ?? []) {
    if (!holds) continue;
    for (const block of hiddenBlocks(state.doc, fold, holds, hasOutlineRows(state))) {
      if (!zoomOpens(zoom, fold, block.pos, block.pos + block.node.nodeSize)) hidden.add(block.pos);
    }
  }
  return { hidden: (pos) => hidden.has(pos), folded: (pos) => folds?.has(pos) ?? false };
}

export function captureFolds(state: EditorState): CapturedFolds {
  const captured = new Map<string, ReadonlySet<string> | undefined>();
  for (const [pos, holds] of outlineFoldsKey.getState(state)?.folds ?? []) {
    const node = state.doc.nodeAt(pos);
    const id = node && blockIdOf(node);
    if (id) captured.set(id, holds);
  }
  return captured;
}

function sectionBlockIds(
  doc: Node,
  pos: number,
  requireIds = false
): ReadonlySet<string> | undefined {
  if (doc.nodeAt(pos)?.type.name !== "heading") return undefined;
  const ids = new Set<string>();
  for (const { node } of sectionBlocks(doc, pos)) {
    const id = blockIdOf(node);
    if (id) ids.add(id);
    else if (requireIds) return undefined;
  }
  return ids;
}

function addReaderFolds(
  doc: Node,
  from: number,
  held: ReadonlySet<string>,
  folds: Map<number, ReadonlySet<string> | undefined>
): ReadonlySet<string> {
  let pending: Set<string> | undefined;
  doc.nodesBetween(from, doc.content.size, (node, pos) => {
    const id = blockIdOf(node);
    if (id && (pending ?? held).has(id) && canFold(doc, pos, true)) {
      const holds = sectionBlockIds(doc, pos, true);
      if (node.type.name === "heading" && holds === undefined) return true;
      folds.set(pos, holds);
      pending ??= new Set(held);
      pending.delete(id);
    }
    return (pending ?? held).size > 0;
  });
  return pending ?? held;
}

function selectionTouchesFold(selection: Selection, { from, to }: FoldRange): boolean {
  if (selection instanceof AllSelection) return false;
  if (selection.empty || selection instanceof NodeSelection)
    return selection.from >= from && selection.from < to;
  return selection.from < to && selection.to > from;
}

function visibleTextNear(
  doc: Node,
  from: number,
  direction: -1 | 1,
  hides: (pos: number) => boolean
): Selection | null {
  let next = Selection.findFrom(doc.resolve(from), direction, true);
  while (next instanceof TextSelection && hides(next.from)) {
    const boundary = direction === 1 ? next.$from.after() : next.$from.before();
    next = Selection.findFrom(doc.resolve(boundary), direction, true);
  }
  return next;
}

function selectionOnFold(
  doc: Node,
  pos: number,
  node: Node,
  endOfRow: boolean,
  hides: (pos: number) => boolean
): Selection {
  if (node.isTextblock)
    return TextSelection.create(doc, pos + 1 + (endOfRow ? node.content.size : 0));
  if (firstChildRow(node) > 0 && node.firstChild)
    return TextSelection.create(doc, pos + 2 + (endOfRow ? node.firstChild.content.size : 0));
  const after = pos + node.nodeSize;
  return (
    visibleTextNear(doc, after, 1, hides) ??
    visibleTextNear(doc, pos, -1, hides) ??
    new GapCursor(doc.resolve(hides(after) ? doc.content.size : after))
  );
}

export function attachReaderFolds(
  view: EditorView,
  store: OutlineFoldStore,
  held: ReadonlySet<string>
): () => void {
  readerFoldStores.set(view, store);
  if (held.size > 0) {
    const tr = view.state.tr;
    const restore = new Map<number, ReadonlySet<string> | undefined>();
    const pending = addReaderFolds(tr.doc, 0, held, restore);
    for (const pos of restore.keys()) {
      const node = tr.doc.nodeAt(pos);
      const range = foldRange(tr.doc, pos, true);
      if (node && range && selectionTouchesFold(tr.selection, range)) {
        const hidden = foldDecorations(
          tr.doc,
          [...restore].map(([at, holds]) => hiddenBlocks(tr.doc, at, holds, true))
        );
        tr.setSelection(selectionOnFold(tr.doc, pos, node, false, (at) => hidden.hides(at)));
        break;
      }
    }
    view.dispatch(
      tr
        .setMeta(outlineFoldsKey, { restore, pending } satisfies FoldChange)
        .setMeta("addToHistory", false)
    );
  }
  return () => {
    if (view.isDestroyed || held.size === 0) return;
    if (outlineFoldsKey.getState(view.state)?.pending.size) {
      view.dispatch(
        view.state.tr
          .setMeta(outlineFoldsKey, { finish: true } satisfies FoldChange)
          .setMeta("addToHistory", false)
      );
    }
  };
}

export function restoreFolds(view: EditorView, captured: CapturedFolds): void {
  if (captured.size === 0) return;
  const restore = new Map<number, ReadonlySet<string> | undefined>();
  view.state.doc.descendants((node, pos) => {
    const id = blockIdOf(node);
    if (id && captured.has(id)) restore.set(pos, captured.get(id));
  });
  setFolds(view, restore);
}

function setFolds(view: EditorView, restore: FoldState["folds"]): void {
  view.dispatch(
    view.state.tr
      .setMeta(outlineFoldsKey, { restore } satisfies FoldChange)
      .setMeta("addToHistory", false)
  );
}

export function changeRowFolds(
  view: EditorView,
  positions: readonly number[],
  folded: boolean,
  clear = false
): void {
  const { state } = view;
  const previous = outlineFoldsKey.getState(state);
  if (!previous) return;
  const store = readerFoldStores.get(view);
  if (clear) {
    const opened = store ? [...store.read()] : [];
    view.dispatch(
      state.tr
        .setMeta(outlineFoldsKey, {
          restore: new Map(),
          pending: noPendingFolds,
        } satisfies FoldChange)
        .setMeta("addToHistory", false)
    );
    if (opened.length) store?.keep([], opened);
    return;
  }
  const restore = new Map(previous.folds);
  for (const pos of positions) {
    if (!folded) restore.delete(pos);
    else if (!restore.has(pos) && canFold(state.doc, pos, true))
      restore.set(pos, sectionBlockIds(state.doc, pos));
  }
  if (restore.size !== previous.folds.size) setFolds(view, restore);
  if (!store) return;
  const saved = store.read();
  const added: string[] = [];
  const removed: string[] = [];
  for (const pos of positions) {
    if (folded && !restore.has(pos)) continue;
    const node = state.doc.nodeAt(pos);
    const id = node && blockIdOf(node);
    if (id && saved.has(id) !== folded) (folded ? added : removed).push(id);
  }
  if (added.length || removed.length) store.keep(added, removed);
}

export function revealFoldsAt(view: EditorView, element: Element): void {
  if (!element.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return;
  const pos = view.posAtDOM(element, 0);
  view.dispatch(
    view.state.tr
      .setMeta(outlineFoldsKey, { reveal: pos } satisfies FoldChange)
      .setMeta("addToHistory", false)
  );
}

export function coordsOutsideFolds(
  view: EditorView,
  pos: number
): { top: number; bottom: number; left: number; right: number } {
  const { node } = view.domAtPos(pos);
  const element = node.nodeType === 1 ? (node as Element) : node.parentElement;
  if (!element?.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return view.coordsAtPos(pos);
  const { top, bottom, left, right } = foldAnchor(element).getBoundingClientRect();
  return { top, bottom, left, right };
}

export function toggleFold(
  view: EditorView,
  pos: number,
  { endOfRow = false }: { endOfRow?: boolean } = {}
): boolean {
  if (view.isDestroyed) return false;
  const outlined = hasOutlineRows(view.state);
  const range = foldRange(view.state.doc, pos, outlined);
  if (!range) return false;
  const tr = view.state.tr;
  const node = tr.doc.nodeAt(pos);
  const previous = outlineFoldsKey.getState(view.state);
  const wasFolded = previous?.folds.has(pos) ?? false;
  const inside = endOfRow
    ? selectionTouchesFold(tr.selection, range)
    : tr.selection.from >= range.from && tr.selection.from < range.to;
  if (!wasFolded && inside && node)
    tr.setSelection(
      outlined
        ? selectionOnFold(
            tr.doc,
            pos,
            node,
            endOfRow,
            (at) => previous?.decorations.hides(at) ?? false
          )
        : TextSelection.near(tr.doc.resolve(pos + 1))
    );
  view.dispatch(
    tr.setMeta(outlineFoldsKey, { toggle: pos } satisfies FoldChange).setMeta("addToHistory", false)
  );
  const id = node && blockIdOf(node);
  const folded = outlineFoldsKey.getState(view.state)?.folds.has(pos) ?? false;
  if (id && wasFolded !== folded)
    readerFoldStores.get(view)?.keep(folded ? [id] : [], folded ? [] : [id]);
  return true;
}

export function foldAtSelection(state: EditorState, outlined = false): number | undefined {
  const { $from } = state.selection;
  if (!outlined) {
    if (foldRange(state.doc, state.selection.from)) return state.selection.from;
    if ($from.parent.type.name === "heading") return $from.before();
  } else {
    const row = outlineRowAt($from, state.selection instanceof NodeSelection);
    if (row && canFold(state.doc, row.pos, true)) return row.pos;
    if (row?.node.type.name !== "paragraph") return undefined;
  }
  const item = itemAt($from);
  if (item && canFold(state.doc, item.pos, outlined)) return item.pos;
  return undefined;
}

function drawWholeSelectionAtText(view: EditorView): void {
  const { doc, selection } = view.state;
  if (!(selection instanceof AllSelection) || !outlineFoldsKey.getState(view.state)?.folds.size)
    return;
  if (!view.hasFocus()) return;
  const page = (view.root as Document).getSelection?.() ?? document.getSelection();
  if (!page || (page.anchorNode !== view.dom && page.focusNode !== view.dom)) return;
  const start = view.domAtPos(Selection.atStart(doc).from);
  const end = view.domAtPos(Selection.atEnd(doc).to);
  if (start.node === view.dom || end.node === view.dom) return;
  const observer = domObserverOf(view);
  observer.disconnectSelection();
  page.setBaseAndExtent(start.node, start.offset, end.node, end.offset);
  observer.setCurSelection();
  observer.connectSelection();
}

export const outlinerFoldsPlugin = $prose(
  () =>
    new Plugin<FoldState>({
      key: outlineFoldsKey,
      state: {
        init: () => ({
          folds: new Map(),
          ends: new Map(),
          decorations: noHiddenBlocks,
          pending: noPendingFolds,
        }),
        apply(tr, previous, oldState, newState) {
          const change = tr.getMeta(outlineFoldsKey) as FoldChange | undefined;
          if (!tr.docChanged && !tr.selectionSet && !change) return previous;
          const batch = !change && tr.getMeta(BUILD_BATCH_META) === true;
          const finishing = change !== undefined && "finish" in change;
          const retryPending = previous.pending.size > 0 && (tr.docChanged || finishing);
          if (previous.folds.size === 0 && !change && !retryPending) return previous;
          const grown = batch ? grownByBatch(tr, previous.folds, oldState.doc) : undefined;
          if (batch && !grown && !retryPending) return previous;
          const carried =
            change || batch || retryPending ? undefined : keptFolds(tr, previous, oldState.doc);
          if (carried) return carried;
          const outlined = hasOutlineRows(oldState);
          const restoring = change && "restore" in change ? change.restore : undefined;
          const folds = new Map<number, ReadonlySet<string> | undefined>(restoring);
          let pending =
            change && "restore" in change ? (change.pending ?? previous.pending) : previous.pending;
          const missing = new Map<string, ReadonlySet<string> | undefined>();
          const sync = tr.getMeta(ySyncPluginKey) as
            | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
            | undefined;
          const span =
            tr.docChanged && !batch && sync?.isChangeOrigin && !sync.isUndoRedoOperation
              ? changedSpan(oldState.doc, tr.doc)
              : undefined;
          const touched = new Map<string, number>();
          const headingsBefore = new Map<string, { level: number; end: number | undefined }>();
          const checkOutlineLevels = tr.docChanged && !batch && outlined;
          let levelsOnly: boolean | undefined;
          const changedOnlyLevels = () =>
            (levelsOnly ??= onlyHeadingLevelsChanged(oldState.doc, tr.doc));
          for (const [pos, holds] of grown ?? previous.folds) {
            if (restoring) break;
            const mapped = tr.mapping.mapResult(pos, 1);
            const at = mapped.pos;
            const node = oldState.doc.nodeAt(pos);
            const id = node && blockIdOf(node);
            if (id && span && reaches(oldState.doc, pos, span, outlined)) touched.set(id, pos);
            if (id && checkOutlineLevels && node?.type.name === "heading")
              headingsBefore.set(id, { level: node.attrs.level, end: previous.ends.get(pos) });
            const now = tr.doc.nodeAt(at);
            if (node && id && (mapped.deletedAcross || now === null || blockIdOf(now) !== id))
              missing.set(id, holds);
            else if (!mapped.deletedAcross) folds.set(at, holds);
          }
          if (missing.size > 0) {
            tr.doc.descendants((node, pos) => {
              const id = blockIdOf(node);
              if (id !== null && missing.has(id)) {
                folds.set(pos, missing.get(id));
                missing.delete(id);
              }
              return missing.size > 0;
            });
          }
          if (retryPending) {
            const last = oldState.doc.lastChild;
            const from = batch
              ? oldState.doc.content.size - (last?.type.name === "heading" ? last.nodeSize : 0)
              : 0;
            pending = addReaderFolds(tr.doc, from, pending, folds);
            if (finishing) pending = noPendingFolds;
            if (batch && !grown && pending === previous.pending) return previous;
          }
          if (change && "toggle" in change) {
            if (folds.has(change.toggle)) folds.delete(change.toggle);
            else folds.set(change.toggle, sectionBlockIds(tr.doc, change.toggle));
          }
          const reveal = change && "reveal" in change ? change.reveal : undefined;
          const caret =
            !zoomActive(newState) &&
            !zoomActive(oldState) &&
            tr.selection.empty &&
            (tr.selectionSet || tr.docChanged || restoring || finishing)
              ? tr.selection.from
              : undefined;
          const kept = new Map<number, ReadonlySet<string> | undefined>();
          const ends = new Map<number, number>();
          const hidden: OutlineNode[][] = [];
          for (const [pos, held] of folds) {
            const node = tr.doc.nodeAt(pos);
            const id = node && blockIdOf(node);
            const was = id === null ? undefined : touched.get(id);
            const before = id === null ? undefined : headingsBefore.get(id);
            const end = foldEnd(tr.doc, pos, outlined);
            const levelChanged = before !== undefined && node?.attrs.level !== before.level;
            const boundaryChanged = before?.end !== undefined && before.end !== end;
            const refresh = (levelChanged || boundaryChanged) && changedOnlyLevels();
            const holds = refresh ? sectionBlockIds(tr.doc, pos) : held;
            const blocks = hiddenBlocks(tr.doc, pos, holds, outlined, end);
            if (blocks.length === 0) continue;
            if (
              (holds !== undefined && blocks.length !== holds.size) ||
              (was !== undefined &&
                !refresh &&
                changedInside(oldState.doc, was, tr.doc, pos, outlined)) ||
              blocks.some(
                ({ node, pos: at }) =>
                  (reveal !== undefined && reveal >= at && reveal < at + node.nodeSize) ||
                  (caret !== undefined && caret >= at && caret < at + node.nodeSize)
              )
            )
              continue;
            hidden.push(blocks);
            kept.set(pos, holds);
            ends.set(pos, end);
          }
          if (
            !tr.docChanged &&
            pending === previous.pending &&
            kept.size === previous.folds.size &&
            [...kept].every(
              ([pos, holds]) => previous.folds.has(pos) && previous.folds.get(pos) === holds
            )
          )
            return previous;
          return {
            folds: kept,
            ends,
            decorations: foldDecorations(tr.doc, hidden),
            pending,
          };
        },
      },
      appendTransaction(_transactions, oldState, state) {
        const folds = outlineFoldsKey.getState(state);
        if (!folds?.folds.size) return;
        const rows = selectedRows(state);
        const visible = rows.filter(({ pos }) => !foldHides(state, pos));
        const trimming = visible.length < rows.length;
        const zoomed = zoomActive(oldState) || zoomActive(state);
        if (trimming && (!zoomed || visible.length > 0))
          return setRowSelection(state.tr, visible).setMeta("addToHistory", false);
        if (!zoomed) return;
        const { anchor, head } = state.selection;
        const hidden = [head, anchor].find((pos) => foldHides(state, pos));
        if (hidden === undefined)
          return trimming
            ? setRowSelection(state.tr, visible).setMeta("addToHistory", false)
            : null;
        const hides = (pos: number) => foldHides(state, pos) || !zoomKeepsRow(state, pos);
        const zoom = zoomedRange(state);
        for (const [pos, holds] of folds.folds) {
          if (hides(pos)) continue;
          const blocks = hiddenBlocks(
            state.doc,
            pos,
            holds,
            hasOutlineRows(state),
            folds.ends.get(pos)
          );
          const hidesSelection = blocks.some(({ node, pos: at }) => {
            const end = at + node.nodeSize;
            return hidden >= at && hidden < end && !zoomOpens(zoom, pos, at, end);
          });
          if (!hidesSelection) continue;
          const node = state.doc.nodeAt(pos);
          if (node === null) continue;
          const selection = selectionOnFold(state.doc, pos, node, false, hides);
          if (!selection.eq(state.selection))
            return state.tr.setSelection(selection).setMeta("addToHistory", false);
        }
        if (trimming) return setRowSelection(state.tr, visible).setMeta("addToHistory", false);
      },
      view(view) {
        syncSkipsViewState(view, outlineFoldsKey);
        return {
          update(updated) {
            drawWholeSelectionAtText(updated);
          },
        };
      },
      props: {
        handleScrollToSelection(view) {
          if (!outlineFoldsKey.getState(view.state)?.folds.size) return false;
          const { selection } = view.state;
          const node =
            selection instanceof NodeSelection
              ? view.nodeDOM(selection.from)
              : view.domAtPos(selection.head).node;
          if (node === null) return false;
          const element = node.nodeType === 1 ? (node as Element) : node.parentElement;
          if (!element?.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return false;
          // otherwise make it to the head itself. At the fold's anchor it measures no hidden text.
          foldAnchor(element).scrollIntoView({ block: "nearest", inline: "nearest" });
          return true;
        },
        decorations: (state) => {
          const set = outlineFoldsKey.getState(state)?.decorations;
          return set && (set.top.length > 0 || set.nested !== DecorationSet.empty)
            ? shownFolds(state)
            : null;
        },
        handleDOMEvents: {
          beforematch(view, event) {
            const target = event.target as HTMLElement | null;
            const hidden = target?.closest?.(`[${OUTLINE_HIDDEN_ATTR}]`);
            if (!hidden) return false;
            const pos = view.posAtDOM(hidden, 0);
            view.dispatch(
              view.state.tr
                .setMeta(outlineFoldsKey, { reveal: pos } satisfies FoldChange)
                .setMeta("addToHistory", false)
            );
            return false;
          },
        },
      },
    })
);
