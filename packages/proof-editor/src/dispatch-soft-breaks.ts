type MdastNode = {
  type: string;
  value?: string;
  data?: { isInline?: boolean };
  children?: MdastNode[];
};

function isSoftBreak(node: MdastNode): boolean {
  return node.type === "break" && node.data?.isInline === true;
}

function visit(node: MdastNode): void {
  if (node.type === "code" || node.type === "inlineCode") return;
  if (node.type === "text") {
    if (typeof node.value === "string") node.value = node.value.replace(/\n/g, " ");
    return;
  }
  if (!node.children) return;
  const joined: MdastNode[] = [];
  for (const child of node.children) {
    if (isSoftBreak(child)) {
      const previous = joined[joined.length - 1];
      if (previous && previous.type === "text" && typeof previous.value === "string") {
        previous.value += " ";
      } else {
        joined.push({ type: "text", value: " " });
      }
      continue;
    }
    visit(child);
    const previous = joined[joined.length - 1];
    if (
      child.type === "text" &&
      previous &&
      previous.type === "text" &&
      typeof previous.value === "string" &&
      typeof child.value === "string"
    ) {
      previous.value += child.value;
      continue;
    }
    joined.push(child);
  }
  node.children = joined;
}

export function remarkSoftBreakAsSpace() {
  return (tree: MdastNode) => {
    visit(tree);
  };
}

function splitSoftBreaks(node: MdastNode): void {
  if (node.type === "code" || node.type === "inlineCode" || !node.children) return;
  const split: MdastNode[] = [];
  for (const child of node.children) {
    if (child.type !== "text" || typeof child.value !== "string" || !child.value.includes("\n")) {
      splitSoftBreaks(child);
      split.push(child);
      continue;
    }
    const lines = child.value.split("\n");
    lines.forEach((line, index) => {
      if (index > 0) split.push({ type: "break" });
      if (line !== "") split.push({ type: "text", value: line });
    });
  }
  node.children = split;
}

export function remarkSoftBreakAsLine() {
  return (tree: MdastNode) => {
    splitSoftBreaks(tree);
  };
}
