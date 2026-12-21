import { createHash } from "node:crypto";

// The keys a session reducer's `bound` dropped, as a fixed-size Bloom filter in base64 text a
// reducer state can hold through JSON. It answers "may have been dropped" for every key it holds
// and for a few others, so a reducer that meets a key there cannot tell an older entry of that key
// from none, and its `read` throws the fence (`HistoryFence`) for any answer that depends on it: a
// false positive costs a full read of the session, never a wrong answer. It never grows. A reducer
// asks it only for a key its own state does not hold, so a key it keeps costs nothing.
//
// A filter of `bits` bits (64 Ki unless a reducer sizes it) has each key set 7 of them: the first
// seven big-endian 32-bit words of the SHA-256 of the key's UTF-8 bytes, each modulo `bits`. Each
// position takes its own part of the digest, so a key's seven positions match another key's only
// by chance in each; positions derived from fewer bits, as two words combined modulo a power of
// two are, let two keys share all seven far more often. A standard digest makes a filter a record
// stores read the same in every runtime and build. A filter's size is its byte length, so a read
// needs no size.
// At 64 Ki bits and 2,000 keys a key it never held reads as held about once in 100,000 asks.

/** Bits of a filter no reducer sizes: 64 Ki, 8 KiB. */
const DEFAULT_BITS = 1 << 16;
/** Bits each key sets. */
const HASHES = 7;

/** The shape of a filter of `bits` bits. Each reducer that stores a filter puts it in its
 *  `retains`, which the record's digest holds, so a record stored under another shape is not
 *  read. */
export function droppedKeysFormat(bits: number = DEFAULT_BITS): string {
  return `a SHA-256 Bloom filter of ${bits} bits and 7 positions per key, each its own 32-bit word of the digest modulo the size`;
}

/** `droppedKeysFormat` of a filter no reducer sizes. */
export const DROPPED_KEYS_FORMAT = droppedKeysFormat();

/**
 * The bytes of the filters decoded last, by their text, least recently asked first. A key is
 * checked against several filters in turn: the three reducers that keep time slices
 * (`pi-envoy/src/dropped-slices.ts`) each hold at most ten live filters, nine slices younger than
 * 72 hours and the slice of no time, and a host steps them entry by entry. Thirty-two filters keep
 * all of those decoded while a fold asks of them, at most 256 KiB of bytes for the largest filters.
 */
const decoded = new Map<string, Uint8Array>();
const DECODED_FILTERS = 32;

/** The bytes of `filter`, a non-empty filter; the caller writes none of them. */
function bytesOf(filter: string): Uint8Array {
  const held = decoded.get(filter);
  if (held !== undefined) {
    decoded.delete(filter);
    decoded.set(filter, held);
    return held;
  }
  const bytes = new Uint8Array(Buffer.from(filter, "base64"));
  decoded.set(filter, bytes);
  if (decoded.size > DECODED_FILTERS) {
    const oldest = decoded.keys().next();
    if (oldest.done !== true) decoded.delete(oldest.value);
  }
  return bytes;
}

/** The digest of the key asked last: a check of one key asks each of several filters in turn. */
let digested: { readonly key: string; readonly digest: Buffer } | undefined;

/** The bits `key` sets in a filter of `bits` bits. */
function positions(key: string, bits: number): number[] {
  if (digested?.key !== key) {
    digested = { key, digest: createHash("sha256").update(key, "utf8").digest() };
  }
  const { digest } = digested;
  return Array.from({ length: HASHES }, (_, word) => digest.readUInt32BE(word * 4) % bits);
}

/** Whether `filter` may hold `key`. */
export function mayHaveDropped(filter: string, key: string): boolean {
  if (filter === "") return false;
  const bytes = bytesOf(filter);
  return positions(key, bytes.length * 8).every(
    (bit) => ((bytes[bit >> 3] ?? 0) & (1 << (bit & 7))) !== 0
  );
}

/** `filter` with `keys` added; the same text when there are none. `bits` sizes a filter that
 *  holds no key yet (""); a filter that holds one keeps its own size. */
