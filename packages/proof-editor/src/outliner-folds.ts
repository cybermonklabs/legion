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
import {
  hasSection,
  itemAt,
  type OutlineNode,
  type SiblingView,
  sectionEnd,
} from "./outliner-structure";
import { BUILD_BATCH_META, domObserverOf } from "./progressive-build";

interface FoldRange {
  from: number;
  to: number;
}

interface FoldState {
  /** Each of the reader's folds, by the position of its heading or list item. A heading's fold
   *  holds the blocks it hides, by ID: those its section held when it was folded, and those a
   *  batch of the document's build adds to the section later (`grownByBatch`). Any other block
   *  that enters the section later is never one of them, and the reader's own stays drawn. A
   *  change that takes a held block away opens the fold, and so does another reader's change
   *  that puts a block in the fold or takes one from it, at any depth. A list item's fold holds
   *  no IDs: it hides the item's blocks after its first paragraph. */
  folds: ReadonlyMap<number, ReadonlySet<string> | undefined>;
  /** Where each fold ends (`foldEnd`), by the fold's position: read wherever the full walk builds
   *  the state, and kept or mapped with the folds wherever a change keeps them (`keptFolds`,
   *  `grownByBatch`), so that whether a change lies outside every fold is read with no walk of a
   *  section. */
  ends: ReadonlyMap<number, number>;
  decorations: FoldDecorations;
}

/** The reader's folds as `captureFolds` takes them: by the block ID of each folded heading or
 *  list item, with the block IDs a heading's fold holds. */
export type CapturedFolds = ReadonlyMap<string, ReadonlySet<string> | undefined>;

/** A restore names each fold by position, with the block IDs a heading's fold holds. */
type FoldChange = { toggle: number } | { reveal: number } | { restore: FoldState["folds"] };
export const outlineFoldsKey = new PluginKey<FoldState>("outline-folds");
const guardedSyncViews = new WeakSet<Plugin>();

/** Whether the block at `pos` has blocks to fold, read from one sibling or the child count: a
 *  heading whose section holds more than the heading, or a list item with more than one child. */
export function canFold(doc: Node, pos: number): boolean {
  const node = doc.nodeAt(pos);
  return node?.type.name === "list_item" ? node.childCount > 1 : hasSection(doc, pos);
}

export function foldRange(doc: Node, pos: number): FoldRange | undefined {
  const node = doc.nodeAt(pos);
  if (!node || !canFold(doc, pos)) return undefined;
  if (node.type.name === "list_item")
    return { from: pos + 1 + node.child(0).nodeSize, to: pos + node.nodeSize - 1 };
  return { from: pos + node.nodeSize, to: sectionEnd(doc, pos) };
}

/** The siblings in the section of the heading at `pos`, which ends at `end`, with their
 *  positions. */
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

/** The blocks the fold at `pos` hides in `doc`: a list item's blocks after its first paragraph,
 *  and the siblings in a heading's section that `held` names. `end` is where the fold ends
 *  (`foldEnd`), where the caller has read it already. */
function hiddenBlocks(
  doc: Node,
  pos: number,
  held: ReadonlySet<string> | undefined,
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
  if (node?.type.name === "list_item") {
    node.forEach((child, offset) => {
      if (offset > 0) blocks.push({ node: child, pos: pos + 1 + offset });
    });
  }
  return blocks;
}

/** Where the fold at `pos` in `doc` ends, as `foldRange` reads it. A heading's section ends at the
 *  start of the block that ends it, the next heading of the same or a higher level among its
 *  siblings, or else at the end of its parent: the document's end for a heading at the top level,
 *  and the end of the block that holds a heading inside another block, a list item or a quote.
 *  A list item's fold ends at the end of the item's content. A block put in at the end joins
 *  the section or the item. */
function foldEnd(doc: Node, pos: number): number {
  const node = doc.nodeAt(pos);
  return node?.type.name === "list_item" ? pos + node.nodeSize - 1 : sectionEnd(doc, pos);
}

