import { afterEach, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { FOLLOW_SAVE_WAIT_MS, FollowSaves } from "./follow-saves";

afterEach(() => {
  setSystemTime();
  mock.restore();
});

test("the saves of one change share one limit", async () => {
  const start = Date.now();
  setSystemTime(start);
  const armed = spyOn(globalThis, "setTimeout");
  const saves = new FollowSaves();
  const first = Promise.withResolvers<void>();
  const settled = saves.settle(first.promise);
  setSystemTime(start + 1_000);
  first.resolve();
  await settled;
  await saves.settle(Promise.resolve());
  expect(armed.mock.calls.map(([, limitMs]) => limitMs)).toEqual([
    FOLLOW_SAVE_WAIT_MS,
    FOLLOW_SAVE_WAIT_MS - 1_000,
  ]);
  expect(saves.isLate).toBe(false);
});
