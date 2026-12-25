import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Processor } from "unified";

function withoutEmptyTexts(node: MarkdownNode): MarkdownNode {
  if (node.children === undefined) return node;
  return {
    ...node,
    children: node.children
      .filter((child) => child.type !== "text" || child.value !== "")
      .map(withoutEmptyTexts),
  };
}

export function remarkWithoutEmptyTexts(this: Processor): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkWithoutEmptyTexts wraps the compiler remark-stringify sets");
  }
  this.compiler = (tree, file) => compile(withoutEmptyTexts(tree as MarkdownNode), file);
}
