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
import { withKeptIds } from "./editor/schema/kept-block-ids";
import { firstChildRow, isHostBlock } from "./outliner-row-types";

export interface OutlineNode {
  node: Node;
  pos: number;
}

export interface OutlineMove {
  from: number;
  to: number;
  step: number;
  at: number;
  emptiedList?: Node;
}

export const outlineMoveKey = new PluginKey<readonly OutlineMove[]>("outline-move");

export function stepAfterOutlineMove(move: OutlineMove): number {
  return move.step + 2;
}

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

export function isOutlineContainer(node: Node): boolean {
  return node.type.name === "doc" || node.type.name === "blockquote" || isList(node);
}

export function itemAt($pos: ResolvedPos): OutlineNode | undefined {
  for (let depth = 1; depth <= $pos.depth; depth++) {
    const node = $pos.node(depth);
    if (!isOutlineContainer(node) && node.type.name !== "list_item" && !node.isTextblock) {
      return undefined;
    }
  }
  for (let depth = $pos.depth; depth > 0; depth--) {
    if ($pos.node(depth).type.name === "list_item") {
      return { node: $pos.node(depth), pos: $pos.before(depth) };
    }
  }
  return undefined;
}

function touches(node: Node, pos: number, from: number, to: number): boolean {
  const start = pos + 1;
  const end = pos + node.nodeSize - 1;
  return from === to || start === end ? from <= end && start <= to : from < end && start < to;
}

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

function endsSection(heading: Node, next: Node): boolean {
  return next.type.name === "heading" && next.attrs.level <= heading.attrs.level;
}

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
    const ancestor = $dest.node(depth);
    if (isOutlineContainer(ancestor) || ancestor.type.name === "list_item") continue;
    if (
      !isHostBlock(ancestor) ||
      ancestor.type.name === "ask" ||
      depth > $from.depth ||
      $from.start(depth) !== $dest.start(depth)
    )
      return false;
    const first = firstChildRow(ancestor);
    if ($dest.index(depth) < first || $from.index(depth) < first) return false;
  }
  const content = withKeptIds(tr.doc.slice(from, to).content, () => true);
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
    { from, to, step: firstStep, at, emptiedList: removeList ? $from.parent : undefined },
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

export interface SiblingView {
  hidden(pos: number): boolean;
  folded(pos: number): boolean;
}

const unfolded: SiblingView = { hidden: () => false, folded: () => false };

function visibleBelow(doc: Node, pos: number, siblings: SiblingView): OutlineNode | undefined {
  const $pos = doc.resolve(pos);
  for (let index = $pos.index(); index < $pos.parent.childCount; index++) {
    const node = $pos.parent.child(index);
    if (!siblings.hidden(pos)) return { node, pos };
    pos += node.nodeSize;
  }
  return undefined;
}

function visibleAbove(doc: Node, pos: number, siblings: SiblingView): OutlineNode | undefined {
  const $pos = doc.resolve(pos);
  for (let index = $pos.index() - 1; index >= 0; index--) {
    const node = $pos.parent.child(index);
    pos -= node.nodeSize;
    if (!siblings.hidden(pos)) return { node, pos };
  }
  return undefined;
}

export function landingAt(doc: Node, pos: number, siblings: SiblingView): number {
  const $pos = doc.resolve(pos);
  const above = $pos.nodeBefore;
  const abovePos = pos - (above?.nodeSize ?? 0);
  if (!above || (!siblings.hidden(abovePos) && !siblings.folded(abovePos))) return pos;
  return visibleBelow(doc, pos, siblings)?.pos ?? $pos.end();
}

export function moveSelectedOutline(
  state: EditorState,
  direction: -1 | 1,
  siblings: SiblingView = unfolded,
  outline?: {
    selected: readonly OutlineNode[];
    visible: readonly (OutlineNode & { parent?: OutlineNode })[];
  }
): Transaction | undefined {
  const { doc } = state;
  const nodes = outline
    ? [...outline.selected].sort((a, b) => a.pos - b.pos)
    : selectedOutlineNodes(state);
  const parents = new Map(outline?.visible.map((row) => [row.pos, row.parent?.pos]));
  const runs: { from: number; to: number; destination: number }[] = [];
  for (let index = 0; index < nodes.length; ) {
    const first = nodes[index];
    const $first = doc.resolve(first.pos);
    const parent = parents.get(first.pos);
    let end = sectionEnd(doc, first.pos);
    let last = index;
    while (last + 1 < nodes.length) {
      const next = nodes[last + 1].pos;
      if (next > end || (outline && next === end && parents.get(next) !== parent)) break;
      last++;
      end = Math.max(end, sectionEnd(doc, nodes[last].pos));
    }
    const before = runs.length;
    if (outline) {
      const peers = outline.visible.filter(({ pos }) => parents.get(pos) === parent);
      const neighbor =
        direction === 1
          ? peers.find(({ pos }) => pos >= end)
          : peers[peers.findIndex(({ pos }) => pos >= first.pos) - 1];
      if (neighbor && $first.sameParent(doc.resolve(neighbor.pos))) {
        const destination = direction === 1 ? sectionEnd(doc, neighbor.pos) : neighbor.pos;
        runs.push({ from: first.pos, to: end, destination });
      }
    } else if ($first.sameParent(doc.resolve(end))) {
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
    if (outline && runs.length === before) return undefined;
    index = last + 1;
  }
  const tr = state.tr;
  for (const run of direction === 1 ? runs.reverse() : runs) {
    const moved = moveOutlineRange(
      tr,
      tr.mapping.map(run.from, 1),
      tr.mapping.map(run.to, -1),
      tr.mapping.map(run.destination, direction)
    );
    if (outline && !moved) return undefined;
  }
  if (!tr.docChanged) return undefined;
  // ProseMirror's selection-scroll flag follows the reader's moved text, not page place-keeping.
  return tr.scrollIntoView();
}
