import { expect, test } from "bun:test";
import { deadlineFor, useRowGuard } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { span } from "@legion/test-fixtures/wait";
import { heldUntilNotice } from "./phase-stall-pane";

async function withDeadline(
  run: (setEnd: (wanted: number) => void) => Promise<void>
): Promise<void> {
  const restore = captureEnvironment(["LEGION_DEADLINE_END"]);
  const before = process.env.LEGION_DEADLINE_END;
  try {
    await run((wanted) => {
      const end = before === undefined ? wanted : Math.min(Number(before), wanted);
      process.env.LEGION_DEADLINE_END = String(end);
    });
  } finally {
    restore();
  }
}

async function releasedByTheNotice(seconds: number): Promise<void> {
  await withDeadline(async (setEnd) => {
    setEnd(Math.floor(Date.now() / 1_000) + seconds);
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
  });
}

test("a held reply whose notice comes with less than its 30 s bound left before the deadline is released by the notice", async () => {
  useRowGuard(60_000);
  await releasedByTheNotice(20);
}, 60_000);

test("a held reply whose notice comes with its 30 s bound left before the deadline is released by the notice", async () => {
  useRowGuard(60_000);
  await releasedByTheNotice(50);
}, 60_000);

const ROW_2_WINDOW_MS = 1_000;

const ROW_2_TRIES = 3;

function timedToTheEnd(
  caller: string,
  windowMs: number,
  row: (at: number) => Promise<void>
): Promise<void> {
  return withDeadline(async (setEnd) => {
    for (let tries = 1; ; tries++) {
      setEnd(Math.ceil((Date.now() + windowMs) / 1_000));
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
  });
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
    expect(performance.now()).toBeGreaterThanOrEqual(at - Math.min(250, left / 2));
  });
}, 60_000);
