import { readVarUint } from "lib0/decoding";
import * as Y from "yjs";

export { MessageType } from "@hocuspocus/provider";
export { Y };

/**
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
