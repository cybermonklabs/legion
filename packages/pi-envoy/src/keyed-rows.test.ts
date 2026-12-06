import { expect, test } from "bun:test";
import { findRow, pushRow, rowAt } from "./keyed-rows";

type Row = [string, string, number];
const first = (row: Row) => row[0];
const second = (row: Row) => row[1];

test("indexed rows preserve first matches, duplicate keys and JSON order for arbitrary strings", () => {
  const rows: Row[] = [
    ["__proto__", "constructor", 1],
    ["0", "01", 2],
    ["constructor", "0", 3],
    ["__proto__", "duplicate", 4],
    ["01", "toString", 5],
  ];
  for (const state of [rows, JSON.parse(JSON.stringify(rows)) as Row[]]) {
    for (const keyOf of [first, second]) {
      for (const key of ["__proto__", "constructor", "0", "01", "toString", "missing"]) {
        const at = state.findIndex((row) => keyOf(row) === key);
        expect(rowAt(state, keyOf, key)).toBe(at === -1 ? undefined : at);
        expect(findRow(state, keyOf, key)).toBe(state.find((row) => keyOf(row) === key));
      }
    }
    pushRow(state, ["new", "__proto__", 6]);
    pushRow(state, ["__proto__", "new", 7]);
    state[0] = ["__proto__", "constructor", 8];
    expect(findRow(state, first, "__proto__")?.[2]).toBe(8);
    expect(findRow(state, second, "__proto__")?.[2]).toBe(6);
    expect(findRow(state, first, "new")?.[2]).toBe(6);
    expect(findRow(state, second, "new")?.[2]).toBe(7);
  }
});

test("a full fold indexes each row once instead of rescanning its growing prefix", () => {
  const rows: [string, number][] = [];
  let keysRead = 0;
  const keyOf = (row: [string, number]) => {
    keysRead++;
    return row[0];
  };
  for (let index = 0; index < 2000; index++) {
    const key = `${index}`;
    expect(rowAt(rows, keyOf, key)).toBeUndefined();
    pushRow(rows, [key, index]);
    expect(findRow(rows, keyOf, key)?.[1]).toBe(index);
  }
  expect(keysRead).toBe(2000);
});
