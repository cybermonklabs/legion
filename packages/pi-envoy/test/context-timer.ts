// The stand-in for the host context's `setTimeout` (`SessionContext.setTimeout`) that the
// extension harness gives each session it starts.
import { AsyncLocalStorage } from "node:async_hooks";

// The time, from the start of the test, at which the timer whose callback runs now was due.
// Bun carries it across the awaits inside that callback too.
const dueOfRunningTimer = new AsyncLocalStorage<number>();

/**
 * A `setTimeout` for a test that lasts milliseconds. A timer due within `horizonMs` of the test's
 * start runs on the next microtask, as such a test sees it end. One due later is left pending, as
 * the host's own clock leaves it. A timer armed inside a timer's callback, before or after an
 * await, is due that callback's time plus its own delay. So a callback that arms itself again,
 * as a poll does, runs only as often as the horizon allows, instead of without end on
 * microtasks, where no macrotask (the row's deadline among them) would run again. Each delay
 * counts as at least 1 ms, so a chain of zero-delay timers ends too. Each run's promise goes in
 * `ran`, which the harness awaits after each test.
 */
export function contextTimeout(
  horizonMs: number,
  ran: Promise<void>[]
): (callback: () => void, delayMs: number) => void {
  return (callback, delayMs) => {
    const due = (dueOfRunningTimer.getStore() ?? 0) + Math.max(delayMs, 1);
    if (due > horizonMs) return;
    ran.push(Promise.resolve().then(() => dueOfRunningTimer.run(due, callback)));
  };
}
