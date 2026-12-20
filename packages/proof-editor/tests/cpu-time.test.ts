/**
 * The growth check's own arithmetic, read at a synthetic cost: this row runs no parse.
 *
 * `costGrewTooFast`'s check is `full > slack * step * small`. A cost linear in its input grows
 * about `step` times across the step, a quadratic one about `step * step`, so the step must be
 * greater than the slack before a quadratic's growth can clear the bound of `slack * step` at all.
 *
 * The step and the slack are read from ./cpu-time, never copied here, so this file checks the
 * arithmetic the rows in tests/heavy-bodies.test.ts and tests/nested-directive.test.ts use: raise
 * `linearSlack` to 8 there and the quadratic row below goes red.
 */

import { expect, test } from "bun:test";
import { costGrewTooFast, growthStep } from "./cpu-time";

/** The small side of a step. `costGrewTooFast` reads the two costs as a ratio, not as bytes. */
const smallSize = 1;

/** A cost that grows with the square of its input: what the broken parsers cost. */
function quadraticCost(size: number): number {
  return size * size;
}

test("a cost that grows with the square of the input fails at this file's step and slack", () => {
  // Quadratic growth across the step is 8 times 8, which is 64, past the bound of 32. This is
  // the direction the check exists for: a healthy parse and a quadratic one fall either side of
  // 32.
  const full = quadraticCost(smallSize * growthStep);
  expect(costGrewTooFast(quadraticCost(smallSize), full)).toBe(true);
});
