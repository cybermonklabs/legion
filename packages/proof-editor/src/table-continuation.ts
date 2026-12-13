/**
 * remark-stringify `join` rule: a blank line after a table in a tight list item, before a block
 * whose first line the table's body would take as one more row.
 *
 * A tight item writes its blocks on consecutive lines, and a GFM table's body takes the next line
 * as a row when that line opens no block able to interrupt a paragraph. Four blocks open with such
 * a line: a paragraph, another table, a heading written setext (level 1 or 2, holding a line
 * break), and an ordered list that starts at a number other than 1. Written on the line after the
 * table, each reads back as rows of the table, and its text and marks are lost from the item. The
 * blank line keeps it a block, and the item then reads back spread, as an item holding two
 * paragraphs does. Every other block opens on the line after the table and keeps the item tight.
 * It copies the Go renderer's `continuesTable` (packages/envoy/internal/dispatch/pmdoc/
 * render_list_spacing.go at main 33d76c4f), which wrote this blank line before the one writer.
 */
import type { Join } from "mdast-util-to-markdown";

interface Holder {
  readonly type: string;
  readonly value?: unknown;
  readonly children?: readonly Holder[];
}

/** Whether `node`, or a node it holds, is a hard break or a literal holding a line ending: what
 *  makes mdast-util-to-markdown write a heading of level 1 or 2 in the setext form. */
function holdsLineBreak(node: Holder): boolean {
  if (node.type === "break") return true;
  if (typeof node.value === "string" && /\r?\n|\r/.test(node.value)) return true;
  return node.children?.some(holdsLineBreak) ?? false;
}

/** Whether `node`'s first line, written on the line after a table's last row, is a row. */
export function continuesTable(
  node: Holder & {
    readonly depth?: number;
    readonly ordered?: boolean | null;
    readonly start?: number | null;
  }
): boolean {
  switch (node.type) {
    case "paragraph":
    case "table":
      return true;
    case "heading":
      return (node.depth ?? 1) <= 2 && holdsLineBreak(node as Holder);
    case "list":
      return node.ordered === true && (node.start ?? 1) !== 1;
    default:
      return false;
  }
}

export const tableContinuationJoin: Join = (left, right, parent) => {
  if (left.type !== "table" || parent.type !== "listItem" || parent.spread !== false) return;
  if (continuesTable(right)) return 1;
};
