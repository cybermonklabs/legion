import { expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { onRowClock, spawnWithin, spawnWithinAsync } from "@legion/test-fixtures/row-clock";

/**
 * Runs `row` with the target's budget ending `seconds` from now, as a row that starts late reaches
 * it. The end never moves past the end the target already holds, so the child cannot outlive the
 * target's own budget either.
 */
async function endingIn(seconds: number, row: () => Promise<void>): Promise<void> {
  const before = process.env.LEGION_DEADLINE_END;
  const soon = Math.floor(Date.now() / 1_000) + seconds;
  process.env.LEGION_DEADLINE_END = String(
    before === undefined ? soon : Math.min(Number(before), soon)
  );
  try {
    await row();
  } finally {
    if (before === undefined) delete process.env.LEGION_DEADLINE_END;
    else process.env.LEGION_DEADLINE_END = before;
  }
}

/** Outlives every deadline these rows give a child: 2 s of budget, 1.5 s of row clock, 600 ms. */
const SLEEPS_PAST_EVERY_DEADLINE_HERE = ["/bin/sleep", "10"];

test("a child of a row that started late is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async () => {
    await onRowClock(60_000, async () => {
      const started = performance.now();
      await expect(
        spawnWithinAsync(
          { part: "awaited child fact", boundMs: 30_000 },
          SLEEPS_PAST_EVERY_DEADLINE_HERE
        )
      ).rejects.toThrow(
        /^awaited child fact did not end within the \d+ ms left before the end of the target's budget \(LEGION_DEADLINE_END\)/
      );
      expect(performance.now() - started).toBeLessThan(8_000);
    });
  });
}, 60_000);

test("a child a row runs to its end is named at the end of the target's budget too", async () => {
  useRowGuard(60_000);
  await endingIn(2, async () => {
    await onRowClock(60_000, async () => {
      expect(() =>
        spawnWithin({ part: "the child's fact", boundMs: 30_000 }, SLEEPS_PAST_EVERY_DEADLINE_HERE)
      ).toThrow(
        /^the child's fact did not end within the \d+ ms left before the end of the target's budget \(LEGION_DEADLINE_END\)/
      );
    });
  });
}, 60_000);

test("a child bound shorter than the budget still names its own bound", async () => {
  useRowGuard(60_000);
  await endingIn(2, async () => {
    await onRowClock(60_000, async () => {
      await expect(
        spawnWithinAsync(
          { part: "a short child fact", boundMs: 600 },
          SLEEPS_PAST_EVERY_DEADLINE_HERE
        )
      ).rejects.toThrow("a short child fact did not end within its bound of 600 ms");
    });
  });
}, 60_000);

test("a row clock shorter than the budget still names the row's limit", async () => {
  useRowGuard(60_000);
  await onRowClock(6_500, async () => {
    await expect(
      spawnWithinAsync(
        { part: "a bounded row's child fact", boundMs: 30_000 },
        SLEEPS_PAST_EVERY_DEADLINE_HERE
      )
    ).rejects.toThrow(
      /^a bounded row's child fact did not end within the \d+ ms its row's limit of 6500 ms left it/
    );
  });
}, 60_000);
