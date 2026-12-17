/**
 * `@legion/proof-editor/sync-wire`: what reads a Dispatch document's sync frames and updates, for
 * the pending-edit store (`./pending-sync.ts`) and for the browser suite's Node side, which reads
 * the frames a page sends (Dispatch's `e2e/editor.ts` and `e2e/visual-guard.ts`).
 *
 * Plain JavaScript with its declarations beside it (`./sync-wire.d.ts`), so Playwright's Node
 * process loads it as Bun and Vite do: Node refuses to strip the types of a `.ts` file under
 * `node_modules`, where a consumer's install puts this package. Its `Y` and `MessageType` are the
 * ones the pending sync reads with, so an update the suite builds and a frame it reads are those
 * of the same Yjs and Hocuspocus.
 */

import { readVarUint } from "lib0/decoding";
import * as Y from "yjs";

export { MessageType } from "@hocuspocus/provider";
export { Y };

/**
 * The attributes the editor derives from the document rather than takes from a person, by the node
 * that carries them. Milkdown's `syncHeadingIdPlugin` slugs every heading's id from its text as it
 * loads the document, and its `syncListOrderPlugin` labels every ordered list item with its number
 * and types it as ordered on the first caret move or edit. No rendering carries either, so the
 * server settles an update that changes only these without a version (envoy's
 * `TestAttributesTheEditorDerivesSettleWithoutAVersion`), and the next load derives them again.
 * The pending-edit store (`./pending-sync.ts`), what a kept row says it changes
 * (`./update-summary.ts`, `./document-diff.ts`) and the browser suite's visual write guard
 * (Dispatch's `e2e/visual-guard.ts`) read an update by this table.
 *
 * @type {Record<string, readonly string[]>}
 */
const DERIVED_ATTRIBUTES = {
  heading: ["id"],
  list_item: ["label", "listType"],
};

/**
 * Whether the editor derives attribute `key` of a `nodeName` element (`DERIVED_ATTRIBUTES`), so
 * that no person's change writes it; with no `nodeName`, whether it derives `key` of any element.
 *
 * @param {string | undefined} nodeName
 * @param {string} key
 * @returns {boolean}
 */
export function derivesAttribute(nodeName, key) {
  if (nodeName === undefined) {
    return Object.values(DERIVED_ATTRIBUTES).some((keys) => keys.includes(key));
  }
  // `Object.hasOwn`, not indexing alone: the table inherits `Object.prototype`, so a node named
  // `constructor` would read a function.
  return Object.hasOwn(DERIVED_ATTRIBUTES, nodeName) && DERIVED_ATTRIBUTES[nodeName].includes(key);
}

/**
 * The attribute the editor stamps on any block that has none (`BLOCK_ID_ATTR`,
 * `./editor/schema/block-ids.ts`, named again here so this module imports no editor schema): an
 * identity, which no person's change writes. Unlike `DERIVED_ATTRIBUTES`, a page stores a change
 * of it, so `changesOnlyDerived` does not read it.
 */
const STAMPED_ATTRIBUTE = "blockId";

/**
 * Whether the editor stamps attribute `key` on a block (`STAMPED_ATTRIBUTE`).
 *
 * @param {string} key
 * @returns {boolean}
 */
export function stampsAttribute(key) {
  return key === STAMPED_ATTRIBUTE;
}

/**
 * The attribute values the editor writes as a schema's default where the stored node has none, by
 * the node that carries them: a table cell whose column aligns nowhere holds "none", which this
 * editor writes on a cell it edits and on its column's header cell (`./table-cell-alignment.ts`).
 * Every reader treats the default as the attribute's absence, so neither is a person's change.
 *
 * @type {Record<string, Readonly<Record<string, unknown>>>}
 */
const DEFAULT_ATTRIBUTES = {
  table_cell: { alignment: "none" },
  table_header: { alignment: "none" },
};

/**
 * Whether `value` of attribute `key` of a `nodeName` element is the default the editor writes for
 * it (`DEFAULT_ATTRIBUTES`); with no `nodeName`, whether it is that default for any element.
 *
 * @param {string | undefined} nodeName
 * @param {string} key
 * @param {unknown} value
 * @returns {boolean}
 */
export function writesDefault(nodeName, key, value) {
  const tables =
    nodeName === undefined
      ? Object.values(DEFAULT_ATTRIBUTES)
      : Object.hasOwn(DEFAULT_ATTRIBUTES, nodeName)
        ? [DEFAULT_ATTRIBUTES[nodeName]]
        : [];
  return tables.some((defaults) => Object.hasOwn(defaults, key) && defaults[key] === value);
}

/**
 * Whether a transaction changed nothing but `DERIVED_ATTRIBUTES`. Yjs lists each type that existed
 * before the transaction and that it changed, with the attribute keys it set or removed and `null`
 * for a change to the type's children or text. A type the transaction created is inserted into one
 * that existed, so it shows as that parent's `null`.
 *
 * @param {Y.Transaction} transaction
 * @returns {boolean}
 */
export function changesOnlyDerived(transaction) {
  if (transaction.changed.size === 0) {
    return false;
  }
  for (const [type, keys] of transaction.changed) {
    if (!(type instanceof Y.XmlElement)) {
      return false;
    }
    for (const key of keys) {
      if (key === null || !derivesAttribute(type.nodeName, key)) {
        return false;
      }
    }
  }
  return true;
}

/**
 * Reads one length-prefixed field of a Hocuspocus frame as a view of the frame, and throws when
 * the length claims more bytes than the frame has left. A frame is often a view into a larger
 * buffer, so the bound is the frame's own length, never its buffer's.
 *
 * @param {import("lib0/decoding").Decoder} decoder
 * @returns {Uint8Array}
 */
export function readField(decoder) {
  const length = readVarUint(decoder);
  const start = decoder.pos;
  decoder.pos += length;
  if (decoder.pos > decoder.arr.length) {
    throw new RangeError("truncated document sync frame");
  }
  return decoder.arr.subarray(start, decoder.pos);
}
