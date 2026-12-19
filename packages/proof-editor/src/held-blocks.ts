/**
 * The blocks of a shared document that hold a content shape the page's manifest reads and does
 * not create (`./content-shape-entries.ts`), read off the Yjs document itself, so the transport's
 * chunk, which loads no Milkdown (`./transport.ts`), judges a row it restores by them
 * (`./pending-sync.ts`).
 */

import type { BlockSchema, BlockTypeSchema } from "@legion/contracts";
import * as Y from "yjs";
import { contentShapes, followsContentRule, shapeCreatable } from "./content-shape-entries";

/** The attribute y-prosemirror writes a block's id into: the editor's `BLOCK_ID_ATTR`, whose
 *  module loads Milkdown. */
const BLOCK_ID = "blockId";

/**
 * Each typed block of `blockSchema` that has a `types[]` entry the manifest's version does not
 * create, with the types admitted after its own content (`typedBlockContent`). A `nodes[]` entry
 * has no base rule in the contract (`BlockContentRule` names the typed blocks' rules alone), and
 * a type whose own rule is `block+` breaks it with no child's name, which is the widest rule.
 */
function heldTypes(
  blockSchema: BlockSchema
): Map<string, { type: BlockTypeSchema; admitted: string[] }> {
  const shapes = contentShapes(blockSchema);
  const held = new Map<string, { type: BlockTypeSchema; admitted: string[] }>();
  for (const type of blockSchema.types) {
    if (type.content === "block+") continue;
    const typeShapes = shapes.get(type.name) ?? [];
    if (!typeShapes.some((shape) => !shapeCreatable(blockSchema.version, shape))) continue;
    const admitted = blockSchema.types
      .filter((other) => other.parents?.includes(type.name) === true)
      .map((other) => other.name);
    held.set(type.name, { type, admitted });
  }
  return held;
}

/**
 * The ids of the blocks, at any depth of `doc`'s "prosemirror" fragment, whose type has a
 * `types[]` entry not creatable at `blockSchema.version` and whose children break the type's base
 * rule: the widened blocks a page of this manifest reads and may not create again once lost. A
 * block with no id is not counted; every block a writer stores carries one.
 */
export function heldBlockIds(blockSchema: BlockSchema, doc: Y.Doc): ReadonlySet<string> {
  const held = heldTypes(blockSchema);
  const ids = new Set<string>();
  if (held.size === 0) return ids;
  const visit = (parent: Y.XmlFragment | Y.XmlElement): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      const rule = held.get(child.nodeName);
      if (rule !== undefined) {
        const names = child
          .toArray()
          .map((each) => (each instanceof Y.XmlElement ? each.nodeName : "#text"));
        const id = child.getAttribute(BLOCK_ID);
        if (
          !followsContentRule(rule.type.content, names, rule.admitted, () => false) &&
          typeof id === "string" &&
          id !== ""
        ) {
          ids.add(id);
        }
      }
      visit(child);
    }
  };
  visit(doc.getXmlFragment("prosemirror"));
  return ids;
}
