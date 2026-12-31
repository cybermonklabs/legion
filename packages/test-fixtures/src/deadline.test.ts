import { beforeEach, expect, spyOn, test } from "bun:test";
import { declareGuard, markRow, realTimeDeadline, useRowGuard } from "./deadline";
import { restoreEnvironment } from "./environment";

restoreEnvironment(["LEGION_DEADLINE_END"]);
beforeEach(() => {
  delete process.env["LEGION_DEADLINE_END"];
  declareGuard(10_000);
  markRow();
});

test("an expired held wait keeps its first reason when the guard changes", async () => {
  const held = realTimeDeadline("the wait before the guard changes");
  const atomics: {
    notify(array: Int32Array, index: number, count?: number): number;
  } = Atomics;
  const notify = atomics.notify;
  const timeoutWon = spyOn(atomics, "notify").mockImplementation((cell, index, count) => {
    notify(cell, index, count);
    return 0;
  });
  try {
    useRowGuard(12_000);
  } finally {
    timeoutWon.mockRestore();
  }

  expect(held.source).toContain("guard of 10000 ms");
  expect(held.passed()).toBe(true);
  await held.reached;
  const next = realTimeDeadline("the wait under the new guard");
  expect(next.source).toContain("guard of 12000 ms");
  expect(next.passed()).toBe(false);

  useRowGuard(1_000);
  expect(next.passed()).toBe(true);
  await next.reached;
});

test("a live held wait follows the latest guard to its end", async () => {
  const held = realTimeDeadline("the held wait");
  useRowGuard(12_000);
  expect(held.source).toContain("guard of 12000 ms");
  expect(held.passed()).toBe(false);

  useRowGuard(1_000);
  expect(held.source).toContain("guard of 1000 ms");
  expect(held.passed()).toBe(true);
  await held.reached;
});
