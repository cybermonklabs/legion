import { createHash } from "node:crypto";

/**
 * The keys a session reducer's `bound` dropped, as a fixed-size Bloom filter in base64 text a
 * reducer state can hold through JSON. It answers "may have been dropped" for every key it holds
 * and for a few others, so a reducer that meets a key there cannot tell an older entry of that key
 * from none, and its `read` throws the fence (`HistoryFence`) for any answer that depends on it: a
 * false positive costs a full read of the session, never a wrong answer. It never grows. A reducer
 * asks it only for a key its own state does not hold, so a key it keeps costs nothing.
 *
 * 64 Ki bits, each key setting 7 of them at `(h1 + j * h2) mod bits`, `h1` and `h2` the first two
 * big-endian 32-bit words of the SHA-256 of the key's UTF-8 bytes: a standard digest, so a filter
 * a record stores reads the same in every runtime and build. `DROPPED_KEYS_FORMAT` names this
 * shape; each reducer that stores a filter puts it in its `retains`, which the record's digest
 * holds, so a record stored under another shape is not read. At 2,000 keys a key it never held
 * reads as held about once in 100,000 asks.
 */
export const DROPPED_KEYS_FORMAT = "a SHA-256 Bloom filter of 65536 bits and 7 positions per key";

/** Bits of the filter: 64 Ki, 8 KiB. */
const BITS = 1 << 16;
/** Bits each key sets. */
const HASHES = 7;

/** The last filter decoded, which a fold asks about many keys in a row. */
let decoded: { readonly filter: string; readonly bits: Uint8Array } | undefined;

/** The filter's bytes, none set for "", the filter of no key; the caller writes none of them. */
function bitsOf(filter: string): Uint8Array {
  if (decoded?.filter === filter) return decoded.bits;
  const bits =
    filter === "" ? new Uint8Array(BITS / 8) : new Uint8Array(Buffer.from(filter, "base64"));
  decoded = { filter, bits };
  return bits;
}

/** The bits `key` sets. */
function positions(key: string): number[] {
  const digest = createHash("sha256").update(key, "utf8").digest();
  const h1 = digest.readUInt32BE(0);
  const h2 = digest.readUInt32BE(4);
  return Array.from({ length: HASHES }, (_, j) => (h1 + j * h2) % BITS);
}

/** Whether `filter` may hold `key`. */
export function mayHaveDropped(filter: string, key: string): boolean {
  if (filter === "") return false;
  const bits = bitsOf(filter);
  return positions(key).every((bit) => ((bits[bit >> 3] ?? 0) & (1 << (bit & 7))) !== 0);
}

/** `filter` with `keys` added; the same text when there are none. */
export function withDropped(filter: string, keys: Iterable<string>): string {
  let bits: Uint8Array | undefined;
  for (const key of keys) {
    bits ??= new Uint8Array(bitsOf(filter));
    for (const bit of positions(key)) bits[bit >> 3] = (bits[bit >> 3] ?? 0) | (1 << (bit & 7));
  }
  return bits === undefined ? filter : Buffer.from(bits).toString("base64");
}

/** Whether `value` reads as a filter: base64 text of the filter's size, or "". */
export function isDroppedKeys(value: unknown): value is string {
  return (
    typeof value === "string" &&
    (value === "" || Buffer.from(value, "base64").byteLength === BITS / 8)
  );
}
