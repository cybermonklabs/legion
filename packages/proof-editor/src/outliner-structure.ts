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

export const outlineMoveKey = new PluginKey<{ from: number; to: number; at: number }>(
  "outline-move"
);

function isList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

export function isOutlineContainer(node: Node): boolean {
  return node.type.name === "doc" || node.type.name === "blockquote" || isList(node);
}

/** Typed blocks and tables are deliberately opaque. Their chrome is not editable prose. */
export function outlineNodes(doc: Node): OutlineNode[] {
  const nodes: OutlineNode[] = [];
  function visit(parent: Node, start: number): void {
    parent.forEach((node, offset) => {
      const pos = start + offset;
      if (
        node.type.name === "list_item" ||
        node.type.name === "heading" ||
        (node.type.name === "paragraph" && parent.type.name !== "list_item")
      ) {
        nodes.push({ node, pos });
      }
      if (isOutlineContainer(node) || node.type.name === "list_item") visit(node, pos + 1);
    });
  }
  visit(doc, 0);
  return nodes;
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

/** Deletes only the moved content and carries the selection's offsets to its destination. */
export function moveOutlineRange(
  tr: Transaction,
  from: number,
  to: number,
  destination: number
): boolean {
  if (destination >= from && destination <= to) return false;
  const $from = tr.doc.resolve(from);
  const $to = tr.doc.resolve(to);
  const $dest = tr.doc.resolve(destination);
  if (!$from.sameParent($to)) return false;
  for (let depth = 1; depth <= $dest.depth; depth++) {
    if (!isOutlineContainer($dest.node(depth)) && $dest.node(depth).type.name !== "list_item") {
      return false;
    }
  }
  const content = tr.doc.slice(from, to).content;
  if (!$dest.parent.canReplace($dest.index(), $dest.index(), content)) return false;
  for (let index = 0; index < content.childCount; index++) {
    if (!fits(content.child(index), containerDepth($dest))) return false;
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
  const at = tr.mapping.slice(firstStep).map(destination);
  tr.insert(at, content);
  tr.setMeta(outlineMoveKey, { from, to, at });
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

export function moveSelectedOutline(
  state: EditorState,
  direction: -1 | 1
): Transaction | undefined {
  const nodes = selectedOutlineNodes(state);
  const runs: { from: number; to: number; destination: number }[] = [];
  for (let index = 0; index < nodes.length; ) {
    const first = nodes[index];
    const $first = state.doc.resolve(first.pos);
    let end = first.pos + first.node.nodeSize;
    let last = index;
    while (last + 1 < nodes.length && nodes[last + 1].pos === end) {
      last++;
      end += nodes[last].node.nodeSize;
    }
    const $end = state.doc.resolve(end);
    const neighbour = direction === -1 ? $first.nodeBefore : $end.nodeAfter;
    if (neighbour && $first.sameParent($end)) {
      runs.push({
        from: first.pos,
        to: end,
        destination: direction === -1 ? first.pos - neighbour.nodeSize : end + neighbour.nodeSize,
      });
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
  return tr.scrollIntoView();
}
