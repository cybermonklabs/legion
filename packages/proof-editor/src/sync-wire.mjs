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
 * @param {Y.Transaction} transaction
 * @returns {boolean}
 */
export function changesOnlyDerived(transaction) {
  if (transaction.changed.size === 0) {
    return false;
  }
  for (const [type, keys] of transaction.changed) {
    const attributes =
      type instanceof Y.XmlElement && Object.hasOwn(DERIVED_ATTRIBUTES, type.nodeName)
        ? DERIVED_ATTRIBUTES[type.nodeName]
        : undefined;
    if (attributes === undefined) {
      return false;
    }
    for (const key of keys) {
      if (key === null || !attributes.includes(key)) {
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
