import type { Node, ResolvedPos } from "@milkdown/kit/prose/model";
import type { OutlineNode } from "./outliner-structure";

export const OUTLINE_ROW_ATTR = "data-outline-row";
export const OUTLINE_FOLDABLE_ATTR = "data-outline-foldable";
export const OUTLINE_FOLDED_ATTR = "data-outline-folded";
export const OUTLINE_CARET_ATTR = "data-outline-caret";
export const UNINDENTED_PARAGRAPH_CLASS = "proof-outline-unindented-paragraph";

export function isOutlineList(node: Node): boolean {
  return node.type.name === "bullet_list" || node.type.name === "ordered_list";
}

export function isHostBlock(node: Node): boolean {
  return node.type.spec.outlineHost === true;
}

export function ownsOutlineRows(node: Node): boolean {
  return node.type.name === "list_item" || isHostBlock(node);
}

export function firstChildRow(node: Node): number {
  return ownsOutlineRows(node) && node.firstChild?.type.name === "paragraph" ? 1 : 0;
}

export function outlineRowAt($pos: ResolvedPos, selectNode = false): OutlineNode | undefined {
  let row: OutlineNode | undefined;
  for (let depth = 0; depth <= $pos.depth; depth++) {
    const parent = $pos.node(depth);
    const at = $pos.index(depth);
    const node = parent.maybeChild(at);
    if (!node || node.isInline || (depth === $pos.depth && !selectNode)) break;
    if (isOutlineList(node)) continue;
    if (at >= firstChildRow(parent)) {
      const pos = depth === $pos.depth ? $pos.pos : $pos.before(depth + 1);
      row = { node, pos };
    }
    if (!ownsOutlineRows(node)) break;
  }
  return row;
}
