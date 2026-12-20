/**
 * The blocks of a shared document that hold a content shape the page's manifest reads and does
 * not create (`heldContentShape` in `./content-shape-entries.ts`), read off the Yjs document
 * itself, so the transport's chunk, which loads no Milkdown (`./transport.ts`), judges a row it
 * restores by them (`./pending-sync.ts`).
 */

import type { BlockSchema } from "@legion/contracts";
import * as Y from "yjs";
import { heldContentShape } from "./content-shape-entries";

/** The attribute y-prosemirror writes a block's id into: the editor's `BLOCK_ID_ATTR`, whose
 *  module loads Milkdown. */
const BLOCK_ID = "blockId";

/**
 * The ids of the blocks, at any depth of `doc`'s "prosemirror" fragment, that hold a content
 * shape a page of `blockSchema` reads and may not create (`heldContentShape`), as the editor
 * judges a block it declines to remove: the blocks such a page may not create again once lost. A
 * block with no id is not counted; every block a writer stores carries one.
 */
export function heldBlockIds(blockSchema: BlockSchema, doc: Y.Doc): ReadonlySet<string> {
  const ids = new Set<string>();
  const visit = (parent: Y.XmlFragment | Y.XmlElement): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      const id = child.getAttribute(BLOCK_ID);
      const held = heldContentShape(blockSchema, child.nodeName, () =>
        child.toArray().map((each) => (each instanceof Y.XmlElement ? each.nodeName : "#text"))
      );
      if (held !== undefined && typeof id === "string" && id !== "") ids.add(id);
      visit(child);
    }
  };
  visit(doc.getXmlFragment("prosemirror"));
  return ids;
}
