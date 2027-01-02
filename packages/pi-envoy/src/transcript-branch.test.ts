import { expect, test } from "bun:test";
import { newestResetBoundary } from "./transcript-branch";

const rows = (count: number, prefix = "row"): unknown[] =>
  Array.from({ length: count }, (_, n) => ({ type: "message", id: `${prefix}-${n}` }));

function counted(entries: unknown[]) {
  let reads = 0;
  const view = new Proxy(entries, {
    get(target, key, receiver) {
      if (typeof key === "string" && /^\d+$/.test(key)) reads += 1;
      return Reflect.get(target, key, receiver);
    },
  });
  return { view, reads: () => reads };
}

test("the newest reset boundary of a growing journal reads only the entries added since the last read", () => {
  const entries = [{ type: "reset_boundary", id: "reset-1" }, ...rows(1_000)];
  const { view, reads } = counted(entries);
  expect(newestResetBoundary(view)).toBe("reset-1");
  const afterFirst = reads();
  entries.push({ type: "message", id: "late" });
  expect(newestResetBoundary(view)).toBe("reset-1");
  entries.push({ type: "reset_boundary", id: "reset-2" });
  expect(newestResetBoundary(view)).toBe("reset-2");

  expect(afterFirst).toBeGreaterThanOrEqual(1_001);
  expect(reads() - afterFirst).toBeLessThan(20);
});

test.each([
  [
    "grew again after a rollback",
    (entries: unknown[]) => {
      entries.splice(5);
      entries.push({ type: "reset_boundary", id: "reset-after-rollback" }, ...rows(8, "regrown"));
    },
    "reset-after-rollback",
  ],
  [
    "rolled back below its only reset entry",
    (entries: unknown[]) => {
      entries.splice(2);
    },
    undefined,
  ],
  [
    "kept its length and changed its last entry",
    (entries: unknown[]) => {
      entries[entries.length - 1] = { type: "reset_boundary", id: "reset-swapped" };
    },
    "reset-swapped",
  ],
] as const)(
  "the newest reset boundary reads the journal again when it %s",
  (_what, change, newest) => {
    const entries = [...rows(2), { type: "reset_boundary", id: "reset-old" }, ...rows(10, "later")];
    const { view } = counted(entries);
    expect(newestResetBoundary(view)).toBe("reset-old");
    change(entries);
    expect(newestResetBoundary(view)).toBe(newest);
  }
);

test("a reset entry without an id is told apart from another by the entry itself", () => {
  const first = { type: "reset_boundary" };
  const second = { type: "reset_boundary" };
  expect(newestResetBoundary([...rows(2), first])).toBe(first);
  expect(newestResetBoundary([...rows(2), first, second])).toBe(second);
  expect(newestResetBoundary(rows(3))).toBeUndefined();
});
