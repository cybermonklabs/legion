import { afterEach, describe, expect, jest, mock, setSystemTime, spyOn, test } from "bun:test";
import {
  CHANGE_WAIT_MS,
  FOLLOW_SAVE_WAIT_MS,
  FollowSaves,
  UnchangedError,
} from "./follow-saves";

afterEach(() => {
  jest.useRealTimers();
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

describe("the wait before a change", () => {
  const TURN =
    "the call waited 15 seconds for an earlier change of the same topics, so the session changed nothing";
  const READ =
    "the call waited 15 seconds for the session's saved records, so the session changed nothing";

  const answerOf = (wait: Promise<void>): Promise<unknown> => wait.catch((error: unknown) => error);

  test("ends at 15 seconds, and says that nothing changed", async () => {
    jest.useFakeTimers();
    const saves = new FollowSaves(undefined, CHANGE_WAIT_MS);
    const answer = answerOf(saves.untilTurn(new Promise(() => undefined)));
    jest.advanceTimersByTime(CHANGE_WAIT_MS - 1);
    expect(jest.getTimerCount()).toBe(1);
    jest.advanceTimersByTime(1);
    expect(await answer).toEqual(new UnchangedError(TURN));
  });

  test("has one limit for the turn and the read of the records together", async () => {
    jest.useFakeTimers();
    const saves = new FollowSaves(undefined, CHANGE_WAIT_MS);
    const before = Promise.withResolvers<void>();
    const turn = saves.untilTurn(before.promise);
    jest.advanceTimersByTime(10_000);
    before.resolve();
    await turn;
    const answer = answerOf(saves.untilRead(new Promise(() => undefined)));
    jest.advanceTimersByTime(4_999);
    expect(jest.getTimerCount()).toBe(1);
    jest.advanceTimersByTime(1);
    expect(await answer).toEqual(new UnchangedError(READ));
  });

  test("has no limit where the caller gives none", async () => {
    jest.useFakeTimers();
    const before = Promise.withResolvers<void>();
    const turn = new FollowSaves().untilTurn(before.promise);
    expect(jest.getTimerCount()).toBe(0);
    before.resolve();
    await turn;
  });
});
