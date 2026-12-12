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
import { DERIVED_ATTRIBUTES } from "./derived-attributes.mjs";

export { MessageType } from "@hocuspocus/provider";
// The attributes the editor derives, which `changesOnlyDerived` reads (`./derived-attributes.mjs`).
export { DERIVED_ATTRIBUTES, Y };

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
    // `Object.hasOwn`, not indexing alone: the table inherits `Object.prototype`, so a node named
    // `constructor` would read a function.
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
