import { expect, test } from "bun:test";
import { isDroppedKeys, mayHaveDropped, withDropped } from "./dropped-keys";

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
