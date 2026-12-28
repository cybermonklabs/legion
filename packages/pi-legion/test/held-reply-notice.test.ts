import { expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { heldUntilNotice } from "./phase-stall-pane";

async function endingIn(seconds: number, run: () => Promise<void>): Promise<void> {
  const before = process.env.LEGION_DEADLINE_END;
  const soon = Math.floor(Date.now() / 1_000) + seconds;
  process.env.LEGION_DEADLINE_END = String(
    before === undefined ? soon : Math.min(Number(before), soon)
  );
  try {
    await run();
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
    await expect(heldUntilNotice(Promise.withResolvers<void>().promise)).rejects.toThrow(
      "settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"
    );
  });
}, 60_000);
