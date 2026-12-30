import { expect, test } from "bun:test";
import { deadlineFor, useRowGuard } from "@legion/test-fixtures/deadline";
import { heldUntilNotice } from "./phase-stall-pane";

async function endingIn(seconds: number, run: (endMs: number) => Promise<void>): Promise<void> {
  const before = process.env.LEGION_DEADLINE_END;
  const soon = Math.floor(Date.now() / 1_000) + seconds;
  const end = before === undefined ? soon : Math.min(Number(before), soon);
  process.env.LEGION_DEADLINE_END = String(end);
  try {
    await run(end * 1_000);
  } finally {
    if (before === undefined) delete process.env.LEGION_DEADLINE_END;
    else process.env.LEGION_DEADLINE_END = before;
  }
}

test("a held reply whose notice comes with less than its 30 s bound left before the deadline is released by the notice", async () => {
  useRowGuard(60_000);
  await endingIn(20, async () => {
    const notice = Promise.withResolvers<void>();
    const held = heldUntilNotice(notice.promise);
    notice.resolve();
    await held;
  });
}, 60_000);

/**
 * The interval row 2 times the wait over. A wait that reaches the end and one that rejects at once
 * are told apart by when the rejection is seen, so the row needs an interval it can measure: with
 * none, an immediate rejection is indistinguishable from a correct wait.
 */
const ROW_2_WINDOW_MS = 1_000;

const ROW_2_TRIES = 3;

/**
 * Runs `row` with at least `windowMs` left before `LEGION_DEADLINE_END`, and gives it the deadline
 * the row's waits reach. The end never moves past the end the target already holds, so the wait
 * still cannot outlive the target's budget; where that end leaves less than `windowMs`, no wait can
 * be timed against it, so the row says the timing is unknown instead of passing.
 */
async function timedToTheEnd(
  caller: string,
  windowMs: number,
  row: (at: number) => Promise<void>
): Promise<void> {
  const before = process.env.LEGION_DEADLINE_END;
  const held = before === undefined ? undefined : Number(before);
  try {
    for (let tries = 1; ; tries++) {
      const wanted = Math.ceil((Date.now() + windowMs) / 1_000);
      process.env.LEGION_DEADLINE_END = String(
        held === undefined ? wanted : Math.min(held, wanted)
      );
      const { at, left } = deadlineFor(performance.now(), caller);
      if (left >= windowMs) return await row(at);
      if (tries === ROW_2_TRIES) {
        throw new Error(
          `${caller}: ${Math.round(left)} ms were left before the end of the target's budget on ` +
            `each of ${tries} tries, fewer than the ${windowMs} ms this row times a wait over, so ` +
            "whether the wait lasted to the end is unknown, not proved"
        );
      }
    }
  } finally {
    if (before === undefined) delete process.env.LEGION_DEADLINE_END;
    else process.env.LEGION_DEADLINE_END = before;
  }
}

test("a held reply whose notice never comes, with less than its 30 s bound left, fails at the deadline naming the notice", async () => {
  useRowGuard(60_000);
  await timedToTheEnd("held-reply-notice row 2", ROW_2_WINDOW_MS, async (at) => {
    const left = at - performance.now();
    if (left <= 0) {
      throw new Error(
        `held-reply-notice row 2: the end was already ${Math.round(-left)} ms past when the wait ` +
          "started, so whether the wait lasted to it is unknown, not proved"
      );
    }
    await expect(heldUntilNotice(Promise.withResolvers<void>().promise)).rejects.toThrow(
      "settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"
    );
    // Never more than half the interval the wait had: with a fixed 250 ms, an interval of 250 ms
    // or less put the bound behind the wait's own start, where an immediate rejection passed.
    expect(performance.now()).toBeGreaterThanOrEqual(at - Math.min(250, left / 2));
  });
}, 60_000);
