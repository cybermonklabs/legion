import { codes } from "micromark-util-symbol";
import type { Extension } from "micromark-util-types";
import type { Processor } from "unified";

import { htmlFlowStrict } from "./html-flow.js";
import type { MdastNode } from "./typed-block-drawing.js";

export const strictHtmlFlowSyntax: Extension = {
  flow: { [codes.lessThan]: htmlFlowStrict },
  disable: { null: ["htmlFlow"] },
};

export function remarkStrictHtmlFlow(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push(strictHtmlFlowSyntax);
}

const phrasingParents: Record<string, true> = { paragraph: true, heading: true, tableCell: true };

function unindentInlineHtml(node: MdastNode, inline: boolean): void {
  for (const child of node.children ?? []) {
    if (child.type !== "html") {
      unindentInlineHtml(child, inline || phrasingParents[child.type] === true);
    } else if (inline) {
      child.value = child.value?.replace(/\n[ \t]+/g, "\n");
    }
  }
}

export function remarkInlineHtmlLines() {
  return (tree: MdastNode): void => {
    unindentInlineHtml(tree, false);
  };
}

function drawHtmlBlocks(nodes: MdastNode[]): void {
  for (const [index, node] of nodes.entries()) {
    if (node.type === "html") {
      const tag = { ...node, value: (node.value ?? "").replace(/^[ \t]+/, "") };
      const data = { htmlBlock: true };
      nodes[index] = { type: "paragraph", data, children: [tag], position: node.position };
    } else if (node.children !== undefined && phrasingParents[node.type] !== true) {
      drawHtmlBlocks(node.children);
    }
  }
}

export function remarkHtmlBlockParagraphs() {
  return (tree: MdastNode): void => {
    if (tree.children !== undefined) drawHtmlBlocks(tree.children);
  };
}
