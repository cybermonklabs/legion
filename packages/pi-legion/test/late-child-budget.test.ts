import { expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  onRowClock,
  ROW_MARGIN_MS,
  spawnWithin,
  spawnWithinAsync,
} from "@legion/test-fixtures/row-clock";

/**
 * Runs `row` with the target's budget ending `seconds` from now, as a row that starts late reaches
 * it, and gives it the milliseconds left until that end, read from the wall clock apart from the
 * code under test. The end never moves past the end the target already holds, so the child cannot
 * outlive the target's own budget either.
 */
async function endingIn(seconds: number, row: (leftMs: () => number) => Promise<void>) {
  const before = process.env.LEGION_DEADLINE_END;
  const soon = Math.floor(Date.now() / 1_000) + seconds;
  const end = before === undefined ? soon : Math.min(Number(before), soon);
  process.env.LEGION_DEADLINE_END = String(end);
  try {
    await row(() => end * 1_000 - Date.now());
  } finally {
    if (before === undefined) delete process.env.LEGION_DEADLINE_END;
    else process.env.LEGION_DEADLINE_END = before;
  }
}

/** Outlives every deadline these rows give a child: 2 s of budget, 1.5 s of row clock, 600 ms. */
const SLEEPS_PAST_EVERY_DEADLINE_HERE = ["/bin/sleep", "10"];

/** The same sleep in a process the child starts, which holds the child's standard error open. */
const GRANDCHILD_HOLDS_STDERR = ["/bin/sh", "-c", "sleep 10 & wait"];

/** Ends well inside every budget these rows give a child. */
const ENDS_INSIDE_ITS_BUDGET = ["/bin/sleep", "0.5"];

/** How late a kill may be seen after its bound: far less than the 10 s a missed kill takes. */
const SEEN_WITHIN_MS = 2_000;

/**
 * Times `run`, which must fail naming `pattern`, against `givenMs`, the time it was given: it must
 * not fail before that time (less half of it, at most 250 ms), so a bound that gave the child less
 * fails here, and it must fail within SEEN_WITHIN_MS of it, so a wait that outlived its bound fails
 * too. The bound the failure names must be that time as well.
 */
async function killedAfter(
  givenMs: number,
  pattern: RegExp,
  run: () => Promise<unknown>
): Promise<void> {
  const started = performance.now();
  let failure: unknown;
  try {
    await run();
  } catch (error) {
    failure = error;
  }
  const took = performance.now() - started;
  expect(failure).toBeInstanceOf(Error);
  const message = (failure as Error).message;
  expect(message).toMatch(pattern);
  const named = Number(/within (?:the |its bound of )(\d+) ms/.exec(message)?.[1]);
  expect(named).toBeGreaterThanOrEqual(givenMs - 250);
  expect(named).toBeLessThanOrEqual(givenMs + 250);
  expect(took).toBeGreaterThanOrEqual(givenMs - Math.min(250, givenMs / 2));
  expect(took).toBeLessThanOrEqual(givenMs + SEEN_WITHIN_MS);
}

const AT_THE_BUDGET =
  /^\w[^\n]* did not end within the \d+ ms left before the end of the target's budget \(LEGION_DEADLINE_END\)/;

test("a child of a row that started late is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, () =>
        spawnWithinAsync(
          { part: "awaited child fact", boundMs: 30_000 },
          SLEEPS_PAST_EVERY_DEADLINE_HERE
        )
      );
    });
  });
}, 60_000);

test("a child whose own child holds its standard error is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, () =>
        spawnWithinAsync({ part: "awaited child fact", boundMs: 30_000 }, GRANDCHILD_HOLDS_STDERR)
      );
    });
  });
}, 60_000);

test("a child a row runs to its end is named at the end of the target's budget too", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, async () =>
        spawnWithin({ part: "the child's fact", boundMs: 30_000 }, SLEEPS_PAST_EVERY_DEADLINE_HERE)
      );
    });
  });
}, 60_000);

test("a child a row runs to its end, whose own child holds its pipes, is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, async () =>
        spawnWithin({ part: "the child's fact", boundMs: 30_000 }, GRANDCHILD_HOLDS_STDERR)
      );
    });
  });
}, 60_000);

test("a child that ends inside the budget's time left is not killed", async () => {
  useRowGuard(60_000);
  await endingIn(3, async (leftMs) => {
    await onRowClock(60_000, async () => {
      expect(leftMs()).toBeGreaterThan(1_500);
      const awaited = await spawnWithinAsync(
        { part: "an awaited child that ends in time", boundMs: 30_000 },
        ENDS_INSIDE_ITS_BUDGET
      );
      expect(awaited.exitCode).toBe(0);
      const ran = spawnWithin(
        { part: "a child that ends in time", boundMs: 30_000 },
        ENDS_INSIDE_ITS_BUDGET
      );
      expect(ran.exitCode).toBe(0);
    });
  });
}, 60_000);

test("a child bound shorter than the budget still names its own bound", async () => {
  useRowGuard(60_000);
  await endingIn(2, async () => {
    await onRowClock(60_000, async () => {
      await killedAfter(600, /^a short child fact did not end within its bound of 600 ms/, () =>
        spawnWithinAsync(
          { part: "a short child fact", boundMs: 600 },
          SLEEPS_PAST_EVERY_DEADLINE_HERE
        )
      );
    });
  });
}, 60_000);

test("a row clock shorter than the budget still names the row's limit", async () => {
  useRowGuard(60_000);
  const clock = performance.now();
  await onRowClock(6_500, async () => {
    const leftMs = 6_500 - (performance.now() - clock) - ROW_MARGIN_MS;
    await killedAfter(
      leftMs,
      /^a bounded row's child fact did not end within the \d+ ms its row's limit of 6500 ms left it/,
      () =>
        spawnWithinAsync(
          { part: "a bounded row's child fact", boundMs: 30_000 },
          SLEEPS_PAST_EVERY_DEADLINE_HERE
        )
    );
  });
}, 60_000);