/** Whether the change that rewrote `from` to `to` of a document lies wholly outside every fold
 *  `ends` names, each by its position with its end (`foldEnd`): for each fold, the change ends
 *  at or before the fold's heading or list item, or starts after the fold's end. The documents
 *  agree outside the change, so each fold's heading or list item, every block of its section or
 *  item at any depth, and the block that ends its section stay as they were, at the same place
 *  or moved by the change's length. A change that starts at a fold's end can change the fold: a
 *  block put in there joins the section or the item, and a change to the heading there, such as
 *  a lower level, makes the section end elsewhere. The same test holds for a heading inside
 *  another block, whose section ends at the end of that block where no heading ends it. */
function outsideEveryFold(ends: ReadonlyMap<number, number>, from: number, to: number): boolean {
  for (const [pos, end] of ends) if (to > pos && from <= end) return false;
  return true;
}

/** The span of `before` that a change to `after` rewrote, from the first position where the two
 *  differ to the last; undefined where they do not differ. */
function changedSpan(before: Node, after: Node): FoldRange | undefined {
  const from = before.content.findDiffStart(after.content);
  if (from === null) return undefined;
  const end = before.content.findDiffEnd(after.content);
  return { from, to: Math.max(from, end?.a ?? from) };
}

/** Whether `span` of `doc` reaches the fold at `pos`: its heading's or list item's own line, a
 *  block it covers, or the edge after them, where a block can enter. */
function reaches(doc: Node, pos: number, span: FoldRange): boolean {
  if (span.to < pos) return false;
  const range = foldRange(doc, pos);
  return range !== undefined && span.from <= range.to;
}

/** The block IDs inside the fold at `pos` in `doc`, at any depth: each block of a heading's
 *  section, or of a list item after its first paragraph, and each block inside those. */
