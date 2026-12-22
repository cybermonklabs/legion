/**
 * The delete set of a Yjs update in the sync protocol's encoding (yjs's first, `UpdateEncoderV1`),
 * read without building its structs: `Y.decodeUpdate` builds an item and its content for every
 * struct, which for an answer of tens of thousands of structs costs more than the plan that asks
 * for its deletes, and yjs exports no reader of the delete set alone. It reads what the applied
 * frame deleted, so it walks each struct as yjs's apply path does (`readClientsStructRefs`), with
 * content as `readItemContent` reads it, skipping strings, buffers and JSON texts by their length
 * prefix, then reads the delete set as `readDeleteSet` does. That path takes any struct whose low
 * five bits read 10 as a Skip, where `Y.decodeUpdate`'s `lazyStructReaderGenerator` takes only the
 * byte 10 as one and fails on the rest. A struct or content kind it does not know, and bytes that
 * do not read, it leaves to `Y.decodeUpdate`, which then answers or throws as ever.
 *
 * It follows the encoding of yjs 13.6.32, the version installed under the catalog's range, and
 * links that version's sources at its tag; a bump keeps `tests/update-deletes.test.ts` passing
 * (`docs/upstream.md`):
 * https://github.com/yjs/yjs/blob/v13.6.32/src/utils/encoding.js#L112-L198 (`readClientsStructRefs`),
 * https://github.com/yjs/yjs/blob/v13.6.32/src/structs/Item.js#L705-L724 (`readItemContent`, `contentRefs`),
 * https://github.com/yjs/yjs/blob/v13.6.32/src/structs/ContentType.js#L18-L26 (`typeRefs`),
 * https://github.com/yjs/yjs/blob/v13.6.32/src/utils/DeleteSet.js#L248-L263 (`readDeleteSet`),
 * https://github.com/yjs/yjs/blob/v13.6.32/src/utils/updates.js#L43-L82 (`lazyStructReaderGenerator`).
 */

import { createDecoder, type Decoder, readUint8, readVarUint } from "lib0/decoding";
import * as Y from "yjs";

type DeleteSet = Y.Transaction["deleteSet"];

/** Thrown where the walk meets a kind it does not know or runs past the update's end. */
class Unread extends Error {}

/**
 * Moves past `length` bytes, refusing a length past the bytes left before it moves. lib0's
 * `readVarUint` answers Infinity or NaN after a long run of continuation bytes, as its multiplier
 * overflows, so the test is written to fail on both.
 */
function skip(decoder: Decoder, length: number): void {
  if (!(length <= decoder.arr.length - decoder.pos)) throw new Unread();
  decoder.pos += length;
}

/** The next byte; lib0's `readUint8` reads past the end as undefined. */
function byte(decoder: Decoder): number {
  if (decoder.pos >= decoder.arr.length) throw new Unread();
  return readUint8(decoder);
}

/** Moves past a length-prefixed field: a string, a key, a JSON text or a buffer. */
function skipField(decoder: Decoder): void {
  skip(decoder, readVarUint(decoder));
}

/** Moves past a signed variable-length integer (lib0 `readVarInt`). */
function skipVarInt(decoder: Decoder): void {
  let next = byte(decoder);
  while ((next & 0x80) !== 0) next = byte(decoder);
}

/** Moves past an item id: its client and its clock. */
function skipId(decoder: Decoder): void {
  readVarUint(decoder);
  readVarUint(decoder);
}

/** Moves past a value lib0's `writeAny` wrote (lib0 `readAny`). */
function skipAny(decoder: Decoder): void {
  switch (byte(decoder)) {
    case 127: // undefined
    case 126: // null
    case 121: // false
    case 120: // true
      return;
    case 125: // integer
      skipVarInt(decoder);
      return;
    case 124: // float32
      skip(decoder, 4);
      return;
    case 123: // float64
    case 122: // bigint
      skip(decoder, 8);
      return;
    case 119: // string
    case 116: // Uint8Array
      skipField(decoder);
      return;
    case 118: // object: its keys and values
      for (let entries = readVarUint(decoder); entries > 0; entries--) {
        skipField(decoder);
        skipAny(decoder);
      }
      return;
    case 117: // array
      for (let values = readVarUint(decoder); values > 0; values--) skipAny(decoder);
      return;
    default:
      throw new Unread();
  }
}

