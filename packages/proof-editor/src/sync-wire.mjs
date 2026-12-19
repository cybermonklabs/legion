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

import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarString, readVarUint } from "lib0/decoding";
import * as Y from "yjs";

export { MessageType, Y };

/**
 * The attributes the editor derives from the document rather than takes from a person, by the node
 * that carries them. Milkdown's `syncHeadingIdPlugin` slugs every heading's id from its text as it
 * loads the document, and its `syncListOrderPlugin` labels every ordered list item with its number
 * and types it as ordered on the first caret move or edit. No rendering carries either, so the
 * server settles an update that changes only these without a version (envoy's
 * `TestAttributesTheEditorDerivesSettleWithoutAVersion`), and the next load derives them again.
 * The pending-edit store (`./pending-sync.ts`) and the browser suite's visual write guard
 * (Dispatch's `e2e/visual-guard.ts`) both read an update by this table.
 *
 * @type {Record<string, readonly string[]>}
 */
const DERIVED_ATTRIBUTES = {
  heading: ["id"],
  list_item: ["label", "listType"],
};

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

/**
 * Reads a Hocuspocus document frame's prefix, its document name and its message type: answers
 * that type and a decoder at what follows it. Throws on a frame too short for it.
 *
 * @param {Uint8Array} frame
 * @returns {{ readonly decoder: import("lib0/decoding").Decoder; readonly type: number }}
 */
export function readFrame(frame) {
  const decoder = createDecoder(frame);
  readField(decoder); // the document name
  return { decoder, type: readVarUint(decoder) };
}

/**
 * The y-protocols sync message a document frame carries, or undefined for a frame of another type
 * or one that does not read.
 *
 * @param {Uint8Array} frame
 * @returns {number | undefined}
 */
export function syncMessageOf(frame) {
  try {
    const { decoder, type } = readFrame(frame);
    return type === MessageType.Sync ? readVarUint(decoder) : undefined;
  } catch {
    return undefined;
  }
}

/**
 * The payload of a Hocuspocus Stateless message a document frame carries, or undefined for a frame
 * of another type or one that does not read.
 *
 * @param {Uint8Array} frame
 * @returns {string | undefined}
 */
export function statelessMessageOf(frame) {
  try {
    const { decoder, type } = readFrame(frame);
    return type === MessageType.Stateless ? readVarString(decoder) : undefined;
  } catch {
    return undefined;
  }
}