export function withDropped(
  filter: string,
  keys: Iterable<string>,
  bits: number = DEFAULT_BITS
): string {
  let bytes: Uint8Array | undefined;
  for (const key of keys) {
    bytes ??= filter === "" ? new Uint8Array(bits / 8) : new Uint8Array(bytesOf(filter));
    for (const bit of positions(key, bytes.length * 8)) {
      bytes[bit >> 3] = (bytes[bit >> 3] ?? 0) | (1 << (bit & 7));
    }
  }
  return bytes === undefined ? filter : Buffer.from(bytes).toString("base64");
}

/** `filter` with every key `other` holds: the filter that adding the keys of both gives. Both
 *  are filters of one size, or "". */
export function withDroppedFilter(filter: string, other: string): string {
  if (other === "" || other === filter) return filter;
  if (filter === "") return other;
  const bytes = new Uint8Array(bytesOf(filter));
  const added = bytesOf(other);
  for (let index = 0; index < bytes.length; index++) {
    bytes[index] = (bytes[index] ?? 0) | (added[index] ?? 0);
  }
  return Buffer.from(bytes).toString("base64");
}

/** Whether `value` reads as a filter of `bits` bits: base64 text of that size, or "". */
export function isDroppedKeys(value: unknown, bits: number = DEFAULT_BITS): value is string {
  return (
    typeof value === "string" &&
    (value === "" || Buffer.from(value, "base64").byteLength === bits / 8)
  );
}

/** Whether JSON keeps the value `===` compares: it keeps neither an object's identity nor a
 *  number that is not finite. */
export function stablePositionValue(value: unknown): boolean {
  return (
    value === null ||
    value === undefined ||
    typeof value === "string" ||
    typeof value === "boolean" ||
    (typeof value === "number" && Number.isFinite(value))
  );
}

/**
 * What a bound dropped of the context positions of one role, `String(role)`, as a request's
 * position read matches them (`branchPosition`: the role and the timestamp, each by `===`): the
 * least and greatest finite timestamp, null where none had one, and whether one had a timestamp
 * JSON keeps that is no number. A request's last message written after every dropped position,
 * or stamped 0 by a handler, lies outside its role's span, so it costs no read of the history.
 */
export interface DroppedPositions {
  readonly role: string;
  readonly least: number | null;
  readonly most: number | null;
  readonly untimed: boolean;
}

const POSITION_ROLES_KEPT = 32;
const POSITION_ROLE_BYTES = 1024;

/** What a state that keeps `DroppedPositions` puts in its `retains`. */
export const DROPPED_POSITIONS_FORMAT = `the least and greatest finite timestamp of the dropped positions of each role, up to ${POSITION_ROLES_KEPT} roles and ${POSITION_ROLE_BYTES} bytes of role text, and whether one had a timestamp that is no number`;

/** `dropped` with `positions` added, its roles in order; undefined where one of them holds a
 *  value JSON does not keep (`stablePositionValue`), or where the roles pass 32 or 1024 bytes:
 *  every position read then needs the history. Both limits grow only with the dropped set, so
 *  adding positions in any number of steps gives the same result. */
export function withDroppedPositions(
  dropped: readonly DroppedPositions[],
  positions: Iterable<{ readonly role?: unknown; readonly timestamp?: unknown }>
): DroppedPositions[] | undefined {
  const roles = new Map(dropped.map((entry) => [entry.role, entry]));
  for (const { role, timestamp } of positions) {
    if (!stablePositionValue(role) || !stablePositionValue(timestamp)) return undefined;
    const name = String(role);
    const entry = roles.get(name) ?? { role: name, least: null, most: null, untimed: false };
    roles.set(
      name,
      typeof timestamp === "number"
        ? {
            ...entry,
            least: entry.least === null ? timestamp : Math.min(entry.least, timestamp),
            most: entry.most === null ? timestamp : Math.max(entry.most, timestamp),
          }
        : { ...entry, untimed: true }
    );
  }
  const sorted = [...roles.values()].sort((a, b) =>
    a.role < b.role ? -1 : a.role > b.role ? 1 : 0
  );
  const bytes = sorted.reduce((sum, entry) => sum + Buffer.byteLength(entry.role, "utf8"), 0);
  return sorted.length > POSITION_ROLES_KEPT || bytes > POSITION_ROLE_BYTES ? undefined : sorted;
}

/** Whether a position `dropped` names may match `role` and `timestamp` by `===`. A value JSON
 *  does not keep matches only a dropped one of the same identity, which left `dropped` undefined
 *  (`withDroppedPositions`), so the caller has already answered that case. */
