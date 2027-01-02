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

interface ListItem extends TreeNode {
  readonly checked?: boolean | null;
  readonly spread?: boolean | null;
}

const isEmptyParagraph = (node: TreeNode): boolean =>
  node.type === "paragraph" && !node.children?.length;

function needsItsEmptyOpening(item: ListItem, next: TreeNode): boolean {
  if (typeof item.checked === "boolean") return true;
  return !item.spread && next.type !== "paragraph";
}

export function withoutEmptyParagraphs<Node extends TreeNode>(node: Node): Node {
  if (node.children === undefined) return node;
  const children = node.children.map(withoutEmptyParagraphs);
  const [first] = children;
  const written = children.filter((child) => !isEmptyParagraph(child));
  if (written.length === 0) return { ...node, children: children.slice(0, 1) };
  const opening =
    node.type === "listItem" && isEmptyParagraph(first) && needsItsEmptyOpening(node, written[0]);
  return { ...node, children: opening ? [first, ...written] : written };
}
