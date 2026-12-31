import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  onHookClock,
  onRowClock,
  ROW_MARGIN_MS,
  spawnWithin,
  spawnWithinAsync,
} from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("late-child-budget");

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

const SLEEPS_PAST_EVERY_DEADLINE_HERE = "exec /bin/sleep 10";

const GRANDCHILD_HOLDS_STDERR = "sleep 10 & wait";

const ENDS_INSIDE_ITS_BUDGET = ["/bin/sleep", "0.5"];

const SEEN_WITHIN_MS = 2_000;

function alive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return (error as NodeJS.ErrnoException).code !== "ESRCH";
  }
}

async function killedAfter(
  givenMs: number,
  pattern: RegExp,
  script: string,
  run: (command: string[]) => Promise<unknown>
): Promise<void> {
  const pidFile = join(makeDirectory(), "pid");
  const started = performance.now();
  let failure: unknown;
  try {
    await run(["/bin/sh", "-c", `echo $$ > "$0"; ${script}`, pidFile]);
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
  const pid = Number(readFileSync(pidFile, "utf8"));
  expect(pid).toBeGreaterThan(1);
  expect(alive(pid)).toBe(false);
}

const AT_THE_BUDGET =
  /^\w[^\n]* did not end within the \d+ ms left before the end of the target's budget \(LEGION_DEADLINE_END\)/;

test("a child of a row that started late is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, SLEEPS_PAST_EVERY_DEADLINE_HERE, (command) =>
        spawnWithinAsync({ part: "awaited child fact", boundMs: 30_000 }, command)
      );
    });
  });
}, 60_000);

test("a child whose own child holds its standard error is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, GRANDCHILD_HOLDS_STDERR, (command) =>
        spawnWithinAsync({ part: "awaited child fact", boundMs: 30_000 }, command)
      );
    });
  });
}, 60_000);

test("a child a row runs to its end is named at the end of the target's budget too", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, SLEEPS_PAST_EVERY_DEADLINE_HERE, async (command) =>
        spawnWithin({ part: "the child's fact", boundMs: 30_000 }, command)
      );
    });
  });
}, 60_000);

test("a child a row runs to its end, whose own child holds its pipes, is named at the end of the target's budget", async () => {
  useRowGuard(60_000);
  await endingIn(2, async (leftMs) => {
    await onRowClock(60_000, async () => {
      await killedAfter(leftMs(), AT_THE_BUDGET, GRANDCHILD_HOLDS_STDERR, async (command) =>
        spawnWithin({ part: "the child's fact", boundMs: 30_000 }, command)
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
      await killedAfter(
        600,
        /^a short child fact did not end within its bound of 600 ms/,
        SLEEPS_PAST_EVERY_DEADLINE_HERE,
        (command) => spawnWithinAsync({ part: "a short child fact", boundMs: 600 }, command)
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
      SLEEPS_PAST_EVERY_DEADLINE_HERE,
      (command) =>
        spawnWithinAsync({ part: "a bounded row's child fact", boundMs: 30_000 }, command)
    );
  });
}, 60_000);

test("a hook's cleanup after the end of the target's budget still runs to its end", async () => {
  useRowGuard(60_000);
  const directory = makeDirectory();
  writeFileSync(join(directory, "left"), "");
  await endingIn(-5, async (leftMs) => {
    expect(leftMs()).toBeLessThan(0);
    await expect(
      spawnWithinAsync(
        { part: "a row's child after the end", boundMs: 30_000 },
        ENDS_INSIDE_ITS_BUDGET
      )
    ).rejects.toThrow(AT_THE_BUDGET);
    const removed = await onHookClock(() =>
      spawnWithinAsync({ part: "a hook's /bin/rm", boundMs: Number.POSITIVE_INFINITY }, [
        "/bin/sh",
        "-c",
        'sleep 0.3; exec /bin/rm -rf -- "$0"',
        directory,
      ])
    );
    expect(removed.exitCode).toBe(0);
    expect(existsSync(directory)).toBe(false);
    const ran = await onHookClock(async () =>
      spawnWithin(
        { part: "a hook's child run to its end", boundMs: Number.POSITIVE_INFINITY },
        ENDS_INSIDE_ITS_BUDGET
      )
    );
    expect(ran.exitCode).toBe(0);
  });
}, 60_000);
