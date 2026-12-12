import { Fragment, type Node, type ResolvedPos } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  type EditorState,
  NodeSelection,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { maxBlockNesting } from "./block-nesting";

export interface OutlineNode {
  node: Node;
  pos: number;
}

/** One move, in the positions immediately before its two delete/insert steps. */
export interface OutlineMove {
  from: number;
  to: number;
  step: number;
  /** The source list this move takes every item of: its cut removes that list whole. */
  emptiedList?: Node;
}

export const outlineMoveKey = new PluginKey<readonly OutlineMove[]>("outline-move");

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

export function isOutlineContainer(node: Node): boolean {
  return node.type.name === "doc" || node.type.name === "blockquote" || isList(node);
}

/** `$pos`, or, where it lies in an inline formula's source, the position before the formula, in
 *  the textblock that holds it: the outline reads a caret in the source as one beside the formula,
 *  in the block that holds the formula. */
export function outsideFormula($pos: ResolvedPos): ResolvedPos {
  return $pos.parent.type.name === "math_inline" ? $pos.doc.resolve($pos.before()) : $pos;
}

export function itemAt($pos: ResolvedPos): OutlineNode | undefined {
  const $at = outsideFormula($pos);
  for (let depth = 1; depth <= $at.depth; depth++) {
    const node = $at.node(depth);
    if (!isOutlineContainer(node) && node.type.name !== "list_item" && !node.isTextblock) {
      return undefined;
    }
  }
  for (let depth = $at.depth; depth > 0; depth--) {
    if ($at.node(depth).type.name === "list_item") {
      return { node: $at.node(depth), pos: $at.before(depth) };
    }
  }
  return undefined;
}

function touches(node: Node, pos: number, from: number, to: number): boolean {
  const start = pos + 1;
  const end = pos + node.nodeSize - 1;
  return from === to || start === end ? from <= end && start <= to : from < end && start < to;
}

/** A selected item's descendants travel with it, never as a second independent move. */
export function selectedOutlineNodes(state: EditorState): OutlineNode[] {
  const { selection } = state;
  if (
    !(
      selection instanceof TextSelection ||
      selection instanceof AllSelection ||
      selection instanceof NodeSelection
    )
  )
    return [];
  const { from, to } = selection;
  const result: OutlineNode[] = [];
  function visit(parent: Node, start: number): void {
    parent.forEach((node, offset) => {
      const pos = start + offset;
      if (pos > to || pos + node.nodeSize < from) return;
      if (node.type.name === "list_item") {
        let selected = selection instanceof NodeSelection && from === pos;
        node.forEach((child, at) => {
          if (child.type.name === "paragraph" && touches(child, pos + 1 + at, from, to))
            selected = true;
        });
        if (selected) result.push({ node, pos });
        else visit(node, pos + 1);
      } else if (node.type.name === "paragraph" || node.type.name === "heading") {
        if (
          (node.type.name === "heading" || parent.type.name !== "list_item") &&
          touches(node, pos, from, to)
        ) {
          result.push({ node, pos });
        }
      } else if (isOutlineContainer(node)) visit(node, pos + 1);
    });
  }
  visit(state.doc, 0);
  return result;
}

function containerDepth($pos: ResolvedPos): number {
  let count = 0;
  for (let depth = 1; depth <= $pos.depth; depth++) {
    const node = $pos.node(depth);
    if (node.isBlock && !node.isTextblock && !node.isLeaf && !node.type.spec.tableRole) count++;
  }
  return count;
}

function fits(node: Node, depth: number): boolean {
  if (node.isBlock && !node.isTextblock && !node.isLeaf && !node.type.spec.tableRole) depth++;
  if (depth > maxBlockNesting) return false;
  for (let index = 0; index < node.childCount; index++) {
    if (!fits(node.child(index), depth)) return false;
  }
  return true;
}

/** Whether `next`, a sibling after `heading`, ends that heading's section: a heading of the same or
 *  a higher level. */
function endsSection(heading: Node, next: Node): boolean {
  return next.type.name === "heading" && next.attrs.level <= heading.attrs.level;
}

/** Where the section of the block at `pos` ends: a heading's runs to the next heading of the same
 * or a higher level among its siblings, and any other block's is that block. Sections are
 * document structure, independent of the reader's folds. */
export function sectionEnd(doc: Node, pos: number): number {
  const $pos = doc.resolve(pos);
  const node = $pos.nodeAfter;
  if (!node) return pos;
  let end = pos + node.nodeSize;
  if (node.type.name !== "heading") return end;
  for (let index = $pos.index() + 1; index < $pos.parent.childCount; index++) {
    const next = $pos.parent.child(index);
    if (endsSection(node, next)) break;
    end += next.nodeSize;
  }
  return end;
}

