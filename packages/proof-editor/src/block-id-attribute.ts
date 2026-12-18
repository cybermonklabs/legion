import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { BLOCK_ID_DOM_ATTR, blockIdOf } from "./editor/schema/block-ids";

/**
 * Sets a node view's `data-block-id`, which `focusBlock` and a block link find the block by, to its
 * node's block id on every update, one that changes nothing else among them, and removes it where
 * the node has none.
 */
export function syncBlockIdAttribute(dom: Element, node: ProseMirrorNode): void {
  const blockId = blockIdOf(node);
  if (dom.getAttribute(BLOCK_ID_DOM_ATTR) === blockId) return;
  if (blockId === null) dom.removeAttribute(BLOCK_ID_DOM_ATTR);
  else dom.setAttribute(BLOCK_ID_DOM_ATTR, blockId);
}
