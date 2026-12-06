import type { Node } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping, StepMap } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { blockIdOf } from "./editor/schema/block-ids";
import {
  hasSection,
  itemAt,
  type OutlineNode,
  type SiblingView,
  sectionEnd,
} from "./outliner-structure";

interface FoldRange {
  from: number;
  to: number;
}

interface FoldState {
  /** Each of the reader's folds, by the position of its heading or list item. A heading's fold
   *  holds the blocks it hides, by ID: those its section held when it was folded. A block that
   *  enters the section later is never one of them, and the reader's own stays drawn. A change
   *  that takes a held block away opens the fold, and so does another reader's change that puts
   *  a block in the fold or takes one from it, at any depth. A list item's fold holds no IDs: it
   *  hides the item's blocks after its first paragraph. */
  folds: ReadonlyMap<number, ReadonlySet<string> | undefined>;
  decorations: DecorationSet;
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

/** The siblings in the section of the heading at `pos`, with their positions. */
function sectionBlocks(doc: Node, pos: number): OutlineNode[] {
  const $pos = doc.resolve(pos);
  const end = sectionEnd(doc, pos);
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
 *  and the siblings in a heading's section that `held` names. */
function hiddenBlocks(
  doc: Node,
  pos: number,
  held: ReadonlySet<string> | undefined
): OutlineNode[] {
  const node = doc.nodeAt(pos);
  if (node?.type.name === "heading") {
    if (!held) return [];
    return sectionBlocks(doc, pos).filter((block) => {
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

function decorations(
  doc: Node,
  hidden: readonly [number, readonly OutlineNode[]][]
): DecorationSet {
  const result: Decoration[] = [];
  for (const [fold, blocks] of hidden) {
    for (const { node, pos } of blocks) {
      result.push(
        Decoration.node(pos, pos + node.nodeSize, {
          hidden: "until-found",
          "data-outline-hidden": String(fold),
        })
      );
    }
  }
  return DecorationSet.create(doc, result);
}

/** The folds after `tr`, a transaction without a fold change, where it cannot change the blocks
 *  any fold hides: a change of selection alone, or a change, the reader's or another reader's,
 *  that rewrote only inline content inside one textblock (typing, a deletion inside a line, a
 *  mark) and so adds, removes and moves no block. Each fold and each hidden block keeps its
 *  place or moves with the text before it, through the previous set, and no walk or new set is
 *  made; where nothing moves, the previous state comes back. Undefined where the full walk must
 *  decide: any other change, and a caret inside a hidden block, which opens its fold. */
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
    if (
      !$from.parent.isTextblock ||
      !$from.sameParent(before.resolve(to)) ||
      !$fromAfter.parent.isTextblock ||
      !$fromAfter.sameParent(after.resolve(toAfter)) ||
      blockIdOf($fromAfter.parent) !== blockIdOf($from.parent)
    )
      return undefined;
    // A change after every hidden block moves no fold and no hidden block. Otherwise the change
    // maps them by the documents' own difference, not by `tr.mapping`: y-prosemirror writes
    // another reader's change, and a local replace of the whole document writes the reader's, as
    // one step that maps every position as deleted. The difference is exact for each position
    // outside the rewritten text, where every fold and every hidden block's edge lies, so the one
    // map serves the reader's own transactions and the room's.
    if (previous.decorations.find(from).length > 0) {
      const mapping = new Mapping([new StepMap([from, to - from, toAfter - from])]);
      const folds = new Map<number, ReadonlySet<string> | undefined>();
      for (const [pos, holds] of previous.folds) folds.set(mapping.map(pos), holds);
      kept = { folds, decorations: previous.decorations.map(mapping, after) };
    }
  }
  // A caret inside a hidden block opens its fold: the full walk applies that rule.
  const caret = tr.selection.empty ? tr.selection.from : undefined;
  if (
    caret !== undefined &&
    kept.decorations.find(caret, caret).some((hidden) => caret < hidden.to)
  )
    return undefined;
  return kept;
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

export const outlinerFoldsPlugin = $prose(
  () =>
    new Plugin<FoldState>({
      key: outlineFoldsKey,
      state: {
        init: () => ({ folds: new Map(), decorations: DecorationSet.empty }),
        apply(tr, previous, oldState) {
          const change = tr.getMeta(outlineFoldsKey) as FoldChange | undefined;
          if (!tr.docChanged && !tr.selectionSet && !change) return previous;
          if (previous.folds.size === 0 && !change) return previous;
          const carried = change ? undefined : keptFolds(tr, previous, oldState.doc);
          if (carried) return carried;
          const restoring = change && "restore" in change ? change.restore : undefined;
          // Each fold by position, with the block IDs a heading's fold holds.
          const folds = new Map<number, ReadonlySet<string> | undefined>(restoring);
          const missing = new Map<string, ReadonlySet<string> | undefined>();
          // Another reader's change, as y-prosemirror brings it from the room. The shared undo's
          // own Yjs writes come back the same way, marked as an undo or redo: they are the
          // reader's own, as is every transaction without the mark.
          const sync = tr.getMeta(ySyncPluginKey) as
            | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
            | undefined;
          const span =
            tr.docChanged && sync?.isChangeOrigin && !sync.isUndoRedoOperation
              ? changedSpan(oldState.doc, tr.doc)
              : undefined;
          // Each fold that change reaches, by block ID, with its position before the change.
          const touched = new Map<string, number>();
          for (const [pos, holds] of previous.folds) {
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
          const hidden: [number, OutlineNode[]][] = [];
          for (const [pos, holds] of folds) {
            const blocks = hiddenBlocks(tr.doc, pos, holds);
            const was =
              touched.size > 0 ? touched.get(tr.doc.nodeAt(pos)?.attrs.blockId) : undefined;
            // A fold that hides no block any more is gone. A heading's fold that no longer finds
            // every block it holds in its section opens whole: another reader's change, a move's
            // cut among them, took that block away. Another reader's change that puts a block in
            // the fold or takes one from it, at any depth, opens it whole too, so no block they
            // add stands drawn inside a closed fold; their typing keeps it. The reader's own new
            // block stays drawn, and their own move puts its folds back after its paste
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
            hidden.push([pos, blocks]);
            kept.set(pos, holds);
          }
          if (
            !tr.docChanged &&
            kept.size === previous.folds.size &&
            [...kept].every(
              ([pos, holds]) => previous.folds.has(pos) && previous.folds.get(pos) === holds
            )
          )
            return previous;
          return { folds: kept, decorations: decorations(tr.doc, hidden) };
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
        return {};
      },
      props: {
        decorations: (state) => outlineFoldsKey.getState(state)?.decorations,
        handleDOMEvents: {
          beforematch(view, event) {
            const target = event.target as HTMLElement | null;
            const hidden = target?.closest?.("[data-outline-hidden]");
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
