// closing-tag-item.ts - a list item whose first line is a complete closing HTML tag (such as
// `</pre>`) followed by another block in the item: main's Go display reader keeps the following
// block (for example a nested list), while the editor's engine reads a CommonMark type-7 HTML
// block that absorbs later lines up to a blank line or the item's end.
import type { JSONNode } from "./engine.ts";

export const CLOSING_TAG_ITEM_CLASS = "closing-tag-list-item";

/** How the two readers read such a list item: main keeps a following block and the engine absorbs
 *  later lines into the HTML value (the class's case), both keep the block, both absorb, or
 *  another reading. */
export type ClosingTagItem = "pmdocBlockEngineAbsorbed" | "bothBlock" | "bothAbsorbed" | "other";

const CLOSING_TAG = /^<\/[A-Za-z][A-Za-z0-9-]*[ \t]*>$/;
const ABSORBED_CLOSING_TAG = /^<\/[A-Za-z][A-Za-z0-9-]*[ \t]*>\r?\n[\s\S]+/;

function itemState(tree: JSONNode | undefined): { block: boolean; absorbed: boolean } {
  const found = { block: false, absorbed: false };
  const walk = (node: JSONNode) => {
    if (node.type === "list_item") {
      const children = node.content ?? [];
      const first = children[0];
      const firstInline = first?.type === "paragraph" ? (first.content ?? []) : [];
      if (
        children.length >= 2 &&
        firstInline.length === 1 &&
        firstInline[0]?.type === "html" &&
        typeof firstInline[0].attrs?.value === "string" &&
        CLOSING_TAG.test(firstInline[0].attrs.value.trim())
      ) {
        found.block = true;
      }
      if (
        first?.type === "paragraph" &&
        firstInline.some(
          (inline) =>
            inline.type === "html" &&
            typeof inline.attrs?.value === "string" &&
            ABSORBED_CLOSING_TAG.test(inline.attrs.value)
        )
      ) {
        found.absorbed = true;
      }
    }
    for (const child of node.content ?? []) walk(child);
  };
  if (tree) walk(tree);
  return found;
}

export function closingTagListItem(
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined
): ClosingTagItem | undefined {
  const pmdoc = itemState(pmdocTree);
  const engine = itemState(engineTree);
  if (!pmdoc.block && !pmdoc.absorbed && !engine.block && !engine.absorbed) return undefined;
  if (pmdoc.block && engine.absorbed) return "pmdocBlockEngineAbsorbed";
  if (pmdoc.block && engine.block) return "bothBlock";
  if (pmdoc.absorbed && engine.absorbed) return "bothAbsorbed";
  return "other";
}
