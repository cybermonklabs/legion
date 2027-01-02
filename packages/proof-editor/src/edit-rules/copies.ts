import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { BLOCK_ID_ATTR } from "../editor/schema/block-ids.js";

export function withId(node: ProseMirrorNode, id: string | null): ProseMirrorNode {
  return node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: id }, node.content, node.marks);
}

export function withChildren(
  doc: ProseMirrorNode,
  pos: number | undefined,
  change: (children: readonly ProseMirrorNode[]) => readonly ProseMirrorNode[]
): ProseMirrorNode {
  const $pos = pos === undefined ? undefined : doc.resolve(pos);
  const depths = $pos === undefined ? 0 : $pos.depth + 1;
  const changed = (holder: ProseMirrorNode, depth: number): ProseMirrorNode => {
    if ($pos === undefined || depth === depths) {
      return holder.copy(Fragment.fromArray([...change(holder.children)]));
    }
    const index = $pos.index(depth);
    return holder.copy(
      holder.content.replaceChild(index, changed(holder.child(index), depth + 1))
    );
  };
  return changed(doc, 0);
}