function idsInside(doc: Node, pos: number): (string | null)[] {
  const blocks =
    doc.nodeAt(pos)?.type.name === "heading"
      ? sectionBlocks(doc, pos)
      : hiddenBlocks(doc, pos, undefined);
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

/** Whether another reader's change from `before` to `after` put a block in, or took one from,
 *  the fold that stood at `was` in `before` and stands at `pos` in `after`: the block IDs inside
 *  it, at any depth, gained or lost one. Typing changes no block ID. */
function changedInside(before: Node, was: number, after: Node, pos: number): boolean {
  const had = idsInside(before, was);
  const has = idsInside(after, pos);
  const known = new Set(had);
  return has.length !== had.length || has.some((id) => !known.has(id));
}

/** The attributes of every hidden block, one object for all. The view compares a block's outer
 *  decorations by their attributes (`NodeType.eq`, through `sameOuterDeco`), so a hidden block
 *  that only moves keeps its drawn element untouched. Nothing reads the attribute's value. */
const hiddenAttrs = { hidden: "until-found", [OUTLINE_HIDDEN_ATTR]: "" };

/** A set's `children`, which prosemirror-view's typings leave out as `@internal`: for each child
 *  node that holds decorations, its start, its end and the set of the decorations inside it, in
 *  document order (`buildTree`, `dist/index.js:4561-4580` in prosemirror-view 1.42.3). */
type DecorationTree = readonly (number | DecorationSet)[];

/** prosemirror-view's own `DecorationSet` constructor, `new DecorationSet(local, children)`
 *  (`dist/index.js:4134`), which its typings leave out as `@internal`. `FoldDecorations` extends
 *  it, for the reasons its comment gives. */
const BaseDecorationSet = DecorationSet as unknown as new (
  local: readonly Decoration[],
  children: DecorationTree
) => DecorationSet;

/** The tree of `set`'s decorations below its own level, its `children`. */
function treeOf(set: DecorationSet): DecorationTree {
  // Every set has the field; the typings leave it out as `@internal`.
  const withTree = set as unknown as { readonly children: DecorationTree };
  return withTree.children;
}

/** Document order, as prosemirror-view sorts a set's decorations: by start, then by end. */
function byPosition(a: Decoration, b: Decoration): number {
  return a.from - b.from || a.to - b.to;
}

/** The index of the first of `sorted`, decorations of whole blocks in document order, none inside
 *  another, whose `edge` lies after `pos`; their length where none does. */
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

/** The end of each of `doc`'s top-level blocks, by its start, from one pass over them. */
function topLevelBlocks(doc: Node): Map<number, number> {
  const blocks = new Map<number, number>();
  doc.forEach((node, offset) => {
    blocks.set(offset, offset + node.nodeSize);
  });
  return blocks;
}

/**
 * The folds' decorations, one node decoration for each hidden block, which the view draws, and
 * this plugin builds and maps, in time linear in the blocks. prosemirror-view's own set takes time
 * that grows with the blocks times the decorations on its top level in three places: the view's
 * redraw asks `forChild` of each top-level block, which scans every decoration of the top level
 * (`dist/index.js:4281-4307`); `DecorationSet.create` scans every decoration for each block
 * (`takeSpansForNode`, `dist/index.js:4538-4549`); and `map` finds each decoration's block by a
 * walk from the document's start (`NodeType.valid`, `dist/index.js:4027-4030`). A large fold puts
 * thousands of decorations on the top level, and the reader pays for them on every keystroke.
 *
 * The set is built on prosemirror-view's `@internal` constructor because the view must take it
 * for a `DecorationSet`: `DecorationGroup.from` treats any other member as a group
 * (`dist/index.js:4417-4424`). Its own list, the base set's `local`, is `top`, and its children
 * are those of `nested`, an ordinary set that holds the decorations of deeper blocks, which are
 * few. So the base set holds each decoration where prosemirror-view's own set of the same blocks
 * holds it, and every base method that reads the set sees all of them, `find` and `eq` among
 * them. The view draws the document again only where its new decorations and its last ones
 * compare unequal (`NodeViewDesc.matchesNode`, `dist/index.js:1371-1373`), and the empty set it
 * takes once the last fold opens must not compare equal to a set that hides only deeper blocks.
 *
 * `nested.local` is always empty, so its children hold all of it: each decoration of a deeper
 * block lies strictly inside a top-level block, where `DecorationSet.create` and the nested set's
 * own `map` put it in that block's child (`buildTree`); `map` moves each one that comes to cover
 * a whole top-level block into `top`, and the change `mapAround` takes lifts no block to the top
 * level. `add` and `remove` are the base set's, which answer an ordinary set: nothing calls them.
 */
class FoldDecorations extends BaseDecorationSet {
  constructor(
    /** The decorations of the document's top-level hidden blocks, in document order. */
    readonly top: readonly Decoration[],
    /** The decorations of the hidden blocks below the top level. */
    readonly nested: DecorationSet
  ) {
    super(top, treeOf(nested));
  }

  /** The base set's answer, in time that does not grow with the top level: the base set's loop
   *  over its own list takes only inline decorations for a child (`dist/index.js:4293-4301`), and
   *  `top` holds node decorations alone, so a child's decorations are the nested set's. That set
   *  answers a leaf with the empty set, as the base set does. */
  override forChild(offset: number, node: Node) {
    return this.nested.forChild(offset, node);
  }

  /** This set through any change, as the base set maps it: each top-level decoration moves as
   *  `NodeType.map` moves it (`dist/index.js:4018-4026`) and stays where the new document has a
   *  top-level block exactly there, read from one pass over the top level in place of
   *  `NodeType.valid`. A hidden block the change lifts out of the nested set to the top level
   *  joins the top-level list. */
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

  /** This set through `mapping`, a change from `from` on that leaves every hidden block whole: one
   *  that rewrote only inline content inside one textblock, or one wholly outside every fold
   *  (`outsideEveryFold`). Each hidden block lies wholly before the rewritten span, wholly after
   *  it, or holds it inside one of its lines, and the documents agree outside that span, so the
   *  change moved no block's edge and took no top-level block off the top level. Each top-level
   *  decoration that ends at or before `from` stays the same object, and each later one moves as
   *  `NodeType.map` moves it, with no check of its block. The set itself comes back where no
   *  hidden block ends after `from`. */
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

  /** Whether `pos` lies inside a hidden block: one search of the top level, and the nested set. */
  hides(pos: number): boolean {
    const last = firstAfter(this.top, pos, "from") - 1;
    if (last >= 0 && pos < this.top[last].to) return true;
    return this.nested.find(pos, pos).some((decoration) => pos < decoration.to);
  }
}

const noHiddenBlocks = new FoldDecorations([], DecorationSet.empty);

/** The set that draws each of `hidden`, the blocks of each fold, hidden in `doc`: one pass over
 *  the document's top level tells its blocks from deeper ones. */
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

/** The folds after `tr`, a transaction without a fold change, where it cannot change the blocks
 *  any fold hides: a change of selection alone; a change, the reader's or another reader's, that
 *  rewrote only inline content inside one textblock (typing, a deletion inside a line, a mark)
 *  and so adds, removes and moves no block; or one that lies wholly outside every fold
 *  (`outsideEveryFold`), such as an Enter, a paste or a deletion among the blocks the reader
 *  sees. Each fold, its end and each hidden block keeps its place or moves with the change
 *  before it, mapped from the previous state with no walk of the document or of a section; where
 *  nothing moves, the previous state comes back. Undefined where the full walk must decide: any
 *  other change, and a caret inside a hidden block, which opens its fold. */
function keptFolds(tr: Transaction, previous: FoldState, before: Node): FoldState | undefined {
  const after = tr.doc;
  let kept = previous;
  const from = tr.docChanged ? before.content.findDiffStart(after.content) : null;
  const end = from === null ? null : before.content.findDiffEnd(after.content);
  if (from !== null && end !== null) {
    // Where the two ends overlap, a run repeated on both sides of the change, both move up by
    // the overlap, as ProseMirror's own document comparison does.
    const overlap = Math.max(from - Math.min(end.a, end.b), 0);
    const to = end.a + overlap;
    const toAfter = end.b + overlap;
    const $from = before.resolve(from);
    const $fromAfter = after.resolve(from);
    const inline =
      $from.parent.isTextblock &&
      $from.sameParent(before.resolve(to)) &&
      $fromAfter.parent.isTextblock &&
      $fromAfter.sameParent(after.resolve(toAfter)) &&
      blockIdOf($fromAfter.parent) === blockIdOf($from.parent);
    if (!inline && !outsideEveryFold(previous.ends, from, to)) return undefined;
    // Each fold, and each block it hides, lies before the fold's end, so a change after every
    // end moves nothing. Otherwise the change maps them by the documents' own difference, not by
    // `tr.mapping`: y-prosemirror writes another reader's change, and a local replace of the
    // whole document writes the reader's, as one step that maps every position as deleted. The
    // difference is exact for each position outside the rewritten span, where every fold, its
    // end and every hidden block's edge lies, so the one map serves the reader's own
    // transactions and the room's.
    let moves = false;
    for (const at of previous.ends.values()) moves ||= at > from;
    if (moves) {
      const mapping = new Mapping([new StepMap([from, to - from, toAfter - from])]);
      const folds = new Map<number, ReadonlySet<string> | undefined>();
      for (const [pos, holds] of previous.folds) folds.set(mapping.map(pos), holds);
      const ends = new Map<number, number>();
      for (const [pos, at] of previous.ends) ends.set(mapping.map(pos), mapping.map(at));
      kept = { folds, ends, decorations: previous.decorations.mapAround(mapping, from, after) };
    }
  }
  // A caret inside a hidden block opens its fold: the full walk applies that rule.
  const caret = tr.selection.empty ? tr.selection.from : undefined;
  if (caret !== undefined && kept.decorations.hides(caret)) return undefined;
  return kept;
}

/** The folds after `tr`, a batch of the document's build (`BUILD_BATCH_META`), which appends the
 *  document's next blocks after the last one built, from `before` to `tr.doc`, and moves no
 *  position before them. A batch is no reader's change and opens no fold: each heading's fold
 *  whose section it extends, up to the next heading of the same or a higher level, holds the
 *  batch's blocks in that section too, so they are hidden with it. A list item's fold, and a
 *  heading's inside another block, gains none, since a batch adds top-level blocks alone. The
 *  first batch finds no fold: the reader has nothing to fold before it. Undefined where no fold
 *  gains a block, so the batch changes no fold's hidden blocks. */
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

/** The siblings the reader sees in `state`, through which a move or a drop finds its neighbour and
 *  its landing place: among its siblings, a block is hidden where a heading's fold hides it, as
 *  the decorations draw it. A list item's fold hides the item's own blocks, never a sibling of the
 *  item, so a unit inside such a fold moves among its own siblings and keeps its depth. A position
 *  inside a hidden block is never asked about; it is no sibling of a block the reader sees. The
 *  call builds the lookup once, and each answer is one set or map read. */
export function visibleSiblings(state: EditorState): SiblingView {
  const folds = outlineFoldsKey.getState(state)?.folds;
  const hidden = new Set<number>();
  for (const [fold, holds] of folds ?? []) {
    // A list item's fold holds no IDs.
    if (!holds) continue;
    for (const block of hiddenBlocks(state.doc, fold, holds)) hidden.add(block.pos);
  }
  return { hidden: (pos) => hidden.has(pos), folded: (pos) => folds?.has(pos) ?? false };
}

/** The reader's folds in `state`, each by the block ID of its heading or list item, for
 *  `restoreFolds` to put back after a move. */
export function captureFolds(state: EditorState): CapturedFolds {
  const captured = new Map<string, ReadonlySet<string> | undefined>();
  for (const [pos, holds] of outlineFoldsKey.getState(state)?.folds ?? []) {
    const node = state.doc.nodeAt(pos);
    const id = node && blockIdOf(node);
    if (id) captured.set(id, holds);
  }
  return captured;
}

/** Puts back the folds `captureFolds` took, each at the position its heading or list item has now
 *  and with the blocks it held: a move's cut removes the fold anchors it carries, and opens each
 *  fold one of whose blocks it carries. The restore adds no document content and no undo step, and
 *  the caret rule applies to it, so no restored fold hides the caret. */
export function restoreFolds(view: EditorView, captured: CapturedFolds): void {
  if (captured.size === 0) return;
  const restore = new Map<number, ReadonlySet<string> | undefined>();
  view.state.doc.descendants((node, pos) => {
    const id = blockIdOf(node);
    if (id && captured.has(id)) restore.set(pos, captured.get(id));
  });
  view.dispatch(
    view.state.tr
      .setMeta(outlineFoldsKey, { restore } satisfies FoldChange)
      .setMeta("addToHistory", false)
  );
}

/** Opens every fold that hides `element`, including nested folds, without writing an undo step. */
export function revealFoldsAt(view: EditorView, element: Element): void {
  if (!element.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return;
  const pos = view.posAtDOM(element, 0);
  view.dispatch(
    view.state.tr
      .setMeta(outlineFoldsKey, { reveal: pos } satisfies FoldChange)
      .setMeta("addToHistory", false)
  );
}

/** The box of `pos` in `view`, as `view.coordsAtPos` gives it, except that a position a fold hides
 *  is measured at its fold (`foldAnchor`): `coordsAtPos` there would lay out the hidden content
 *  and answer a place the reader cannot see. */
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

export function toggleFold(view: EditorView, pos: number): boolean {
  if (view.isDestroyed) return false;
  const range = foldRange(view.state.doc, pos);
  if (!range) return false;
  const tr = view.state.tr;
  // A fold never leaves an editable caret inside the text it hides.
  if (
    !outlineFoldsKey.getState(view.state)?.folds.has(pos) &&
    view.state.selection.from >= range.from &&
    view.state.selection.from < range.to
  ) {
    const node = view.state.doc.nodeAt(pos);
    if (node) tr.setSelection(TextSelection.near(tr.doc.resolve(pos + 1)));
  }
  view.dispatch(
    tr.setMeta(outlineFoldsKey, { toggle: pos } satisfies FoldChange).setMeta("addToHistory", false)
  );
  return true;
}

export function foldAtSelection(state: EditorState): number | undefined {
  const { $from } = state.selection;
  if (foldRange(state.doc, state.selection.from)) return state.selection.from;
  if ($from.parent.type.name === "heading") return $from.before();
  const item = itemAt($from);
  if (item && foldRange(state.doc, item.pos)) return item.pos;
  return undefined;
}

/**
 * Draws a whole-document selection (Mod+A's `AllSelection`) on the page from the document's
 * first cursor position to its last while a fold is closed, where prosemirror-view draws both of
 * its ends at the editor's own boundaries (`docView.setSelection` of 0 and the document's size).
 * With those ends and a fold's blocks hidden, Chromium works at every frame for as long as the
 * selection stands, and that work grows with the blocks the fold hides; with the ends inside the
 * first and the last textblocks it does not. The selection in the state stays the `AllSelection`,
 * and the page's selection holds the same words. The DOM observer takes the new range as the one
 * the view drew, so neither it nor a plugin that reads the page through
 * `pageSelectionProseMirrorWouldTake` (`./progressive-build`) reads a change from it.
 */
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
        init: () => ({ folds: new Map(), ends: new Map(), decorations: noHiddenBlocks }),
        apply(tr, previous, oldState) {
          const change = tr.getMeta(outlineFoldsKey) as FoldChange | undefined;
          if (!tr.docChanged && !tr.selectionSet && !change) return previous;
          if (previous.folds.size === 0 && !change) return previous;
          // A batch of the document's build changes only the folds whose sections it extends,
          // and leaves every other fold, its end and the decorations as they were (`grownByBatch`).
          const batch = !change && tr.getMeta(BUILD_BATCH_META) === true;
          const grown = batch ? grownByBatch(tr, previous.folds, oldState.doc) : undefined;
          if (batch && !grown) return previous;
          const carried = change || batch ? undefined : keptFolds(tr, previous, oldState.doc);
          if (carried) return carried;
          const restoring = change && "restore" in change ? change.restore : undefined;
          // Each fold by position, with the block IDs a heading's fold holds.
          const folds = new Map<number, ReadonlySet<string> | undefined>(restoring);
          const missing = new Map<string, ReadonlySet<string> | undefined>();
          // Another reader's change: a transaction marked as y-prosemirror marks what it brings
          // from the room, as the build (`./progressive-build.ts`) marks another person's change
          // it draws while it runs. A batch of the build carries the same mark and is no
          // reader's change, so it is left out here. The shared undo's own Yjs writes come back
          // marked as an undo or redo: they are the reader's own, as is every transaction
          // without the mark.
          const sync = tr.getMeta(ySyncPluginKey) as
            | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
            | undefined;
          const span =
            tr.docChanged && !batch && sync?.isChangeOrigin && !sync.isUndoRedoOperation
              ? changedSpan(oldState.doc, tr.doc)
              : undefined;
          // Each fold that change reaches, by block ID, with its position before the change.
          const touched = new Map<string, number>();
          for (const [pos, holds] of grown ?? previous.folds) {
            if (restoring) break;
            const mapped = tr.mapping.mapResult(pos, 1);
            const at = mapped.pos;
            const id = oldState.doc.nodeAt(pos)?.attrs.blockId as string | null | undefined;
            if (id && span && reaches(oldState.doc, pos, span)) touched.set(id, pos);
            if (id && tr.doc.nodeAt(at)?.attrs.blockId !== id) missing.set(id, holds);
            else if (!mapped.deletedAcross) folds.set(at, holds);
            else if (id) missing.set(id, holds);
          }
          // Yjs can replace a whole parent for a remote edit. Stable block IDs, not that replace
          // step's deleted positions, identify the reader's folds across such transactions.
          if (missing.size > 0) {
            tr.doc.descendants((node, pos) => {
              const id = node.attrs.blockId;
              if (missing.has(id)) {
                folds.set(pos, missing.get(id));
                missing.delete(id);
              }
              return missing.size > 0;
            });
          }
          if (change && "toggle" in change) {
            if (folds.has(change.toggle)) folds.delete(change.toggle);
            else if (tr.doc.nodeAt(change.toggle)?.type.name === "heading") {
              // A heading's fold holds the blocks its section holds now, by ID.
              const holds = new Set<string>();
              for (const { node } of sectionBlocks(tr.doc, change.toggle)) {
                const id = blockIdOf(node);
                if (id) holds.add(id);
              }
              folds.set(change.toggle, holds);
            } else folds.set(change.toggle, undefined);
          }
          const reveal = change && "reveal" in change ? change.reveal : undefined;
          // Every fold change applies the caret rule, a restore that moves no caret included.
          const caret =
            tr.selection.empty && (tr.selectionSet || tr.docChanged || change)
              ? tr.selection.from
              : undefined;
          const kept = new Map<number, ReadonlySet<string> | undefined>();
          const ends = new Map<number, number>();
          const hidden: OutlineNode[][] = [];
          for (const [pos, holds] of folds) {
            const end = foldEnd(tr.doc, pos);
            const blocks = hiddenBlocks(tr.doc, pos, holds, end);
            const was =
              touched.size > 0 ? touched.get(tr.doc.nodeAt(pos)?.attrs.blockId) : undefined;
            // A fold that hides no block any more is gone. A heading's fold that no longer finds
            // every block it holds in its section opens whole: another reader's change, a move's
            // cut among them, took that block away. Another reader's change that puts a block in
            // the fold or takes one from it, at any depth, opens it whole too, so no block they
            // add stands drawn inside a closed fold; their typing keeps it. A batch of the build
            // adds its blocks in a folded section to that fold, which stays closed. The reader's
            // own new block stays drawn, and their own move puts its folds back after its paste
            // (`restoreFolds`). A fold that would hide the caret or a find match opens too.
            if (
              blocks.length === 0 ||
              (holds !== undefined && blocks.length !== holds.size) ||
              (was !== undefined && changedInside(oldState.doc, was, tr.doc, pos)) ||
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
            kept.size === previous.folds.size &&
            [...kept].every(
              ([pos, holds]) => previous.folds.has(pos) && previous.folds.get(pos) === holds
            )
          )
            return previous;
          return { folds: kept, ends, decorations: foldDecorations(tr.doc, hidden) };
        },
      },
      view(view) {
        // Collab appends its sync plugin after this plugin. Wrap its public view hook before
        // ProseMirror creates it, including when collab adopts a progressive build.
        const sync = ySyncPluginKey.get(view.state);
        const createSyncView = sync?.spec.view;
        if (sync && createSyncView && !guardedSyncViews.has(sync)) {
          guardedSyncViews.add(sync);
          sync.spec.view = (editor) => {
            const synced = createSyncView(editor);
            return {
              ...synced,
              update(updated, previous) {
                // Milkdown can leave derived heading IDs pending after a build or remote edit.
                // ySync writes them on any view update, even a fold with no document change.
                if (
                  updated.state.doc === previous.doc &&
                  outlineFoldsKey.getState(updated.state) !== outlineFoldsKey.getState(previous)
                )
                  return;
                synced.update?.(updated, previous);
              },
            };
          };
        }
        return { update: drawWholeSelectionAtText };
      },
      props: {
        handleScrollToSelection(view) {
          // ProseMirror calls this before measuring the selection's head or selected node.
          // A range can end inside a fold without opening it, so scroll its outermost hidden
          // block instead: measuring the head would lay out text the reader cannot see.
          if (!outlineFoldsKey.getState(view.state)?.folds.size) return false;
          const { selection } = view.state;
          const node =
            selection instanceof NodeSelection
              ? view.nodeDOM(selection.from)
              : view.domAtPos(selection.head).node;
          if (node === null) return false;
          const element = node.nodeType === 1 ? (node as Element) : node.parentElement;
          if (!element?.closest(`[${OUTLINE_HIDDEN_ATTR}]`)) return false;
          // ProseMirror's own scroll to its selection, not the page's place-keeping: the view would
          // otherwise make it to the head itself. At the fold's anchor it measures no hidden text.
          foldAnchor(element).scrollIntoView({ block: "nearest", inline: "nearest" });
          return true;
        },
        // A document with no hidden block gives the view no set, as prosemirror-view's own empty
        // set gives none, so it adds no member to the view's decoration group.
        decorations: (state) => {
          const set = outlineFoldsKey.getState(state)?.decorations;
          return set && (set.top.length > 0 || set.nested !== DecorationSet.empty) ? set : null;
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
