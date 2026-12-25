import { Fragment, type NodeType, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";

export function withChildren(
  node: ProseMirrorNode,
  next: (child: ProseMirrorNode, parent: NodeType) => ProseMirrorNode
): ProseMirrorNode {
  let children: ProseMirrorNode[] | null = null;
  for (let index = 0; index < node.childCount; index += 1) {
    const child = node.child(index);
    const changed = next(child, node.type);
    if (changed === child) {
      children?.push(child);
      continue;
    }
    if (children === null) {
      children = [];
      for (let earlier = 0; earlier < index; earlier += 1) children.push(node.child(earlier));
    }
    children.push(changed);
  }
  return children === null ? node : node.copy(Fragment.fromArray(children));
}

export function withoutLeafMarks(doc: ProseMirrorNode): ProseMirrorNode {
  if (doc.isLeaf) {
    return doc.isInline && !doc.isText && doc.marks.length > 0 ? doc.mark([]) : doc;
  }
  return withChildren(doc, withoutLeafMarks);
}