/** Whether the section of the block at `pos` holds more than the block, read from one sibling:
 *  only a heading's can, where its next sibling exists and does not end it (`sectionEnd`). */
export function hasSection(doc: Node, pos: number): boolean {
  const $pos = doc.resolve(pos);
  const node = $pos.nodeAfter;
  if (node?.type.name !== "heading") return false;
  const index = $pos.index() + 1;
  return index < $pos.parent.childCount && !endsSection(node, $pos.parent.child(index));
}

function rangeEnd(doc: Node, from: number, to: number): number {
  const $from = doc.resolve(from);
  let pos = from;
  let end = to;
  for (let index = $from.index(); pos < to && index < $from.parent.childCount; index++) {
    end = Math.max(end, sectionEnd(doc, pos));
    pos += $from.parent.child(index).nodeSize;
  }
  return end;
}

/** Deletes only the moved content and carries the selection's offsets to its destination. */
export function moveOutlineRange(
  tr: Transaction,
  from: number,
  to: number,
  destination: number,
  options?: { wrapper?: Node; expandSections?: boolean }
): boolean {
  if (from >= to) return false;
  const $from = tr.doc.resolve(from);
  if (!$from.sameParent(tr.doc.resolve(to))) return false;
  if (options?.expandSections !== false) to = rangeEnd(tr.doc, from, to);
  if (destination >= from && destination <= to) return false;
  const $dest = tr.doc.resolve(destination);
  for (let depth = 1; depth <= $dest.depth; depth++) {
    if (!isOutlineContainer($dest.node(depth)) && $dest.node(depth).type.name !== "list_item") {
      return false;
    }
  }
  const content = tr.doc.slice(from, to).content;
  // Undo can recreate a source list that the cut emptied. The wrapper carries attributes,
  // never saved text: its children are the moved blocks' current content.
  const wrapper = options?.wrapper;
  const inserted = wrapper ? Fragment.from(wrapper.copy(content)) : content;
  if (!$dest.parent.canReplace($dest.index(), $dest.index(), inserted)) return false;
  for (let index = 0; index < inserted.childCount; index++) {
    if (!fits(inserted.child(index), containerDepth($dest))) return false;
  }
  const removeList = isList($from.parent) && from === $from.start() && to === $from.end();
  if (removeList && $from.sameParent($dest)) return false;
  const removeFrom = removeList ? $from.before() : from;
  const removeTo = removeList ? $from.after() : to;
  const $remove = tr.doc.resolve(removeFrom);
  const $removeEnd = tr.doc.resolve(removeTo);
  if (!$remove.parent.canReplace($remove.index(), $removeEnd.index(), Fragment.empty)) return false;
  const selection = tr.selection;
  const firstStep = tr.steps.length;
  tr.delete(removeFrom, removeTo);
  const insertion = tr.mapping.slice(firstStep).map(destination);
  tr.insert(insertion, inserted);
  const at = insertion + (wrapper ? 1 : 0);
  tr.setMeta(outlineMoveKey, [
    ...(tr.getMeta(outlineMoveKey) ?? []),
    { from, to, step: firstStep, emptiedList: removeList ? $from.parent : undefined },
  ]);
  const relocate = (pos: number) =>
    pos >= from && pos <= to ? at + pos - from : tr.mapping.slice(firstStep).map(pos);
  if (selection instanceof TextSelection) {
    tr.setSelection(
      TextSelection.create(tr.doc, relocate(selection.anchor), relocate(selection.head))
    );
  } else if (selection instanceof NodeSelection && selection.from >= from && selection.from < to) {
    tr.setSelection(NodeSelection.create(tr.doc, relocate(selection.from)));
  } else {
    tr.setSelection(selection.map(tr.doc, tr.mapping.slice(firstStep)));
  }
  return true;
}

/** What the reader sees of the blocks in each parent, read at a block's start: whether a fold in
 *  the block's own parent hides it, and whether the block is folded. Moves and drops find their
 *  neighbours and their landing places through it alone. */
export interface SiblingView {
  hidden(pos: number): boolean;
  folded(pos: number): boolean;
}

/** An outline with no folds: the reader sees every sibling, and none is folded. */
const unfolded: SiblingView = { hidden: () => false, folded: () => false };

/** The first sibling at or after `pos`, a position between siblings, that the reader sees, or
 *  undefined where none is left in the parent. */