export function mayHaveDroppedPosition(
  dropped: readonly DroppedPositions[],
  role: unknown,
  timestamp: unknown
): boolean {
  if (!stablePositionValue(role) || !stablePositionValue(timestamp)) return false;
  const entry = dropped.find((candidate) => candidate.role === String(role));
  if (entry === undefined) return false;
  if (typeof timestamp !== "number") return entry.untimed;
  return (
    entry.least !== null &&
    entry.most !== null &&
    entry.least <= timestamp &&
    timestamp <= entry.most
  );
}

function isSpanEnd(value: unknown): value is number | null {
  return value === null || (typeof value === "number" && Number.isFinite(value));
}

/** Whether `value` reads as the `DroppedPositions` of each role. */
export function isDroppedPositions(value: unknown): value is DroppedPositions[] {
  return (
    Array.isArray(value) &&
    value.every(
      (entry: unknown) =>
        typeof entry === "object" &&
        entry !== null &&
        "role" in entry &&
        typeof entry.role === "string" &&
        "least" in entry &&
        isSpanEnd(entry.least) &&
        "most" in entry &&
        isSpanEnd(entry.most) &&
        "untimed" in entry &&
        typeof entry.untimed === "boolean"
    )
  );
}

/**
 * Context message keys a bound dropped (`messageKey`: `role@timestamp#call`): the least and
 * greatest time the keys name, null where none named one, whether one named none, and a filter of
 * every key. The filter is asked only for a key whose time lies inside that span, or that names
 * none where a dropped one named none: a request's messages written after every dropped one, and
 * those a handler stamped 0, ask it nothing, while a copy of a dropped message, which keeps its
 * timestamp, reaches it.
 */
export interface DroppedMessageKeys {
  readonly least: number | null;
  readonly most: number | null;
  readonly untimed: boolean;
  readonly filter: string;
}

export const NO_DROPPED_MESSAGE_KEYS: DroppedMessageKeys = {
  least: null,
  most: null,
  untimed: false,
  filter: "",
};

/** What a state that keeps `DroppedMessageKeys` puts in its `retains`. */
export const DROPPED_MESSAGE_KEYS_FORMAT = `the least and greatest time the dropped message keys name, whether one named none, and ${DROPPED_KEYS_FORMAT} of them`;

/** The time `key` names: the finite number whose text stands between its first `@` and the
 *  next `#`, as `String` writes it; undefined for any other key. Equal keys name the same time. */
function keyTime(key: string): number | undefined {
  const at = key.indexOf("@");
  if (at === -1) return undefined;
  const call = key.indexOf("#", at);
  const text = key.slice(at + 1, call === -1 ? key.length : call);
  const time = Number(text);
  return Number.isFinite(time) && String(time) === text ? time : undefined;
}

/** `dropped` with `keys` added; `dropped` itself when there are none. */
export function withDroppedMessageKeys(
  dropped: DroppedMessageKeys,
  keys: readonly string[]
): DroppedMessageKeys {
  if (keys.length === 0) return dropped;
  let { least, most, untimed } = dropped;
  for (const key of keys) {
    const time = keyTime(key);
    if (time === undefined) {
      untimed = true;
    } else {
      least = least === null ? time : Math.min(least, time);
      most = most === null ? time : Math.max(most, time);
    }
  }
  return { least, most, untimed, filter: withDropped(dropped.filter, keys) };
}

/** Whether `dropped` may hold `key`. */
export function mayHaveDroppedMessageKey(dropped: DroppedMessageKeys, key: string): boolean {
  const time = keyTime(key);
  const inSpan =
    time === undefined
      ? dropped.untimed
      : dropped.least !== null &&
        dropped.most !== null &&
        dropped.least <= time &&
        time <= dropped.most;
  return inSpan && mayHaveDropped(dropped.filter, key);
}

/** Whether `value` reads as `DroppedMessageKeys`. */
export function isDroppedMessageKeys(value: unknown): value is DroppedMessageKeys {
  return (
    typeof value === "object" &&
    value !== null &&
    "least" in value &&
    isSpanEnd(value.least) &&
    "most" in value &&
    isSpanEnd(value.most) &&
    "untimed" in value &&
    typeof value.untimed === "boolean" &&
    "filter" in value &&
    isDroppedKeys(value.filter)
  );
}
