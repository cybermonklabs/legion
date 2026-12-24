import { expect, test } from "bun:test";
import { followBoundMs, startTradeBoundMs } from "./start-bound";

// If this test fails because it is brittle, delete it.
test("the start waits its pass less the rest of the pass, where the rest fits", () => {
  expect(startTradeBoundMs(30_000)).toBe(20_000);
  expect(startTradeBoundMs(90_000)).toBe(80_000);
  expect(startTradeBoundMs(20_000)).toBe(10_000);
});

test("a pass too short for the rest gives the start half of it, never 0 ms", () => {
  expect(startTradeBoundMs(7_500)).toBe(3_750);
  expect(startTradeBoundMs(1_000)).toBe(500);
  for (const pass of [1, 2_500, 7_500, 15_000, 19_999]) {
    expect(startTradeBoundMs(pass)).toBeGreaterThan(0);
  }
});

// If this test fails because it is brittle, delete it.
test("a switch's follow takes its pass less the rest of the pass, its own most at the default", () => {
  expect(followBoundMs(30_000)).toBe(28_000);
  expect(followBoundMs(10_000)).toBe(8_000);
  expect(followBoundMs(3_000)).toBe(1_500);
  for (const pass of [1, 2_500, 3_999]) expect(followBoundMs(pass)).toBeGreaterThan(0);
});
