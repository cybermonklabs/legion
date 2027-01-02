interface TreeNode {
  readonly type: string;
  readonly value?: unknown;
  readonly children?: readonly TreeNode[];
}

export function withoutEmptyTexts<Node extends TreeNode>(node: Node): Node {
  if (node.children === undefined) return node;
  return {
    ...node,
    children: node.children
      .filter((child) => child.type !== "text" || child.value !== "")
      .map(withoutEmptyTexts),
  };
}