function visibleBelow(doc: Node, pos: number, siblings: SiblingView): OutlineNode | undefined {
  const $pos = doc.resolve(pos);
  for (let index = $pos.index(); index < $pos.parent.childCount; index++) {
    const node = $pos.parent.child(index);
    if (!siblings.hidden(pos)) return { node, pos };
    pos += node.nodeSize;
  }
  return undefined;
}

/** The last sibling before `pos`, a position between siblings, that the reader sees, or undefined
 *  where the parent has none before it. */
function visibleAbove(doc: Node, pos: number, siblings: SiblingView): OutlineNode | undefined {
  const $pos = doc.resolve(pos);
  for (let index = $pos.index() - 1; index >= 0; index--) {
    const node = $pos.parent.child(index);
    pos -= node.nodeSize;
    if (!siblings.hidden(pos)) return { node, pos };
  }
  return undefined;
}

/** Where a move or a drop that lands at `pos`, a position between siblings, goes: there, or,
 *  directly below a folded or a hidden block, past the hidden blocks directly below `pos`, which
 *  belong to the fold above and are drawn as nothing. So it never lands among a fold's blocks. */
export function landingAt(doc: Node, pos: number, siblings: SiblingView): number {
  const $pos = doc.resolve(pos);
  const above = $pos.nodeBefore;
  const abovePos = pos - (above?.nodeSize ?? 0);
  if (!above || (!siblings.hidden(abovePos) && !siblings.folded(abovePos))) return pos;
  return visibleBelow(doc, pos, siblings)?.pos ?? $pos.end();
}

/** Moves each selected unit past its neighbour among the siblings the reader sees (`siblings`):
 *  the blocks a fold hides are drawn as nothing, and a move among them would change nothing the
 *  reader sees. Moved down, a unit passes the hidden blocks directly below it, then the whole
 *  section of the first visible sibling below them, folded or not, and lands as `landingAt` says.
 *  Moved up, it passes the hidden blocks directly above it and lands before the first visible
 *  sibling above them; a heading crosses the preceding section of its own level instead, up to
 *  the first block of that section the reader sees. With no visible sibling in that direction in
 *  its parent, a unit stays where it is. Where no unit moves, the result is undefined. */
export function moveSelectedOutline(
  state: EditorState,
  direction: -1 | 1,
  siblings: SiblingView = unfolded
): Transaction | undefined {
  const { doc } = state;
  const nodes = selectedOutlineNodes(state);
  const runs: { from: number; to: number; destination: number }[] = [];
  for (let index = 0; index < nodes.length; ) {
    const first = nodes[index];
    const $first = doc.resolve(first.pos);
    let end = sectionEnd(doc, first.pos);
    let last = index;
    while (last + 1 < nodes.length && nodes[last + 1].pos <= end) {
      last++;
      end = Math.max(end, sectionEnd(doc, nodes[last].pos));
    }
    if ($first.sameParent(doc.resolve(end))) {
      if (direction === 1) {
        const next = visibleBelow(doc, end, siblings);
        if (next) {
          const destination = landingAt(doc, sectionEnd(doc, next.pos), siblings);
          runs.push({ from: first.pos, to: end, destination });
        }
      } else {
        const above = visibleAbove(doc, first.pos, siblings);
        if (above) {
          let destination = above.pos;
          if (first.node.type.name === "heading") {
            // The preceding section ends immediately before this heading, even when its last
            // sibling is a paragraph or list. Move across that section, not into its body, to
            // before its first block the reader sees; where the reader sees none of it, past
            // the visible sibling above it.
            let pos = first.pos;
            for (let sibling = $first.index() - 1; sibling >= 0; sibling--) {
              const node = $first.parent.child(sibling);
              pos -= node.nodeSize;
              if (!endsSection(first.node, node)) continue;
              if (node.attrs.level === first.node.attrs.level && pos <= above.pos)
                destination = visibleBelow(doc, pos, siblings)?.pos ?? destination;
              break;
            }
          }
          runs.push({ from: first.pos, to: end, destination });
        }
      }
    }
    index = last + 1;
  }
  const tr = state.tr;
  for (const run of direction === 1 ? runs.reverse() : runs) {
    moveOutlineRange(
      tr,
      tr.mapping.map(run.from, 1),
      tr.mapping.map(run.to, -1),
      tr.mapping.map(run.destination, direction)
    );
  }
  if (!tr.docChanged) return undefined;
  // ProseMirror's selection-scroll flag follows the reader's moved text, not page place-keeping.
  return tr.scrollIntoView();
}
