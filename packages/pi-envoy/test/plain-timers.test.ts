import { afterEach, expect, spyOn, test } from "bun:test";
import { plainTimers } from "../src/session-timers";
import { holdPlainTimers, letPlainTimersRun } from "./plain-timers";
import { currentRow, rowScope } from "./row-scope";

afterEach(letPlainTimersRun);

test("work that an ended row left behind starts no timer in the row that runs now", () => {
  holdPlainTimers();
  const started: unknown[] = [];
  const clock = spyOn(globalThis, "setTimeout").mockImplementation(((_: () => void, ms: number) => {
    started.push(ms);
  }) as never);
  try {
    rowScope.run(currentRow - 1, () => plainTimers.setTimeout(() => undefined, 1));
    rowScope.run(currentRow, () => plainTimers.setTimeout(() => undefined, 2));
  } finally {
    clock.mockRestore();
  }
  expect(started).toEqual([2]);
});
