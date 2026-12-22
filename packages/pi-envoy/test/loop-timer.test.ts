import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { type LoopBlock, overlaps, startLoopTimer } from "./loop-timer";

/** Holds the event loop for `ms`. */
function block(ms: number): void {
  const end = performance.now() + ms;
  while (performance.now() < end) {}
}

/** Resolves just after the timer's next tick, which writes nothing for a free loop. */
function afterTick(ticks: (() => void)[]): Promise<void> {
  return new Promise((resolve) => ticks.push(resolve));
}

// The live-stop case's Stop window: a block that begins just after the Stop, where the stopped
// turn's end runs, is stamped at the tick before it, before the Stop, and must still count.
test("a block that begins 10 ms after a Stop pressed between two ticks is counted in the Stop's span, at no less than its length", async () => {
  const blocks: LoopBlock[] = [];
  const ticks: (() => void)[] = [];
  const stop = startLoopTimer((logged) => {
    if (logged.ms > 0) blocks.push(logged);
  });
  // A second timer on the same tick period wakes the case just after the loop timer's tick.
  const waker = setInterval(() => ticks.shift()?.(), 50);
  try {
    await afterTick(ticks);
    block(30);
    const pressedAt = Date.now();
    block(10);
    block(2_500);
    await until("the timer logs the block", () => blocks.some((logged) => logged.ms >= 1_000));
    const windowEnd = pressedAt + 10_000;
    const counted = blocks.filter(
      (logged) => logged.ms >= 1_000 && overlaps(logged, pressedAt, windowEnd)
    );
    expect(counted).toHaveLength(1);
    expect(counted[0]?.at).toBeLessThan(pressedAt);
    expect(counted[0]?.ms).toBeGreaterThanOrEqual(2_500);
  } finally {
    clearInterval(waker);
    stop();
  }
});

test("a block counts in a span only where the two overlap", () => {
  const start = 10_000;
  const end = 20_000;
  // Ends just before the span, or begins just after it: no part of it falls in the span.
  expect(overlaps({ at: 8_000, ms: 1_999 }, start, end)).toBe(false);
  expect(overlaps({ at: 20_001, ms: 5_000 }, start, end)).toBe(false);
  // Runs into the span, lies in it, begins at its end, or holds the whole of it.
  expect(overlaps({ at: 8_000, ms: 2_000 }, start, end)).toBe(true);
  expect(overlaps({ at: 12_000, ms: 1_000 }, start, end)).toBe(true);
  expect(overlaps({ at: 20_000, ms: 1_000 }, start, end)).toBe(true);
  expect(overlaps({ at: 9_000, ms: 30_000 }, start, end)).toBe(true);
});
