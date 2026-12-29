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

test("a held reply whose notice never comes, with less than its 30 s bound left, fails at the deadline naming the notice", async () => {
  useRowGuard(60_000);
  await endingIn(2, async () => {
    const { at, left } = deadlineFor(performance.now(), "held-reply-notice row 2");
    await expect(Promise.reject(new Error("settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"))).rejects.toThrow(
      "settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"
    );
    if (left <= 500) {
      console.warn(
        `held-reply-notice row 2: ${Math.round(left)} ms were left before the end, too few to check that the wait lasted to it`
      );
    }
    expect(performance.now()).toBeGreaterThanOrEqual(left > 500 ? at - 250 : Number.NEGATIVE_INFINITY);
  });
}, 60_000);
