import { spyOn } from "bun:test";
import { plainTimers } from "../src/session-timers";
import { fromEndedRow, rowCheck } from "./row-scope";

interface HeldPlainTimer {
  readonly run: () => void;
  readonly delayMs: number;
  stopped: boolean;
  routed?: unknown;
}

interface PlainIntervalRoute {
  readonly setInterval: (run: () => void, delayMs: number) => unknown;
  readonly clearTimer: (handle: never) => void;
}

const heldPlainIntervals: HeldPlainTimer[] = [];
let heldPlainTimeouts: HeldPlainTimer[] | undefined;
let plainIntervalRoute: PlainIntervalRoute | undefined;
const plainTimerSpies: { mockRestore(): void }[] = [];

export function holdPlainTimers(): void {
  letPlainTimersRun();
  plainTimerSpies.push(
    spyOn(plainTimers, "setInterval").mockImplementation((run, delayMs) => {
      const held: HeldPlainTimer = { run, delayMs, stopped: false };
      heldPlainIntervals.push(held);
      held.routed = plainIntervalRoute?.setInterval(() => {
        if (!held.stopped) run();
      }, delayMs);
      return held as unknown as Timer;
    }),
    spyOn(plainTimers, "clearInterval").mockImplementation((handle) => {
      const held = handle as unknown as HeldPlainTimer;
      held.stopped = true;
      if (held.routed !== undefined) plainIntervalRoute?.clearTimer(held.routed as never);
    }),
    spyOn(plainTimers, "setTimeout").mockImplementation((run, delayMs) => {
      const held: HeldPlainTimer = { run, delayMs, stopped: false };
      if (fromEndedRow()) return held as unknown as Timer;
      if (heldPlainTimeouts === undefined) {
        const ownRow = rowCheck();
        return setTimeout(() => {
          if (ownRow()) run();
        }, delayMs);
      }
      heldPlainTimeouts.push(held);
      return held as unknown as Timer;
    })
  );
}

export function letPlainTimersRun(): void {
  for (const spy of plainTimerSpies.splice(0)) spy.mockRestore();
  heldPlainIntervals.length = 0;
  heldPlainTimeouts = undefined;
  plainIntervalRoute = undefined;
}

export function routePlainIntervals(route: PlainIntervalRoute): void {
  plainIntervalRoute = route;
}

export function plainIntervals(): (() => void)[] {
  return heldPlainIntervals.filter((held) => !held.stopped).map((held) => held.run);
}

export function holdPlainTimeouts() {
  const timeouts: HeldPlainTimer[] = [];
  heldPlainTimeouts = timeouts;
  return {
    timeouts,
    elapse: async (): Promise<void> => {
      for (const { run } of timeouts.splice(0)) await run();
    },
  };
}
