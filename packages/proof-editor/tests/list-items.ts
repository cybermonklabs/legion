import type { Node } from "@milkdown/kit/prose/model";

/** A list item's words (its first paragraph's text), its box (`checked`, null for no task) and
 *  the words of the item it is nested under (null at the first level). */
export type ListItem = [words: string, checked: boolean | null, parent: string | null];

/** A list item's words, and the words of the item it is nested under (null at the first level). */
export type Item = [words: string, parent: string | null];

/** The list items of `doc`, in document order (`ListItem`). */
export function listItemsOf(doc: Node): ListItem[] {
  const items: ListItem[] = [];
  const walk = (node: Node, parent: string | null): void => {
    node.forEach((child) => {
      if (child.type.name !== "list_item") {
        walk(child, parent);
        return;
      }
      const words = child.firstChild?.textContent ?? "";
      items.push([words, child.attrs.checked as boolean | null, parent]);
      walk(child, words);
    });
  };
  walk(doc, null);
  return items;
}

/** The list items of `doc`, in document order, without their boxes (`Item`). */
export function itemsOf(doc: Node): Item[] {
  return listItemsOf(doc).map(([words, , parent]) => [words, parent]);
}
