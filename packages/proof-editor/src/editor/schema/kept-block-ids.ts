import { Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { BLOCK_ID_ATTR, blockIdOf, holdsStrayBlockId } from "./block-ids";

export function withKeptIds(fragment: Fragment, keeps: (id: string) => boolean): Fragment {
  let changed = false;
  const nodes: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    const id = blockIdOf(node);
    const lost = holdsStrayBlockId(node) || (id !== null && !keeps(id));
    const content = withKeptIds(node.content, keeps);
    if (!lost && content === node.content) {
      nodes.push(node);
      return;
    }
    changed = true;
    nodes.push(
      lost
        ? node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: null }, content, node.marks)
        : node.copy(content)
    );
  });
  return changed ? Fragment.from(nodes) : fragment;
}
