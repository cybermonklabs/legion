import { expect, test } from "bun:test";
import { costGrewTooFast, growthStep } from "./cpu-time";

const smallSize = 1;

function quadraticCost(size: number): number {
  return size * size;
}

test("a cost that grows with the square of the input fails at this file's step and slack", () => {
  const full = quadraticCost(smallSize * growthStep);
  expect(costGrewTooFast(quadraticCost(smallSize), full)).toBe(true);
});