/** Moves past an item's content of kind `kind` (yjs `contentRefs`). */
function skipContent(decoder: Decoder, kind: number): void {
  switch (kind) {
    case 1: // ContentDeleted: its length
      readVarUint(decoder);
      return;
    case 2: // ContentJSON: its JSON texts
      for (let texts = readVarUint(decoder); texts > 0; texts--) skipField(decoder);
      return;
    case 3: // ContentBinary
    case 4: // ContentString
    case 5: // ContentEmbed: a JSON text
      skipField(decoder);
      return;
    case 6: // ContentFormat: its key and a JSON text
      skipField(decoder);
      skipField(decoder);
      return;
    case 7: {
      // ContentType: an element or a hook carries its name (yjs `typeRefs`)
      const type = readVarUint(decoder);
      if (type === 3 || type === 5) skipField(decoder);
      else if (!(type <= 6)) throw new Unread();
      return;
    }
    case 8: // ContentAny
      for (let values = readVarUint(decoder); values > 0; values--) skipAny(decoder);
      return;
    case 9: // ContentDoc: its guid and options
      skipField(decoder);
      skipAny(decoder);
      return;
    default:
      throw new Unread();
  }
}

/**
 * The walk itself; it throws where `updateDeletes` leaves the update to yjs. It ends on any bytes:
 * every step of each of its loops reads at least one byte or throws, and no length moves the
 * position back or past the end, so a count however large never outlasts the update.
 */
function readDeletes(update: Uint8Array): DeleteSet {
  const decoder = createDecoder(update);
  for (let clients = readVarUint(decoder); clients > 0; clients--) {
    let structs = readVarUint(decoder);
    readVarUint(decoder); // the client
    readVarUint(decoder); // its first clock
    for (; structs > 0; structs--) {
      const info = byte(decoder);
      // A Skip, or a GC: their length.
      if ((info & 0x1f) === 10 || (info & 0x1f) === 0) {
        readVarUint(decoder);
        continue;
      }
      // The origin, the right origin, and with neither, the parent: a root type's name or an
      // item's id, then the key in it.
      if ((info & 0x80) !== 0) skipId(decoder);
      if ((info & 0x40) !== 0) skipId(decoder);
      if ((info & 0xc0) === 0) {
        if (readVarUint(decoder) === 1) skipField(decoder);
        else skipId(decoder);
        if ((info & 0x20) !== 0) skipField(decoder);
      }
      skipContent(decoder, info & 0x1f);
    }
  }
  const deletes = Y.createDeleteSet();
  for (let clients = readVarUint(decoder); clients > 0; clients--) {
    const client = readVarUint(decoder);
    let ranges = readVarUint(decoder);
    if (!(ranges > 0)) continue;
    let known = deletes.clients.get(client);
    if (known === undefined) {
      known = [];
      deletes.clients.set(client, known);
    }
    for (; ranges > 0; ranges--)
      known.push({ clock: readVarUint(decoder), len: readVarUint(decoder) });
  }
  return deletes;
}

/**
 * The delete set of `update` as Yjs's apply reads it; from `Y.decodeUpdate` where the walk meets
 * what it does not know. Bytes the walk cannot read can still apply in part, since Yjs integrates
 * a frame's structs before it reads its delete set: `Y.decodeUpdate` then throws too, so
 * `frameDeleted` throws where the plan asks it, and the page carries nothing for that transaction.
 * Its error is rethrown as a plain `Error`, since the plan takes the alignment's fallback on a
 * `RangeError`, and content nested deep enough overflows the stack in both readers.
 */
export function updateDeletes(update: Uint8Array): DeleteSet {
  try {
    return readDeletes(update);
  } catch {
    try {
      return Y.decodeUpdate(update).ds;
    } catch (error) {
      throw new Error("the update's delete set does not read", { cause: error });
    }
  }
}
