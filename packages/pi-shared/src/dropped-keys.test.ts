import { expect, test } from "bun:test";
import {
  type DroppedMessageKeys,
  isDroppedKeys,
  isDroppedMessageKeys,
  isDroppedPositions,
  mayHaveDropped,
  mayHaveDroppedMessageKey,
  mayHaveDroppedPosition,
  NO_DROPPED_MESSAGE_KEYS,
  withDropped,
  withDroppedMessageKeys,
  withDroppedPositions,
} from "./dropped-keys";

const throughJson = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T;

test("dropped-key filters never forget a key across incremental JSON-persisted bounds", () => {
  const keys = [
    "",
    "unicode-λ",
    "line\nbreak",
    "null\0byte",
    ...Array.from({ length: 2000 }, (_, index) => `attempt:${index}#1`),
  ];
  let filter = "";
  for (let start = 0; start < keys.length; start += 71) {
    filter = JSON.parse(
      JSON.stringify(withDropped(filter, keys.slice(start, start + 71)))
    ) as string;
    expect(isDroppedKeys(filter)).toBe(true);
  }
  expect(Buffer.from(filter, "base64").byteLength).toBe(8192);
  for (const key of keys) expect(mayHaveDropped(filter, key)).toBe(true);
  expect(withDropped(filter, [])).toBe(filter);
  expect(withDropped(filter, keys)).toBe(filter);
  expect(mayHaveDropped("", "never recorded")).toBe(false);
});

test("invalid stored filters are rejected rather than treated as empty", () => {
  for (const value of [null, {}, [], 0, "bad", Buffer.alloc(8191).toString("base64")]) {
    expect(isDroppedKeys(value)).toBe(false);
  }
});

test("a sized filter keeps its size, and a read takes the size from the filter itself", () => {
  const keys = Array.from({ length: 40 }, (_, index) => `card:${index}`);
  const filter = withDropped(withDropped("", keys.slice(0, 20), 2048), keys.slice(20));
  expect(Buffer.from(filter, "base64").byteLength).toBe(256);
  expect(isDroppedKeys(filter, 2048)).toBe(true);
  expect(isDroppedKeys(filter)).toBe(false);
  for (const key of keys) expect(mayHaveDropped(filter, key)).toBe(true);
});

// A replayed Legion session's densest card-times slices held 132 and 145 keys in 16,384 bits,
// about 6% of the bits set. At that fill seven independent positions read a key never held as held
// about 3 times in a billion asks, whatever the filter's size. The same fill in 1,024-bit filters
// also shows positions taken from too few bits of the digest: there two keys share all seven
// positions often enough to be counted.
test("a filter at the measured densities reads a key it never held as held no more often than independent positions allow", () => {
  for (const [bits, sizes, asks] of [
    [16_384, [132, 145], 100_000],
    [1_024, [8, 9], 500_000],
  ] as const) {
    let hits = 0;
    let expected = 0;
    for (const [filterIndex, size] of sizes.entries()) {
      const keys = Array.from(
        { length: size },
        (_, index) => `held-${bits}-${filterIndex}-${index}`
      );
      const filter = withDropped("", keys, bits);
      for (let ask = 0; ask < asks; ask++) {
        if (mayHaveDropped(filter, `never-${bits}-${filterIndex}-${ask}`)) hits++;
      }
      expected += asks * (1 - (1 - 1 / bits) ** (7 * size)) ** 7;
    }
    expect(expected).toBeLessThan(0.01);
    expect(hits).toBeLessThanOrEqual(1);
  }
});

test("dropped message keys ask their filter only for a key whose time lies in the span", () => {
  const keys = [
    "user@1000",
    "toolResult@1500#call@with#marks",
    "assistant@2000",
    "custom@undefined",
  ];
  let stepped = NO_DROPPED_MESSAGE_KEYS;
  for (const key of keys) stepped = throughJson(withDroppedMessageKeys(stepped, [key]));
  const once = withDroppedMessageKeys(NO_DROPPED_MESSAGE_KEYS, keys);
  expect(stepped).toEqual(once);
  expect(isDroppedMessageKeys(stepped)).toBe(true);
  expect([stepped.least, stepped.most, stepped.untimed]).toEqual([1000, 2000, true]);
  for (const key of keys) expect(mayHaveDroppedMessageKey(stepped, key)).toBe(true);
  // A filter that holds a key outside the span is never asked for it.
  const gated: DroppedMessageKeys = { ...once, least: 1001, untimed: false };
  expect(mayHaveDroppedMessageKey(gated, "user@1000")).toBe(false);
  expect(mayHaveDroppedMessageKey(gated, "custom@undefined")).toBe(false);
  expect(mayHaveDroppedMessageKey(gated, "toolResult@1500#call@with#marks")).toBe(true);
  expect(withDroppedMessageKeys(once, [])).toBe(once);
  expect(isDroppedMessageKeys({ ...once, least: "1000" })).toBe(false);
});

test("dropped positions keep each role's timestamp span, and a value JSON loses leaves none", () => {
  const positions = [
    { role: "user", timestamp: 10 },
    { role: "user", timestamp: 20 },
    { role: "assistant", timestamp: 15 },
    { role: "custom", timestamp: undefined },
  ];
  let stepped = withDroppedPositions([], []) ?? [];
  for (const position of positions) {
    stepped = throughJson(withDroppedPositions(stepped, [position]) ?? []);
  }
  expect(stepped).toEqual(withDroppedPositions([], positions) ?? []);
  expect(isDroppedPositions(stepped)).toBe(true);
  expect(mayHaveDroppedPosition(stepped, "user", 10)).toBe(true);
  expect(mayHaveDroppedPosition(stepped, "user", 15)).toBe(true);
  expect(mayHaveDroppedPosition(stepped, "user", 21)).toBe(false);
  expect(mayHaveDroppedPosition(stepped, "user", 0)).toBe(false);
  expect(mayHaveDroppedPosition(stepped, "assistant", 10)).toBe(false);
  expect(mayHaveDroppedPosition(stepped, "custom", undefined)).toBe(true);
  expect(mayHaveDroppedPosition(stepped, "user", undefined)).toBe(false);
  expect(mayHaveDroppedPosition(stepped, "user", Number.NaN)).toBe(false);
  for (const timestamp of [Number.NaN, Number.POSITIVE_INFINITY, {}]) {
    expect(withDroppedPositions(stepped, [{ role: "user", timestamp }])).toBeUndefined();
  }
  const roles = Array.from({ length: 33 }, (_, index) => ({ role: `role-${index}`, timestamp: 1 }));
  expect(withDroppedPositions([], roles.slice(0, 32))).toHaveLength(32);
  expect(withDroppedPositions([], roles)).toBeUndefined();
});
