/**
 * The blocks of a shared document that hold a content shape the page's manifest reads and does
 * not create (`heldContentShape` in `./content-shape-entries.ts`), read off the Yjs document
 * itself, so the transport's chunk, which loads no Milkdown (`./transport.ts`), judges a row it
 * restores and a frame it sends by them (`./pending-sync.ts`).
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

/**
 * The block of `before`, the held blocks a document held before a write, that the write loses:
 * the first of them, in `before`'s order, whose id `after`, the held blocks it holds after the
 * write, lacks; undefined where it loses none. A page creates no held block, so a document that
 * held none can lose none. Every hook that judges a local write asks this, and nothing else
 * decides a loss (`./live-writes.ts`).
 */
export function lostHeldBlock(
  before: ReadonlySet<string>,
  after: ReadonlySet<string>
): string | undefined {
  for (const id of before) {
    if (!after.has(id)) return id;
  }
  return undefined;
}

/** A delete set's ranges, by client, as `Y.decodeUpdate` reads them. */
type Deletions = ReadonlyMap<number, readonly { clock: number; len: number }[]>;

/** The elements of `doc` that `deletions` cover; with `live`, only those `doc` has not deleted. */
function elementsCovered(doc: Y.Doc, deletions: Deletions, live: boolean): Y.XmlElement[] {
  const elements: Y.XmlElement[] = [];
  for (const [client, ranges] of deletions) {
    const structs = doc.store.clients.get(client);
    if (structs === undefined) continue;
    const state = Y.getState(doc.store, client);
    for (const { clock, len } of ranges) {
      if (clock >= state) continue;
      for (let index = Y.findIndexSS(structs, clock); index < structs.length; index += 1) {
        const struct = structs[index];
        if (struct === undefined || struct.id.clock >= clock + len) break;
        if (
          struct instanceof Y.Item &&
          struct.content instanceof Y.ContentType &&
          struct.content.type instanceof Y.XmlElement &&
          !(live && struct.deleted)
        ) {
          elements.push(struct.content.type);
        }
      }
    }
  }
  return elements;
}

/**
 * Whether `update`'s delete set covers an element of any of `docs`, deleted there or not: only
 * such a deletion changes which blocks a document holds, so a frame that makes none, such as
 * typing or the deletion of a word, needs no copy to judge.
 */
export function deletesElement(docs: readonly Y.Doc[], update: Uint8Array): boolean {
  const deletions = Y.decodeUpdate(update).ds.clients;
  return (
    deletions.size > 0 && docs.some((doc) => elementsCovered(doc, deletions, false).length > 0)
  );
}

/**
 * Whether `update`'s delete set covers an element of `doc`, not deleted there, that is one of the
 * blocks `held` names, an element inside one, or an ancestor of one: the deletions that can lose
 * a held block. Yjs deletes with an element every element in it, one another writer put there
 * after the deletion was made among them, so an ancestor counts though the delete set does not
 * cover the held block.
 */
export function deletesInHeld(doc: Y.Doc, held: ReadonlySet<string>, update: Uint8Array): boolean {
  if (held.size === 0) return false;
  const deleted = elementsCovered(doc, Y.decodeUpdate(update).ds.clients, true);
  const holds = (element: Y.XmlElement): boolean => {
    const id = element.getAttribute(BLOCK_ID);
    return typeof id === "string" && held.has(id);
  };
  for (const element of deleted) {
    let at: unknown = element;
    while (at instanceof Y.XmlElement) {
      if (holds(at)) return true;
      at = at.parent;
    }
  }
  const covered = new Set(deleted);
  const holdsBelow = (element: Y.XmlElement): boolean =>
    element
      .toArray()
      .some((child) => child instanceof Y.XmlElement && (holds(child) || holdsBelow(child)));
  // An element whose parent the delete set covers too is searched as part of that parent.
  return deleted.some((element) => {
    const parent = element.parent;
    return !(parent instanceof Y.XmlElement && covered.has(parent)) && holdsBelow(element);
  });
}
