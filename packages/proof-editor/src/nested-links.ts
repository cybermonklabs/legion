type MdastNode = {
  type: string;
  url?: string;
  title?: string | null;
  children?: MdastNode[];
};

interface Piece {
  hoisted: boolean;
  node: MdastNode;
}

function linkOver(link: MdastNode, children: MdastNode[]): MdastNode {
  return { type: "link", url: link.url, title: link.title ?? null, children };
}

function holdsLink(node: MdastNode): node is MdastNode & { children: MdastNode[] } {
  if (node.children === undefined) return false;
  for (const child of node.children) {
    if (child.type === "link" || holdsLink(child)) return true;
  }
  return false;
}

function regroup<T>(
  pieces: Piece[],
  wrapRun: (run: MdastNode[]) => T,
  wrapHoisted: (node: MdastNode) => T
): T[] {
  const grouped: T[] = [];
  let run: MdastNode[] = [];
  for (const piece of pieces) {
    if (!piece.hoisted) {
      run.push(piece.node);
      continue;
    }
    if (run.length > 0) {
      grouped.push(wrapRun(run));
      run = [];
    }
    grouped.push(wrapHoisted(piece.node));
  }
  if (run.length > 0) grouped.push(wrapRun(run));
  return grouped;
}

function splitLink(link: MdastNode): MdastNode[] {
  if (!holdsLink(link)) return [link];
  return regroup(
    link.children.flatMap(splitInLabel),
    (run) => linkOver(link, run),
    (hoisted) => hoisted
  );
}

function splitInLabel(node: MdastNode): Piece[] {
  if (node.type === "link") {
    return splitLink(node).map((sibling) => ({ hoisted: true, node: sibling }));
  }
  if (node.children === undefined) return [{ hoisted: false, node }];
  const pieces = node.children.flatMap(splitInLabel);
  if (!pieces.some((piece) => piece.hoisted)) return [{ hoisted: false, node }];
  return regroup<Piece>(
    pieces,
    (run) => ({ hoisted: false, node: { ...node, children: run } }),
    (hoisted) => ({ hoisted: true, node: { ...node, children: [hoisted] } })
  );
}

function hoist(node: MdastNode): void {
  const original = node.children;
  if (original === undefined) return;
  let children: MdastNode[] | null = null;
  for (let index = 0; index < original.length; index += 1) {
    const child = original[index];
    if (child.type !== "link") {
      hoist(child);
      children?.push(child);
      continue;
    }
    const siblings = splitLink(child);
    if (siblings.length === 1 && siblings[0] === child) {
      children?.push(child);
      continue;
    }
    if (children === null) children = original.slice(0, index);
    children.push(...siblings);
  }
  if (children !== null) node.children = children;
}

export function remarkHoistNestedLinks() {
  return (tree: MdastNode) => {
    hoist(tree);
  };
}
