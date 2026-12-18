import { describe, expect, test } from "bun:test";
import { contextTimeout } from "./context-timer";

/** Resolves once the event loop runs a macrotask queued now. */
function nextMacrotask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

// The host's `setTimeout` stand-in runs a timer within the horizon at once, as a test that lasts
// milliseconds sees it end, and leaves one further out pending. A callback that arms its timer
// again from inside itself, as a poll does, is the case it must keep bounded: run at once each
// time, it would run without end on microtasks, so no macrotask (the row's deadline among them)
// would run again, and each run would add to the list the harness awaits.
describe("the session context's timer stand-in", () => {
  // Each chain below stops itself at this many runs, so a stand-in that runs it without end still
  // ends the test, with that count.
  const STOP = 10_000;

  test("a callback that arms its own timer again runs no more often than the horizon allows", async () => {
    const ran: Promise<void>[] = [];
    const setTimeout = contextTimeout(1_000, ran);
    let runs = 0;
    let runsAtMacrotask: number | undefined;
    const poll = () => {
      runs += 1;
      if (runs < STOP) setTimeout(poll, 1_000);
    };
    setTimeout(poll, 1_000);
    const macrotask = nextMacrotask().then(() => {
      runsAtMacrotask = runs;
    });

    await macrotask;
    await Promise.all(ran);
    expect({ runs, runsAtMacrotask, awaited: ran.length }).toEqual({
      runs: 1,
      runsAtMacrotask: 1,
      awaited: 1,
    });
  });

  test("a chain of zero-delay timers ends within the horizon", async () => {
    const ran: Promise<void>[] = [];
    const setTimeout = contextTimeout(1_000, ran);
    let runs = 0;
    const again = () => {
      runs += 1;
      if (runs < STOP) setTimeout(again, 0);
    };
    setTimeout(again, 0);
    await nextMacrotask();
    await Promise.all(ran);

    expect(runs).toBe(1_000);
  });

  test("a timer armed after an await in a callback keeps that callback's time", async () => {
    const ran: Promise<void>[] = [];
    const setTimeout = contextTimeout(1_000, ran);
    const seen: string[] = [];
    const settled = Promise.withResolvers<void>();
    setTimeout(async () => {
      seen.push("first");
      await Promise.resolve();
      setTimeout(() => seen.push("second"), 600);
      settled.resolve();
    }, 600);
    await settled.promise;
    await nextMacrotask();
    await Promise.all(ran);

    expect(seen).toEqual(["first"]);
  });

  test("a timer armed after an await in a callback runs when that callback's time plus its delay is within the horizon", async () => {
    const ran: Promise<void>[] = [];
    const setTimeout = contextTimeout(1_000, ran);
    const seen: string[] = [];
    const settled = Promise.withResolvers<void>();
    setTimeout(async () => {
      seen.push("first");
      await Promise.resolve();
      setTimeout(() => seen.push("second"), 600);
      settled.resolve();
    }, 400);
    await settled.promise;
    await nextMacrotask();
    await Promise.all(ran);

    expect({ seen, awaited: ran.length }).toEqual({ seen: ["first", "second"], awaited: 2 });
  });

  test("timers armed outside any callback run within the horizon and stay pending past it", async () => {
    const ran: Promise<void>[] = [];
    const setTimeout = contextTimeout(1_000, ran);
    const seen: number[] = [];
    for (const delay of [0, 500, 1_000, 1_001]) setTimeout(() => seen.push(delay), delay);
    await Promise.all(ran);

    expect(seen).toEqual([0, 500, 1_000]);
  });
});
