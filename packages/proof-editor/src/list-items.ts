import { fromMarkdown, type Transform } from "mdast-util-from-markdown";

type Block = Parameters<Transform>[0]["children"][number];
export type Item = Extract<Block, { type: "listItem" }>;

export type List = Extract<Block, { type: "list" }>;

export interface Located {
  readonly item: Item;
  readonly previous: Item | undefined;
  readonly parent: Item | undefined;
  readonly list: List;
  readonly quotes: number;
}

/** Uses CommonMark's containers, so code, thematic breaks and separate lists are not siblings. */
function locate(
  nodes: readonly Block[],
  line: number,
  parent?: Item,
  quotes = 0
): Located | undefined {
  for (const node of nodes) {
    if (node.type === "blockquote") {
      const nested = locate(node.children, line, undefined, quotes + 1);
      if (nested !== undefined) return nested;
    }
    if (node.type !== "list") continue;
    for (let index = 0; index < node.children.length; index++) {
      const item = node.children[index];
      if (item.position?.start.line === line) {
        return { item, list: node, parent, previous: node.children[index - 1], quotes };
      }
      const nested = locate(item.children, line, item, quotes);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}

/**
 * The list item that starts on `line` (counted from 1) of `source`.
 * The parse reads micromark's constructs as they stand, and this module bounds nothing when it
 * loads (`sideEffects` in package.json), so a caller runs `boundBlockNesting()` first.
 */
export function listItemAt(source: string, line: number): Located | undefined {
  return locate(fromMarkdown(source).children, line);
}
