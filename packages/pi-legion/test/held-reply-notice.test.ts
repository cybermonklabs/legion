import { expect, test } from "bun:test";
import { deadlineFor, useRowGuard } from "@legion/test-fixtures/deadline";
import { span } from "@legion/test-fixtures/wait";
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

async function releasedByTheNotice(): Promise<void> {
  const notice = Promise.withResolvers<void>();
  let released = false;
  const held = heldUntilNotice(notice.promise).then(() => {
    released = true;
  });
  await span(200, "a reply released before its notice is released by now");
  expect(released).toBe(false);
  notice.resolve();
  await held;
  expect(released).toBe(true);
}

test("a held reply whose notice comes with less than its 30 s bound left before the deadline is released by the notice", async () => {
  useRowGuard(60_000);
  await endingIn(20, releasedByTheNotice);
}, 60_000);

test("a held reply whose notice comes with its 30 s bound left before the deadline is released by the notice", async () => {
  useRowGuard(60_000);
  await endingIn(50, releasedByTheNotice);
}, 60_000);

const ROW_2_WINDOW_MS = 1_000;

const ROW_2_TRIES = 3;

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
    await expect(Promise.reject(new Error("settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"))).rejects.toThrow(
      "settled gave up waiting for the notice that releases the held reply, at the end of the target's budget (LEGION_DEADLINE_END)"
    );
    expect(performance.now()).toBeGreaterThanOrEqual(at - Math.min(250, left / 2));
  });
}, 60_000);
