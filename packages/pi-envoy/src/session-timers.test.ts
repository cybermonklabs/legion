import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { managedTimersStandIn } from "../test/stand-in-host";
import { countedInterval, passiveInterval, passiveTimeout, plainTimers } from "./session-timers";

const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function holdPlain() {
  const held: (() => void)[] = [];
  const cleared: unknown[] = [];
  spies.push(
    spyOn(plainTimers, "setInterval").mockImplementation((run) => {
      held.push(run);
      return run as unknown as Timer;
    }),
    spyOn(plainTimers, "clearInterval").mockImplementation((handle) => void cleared.push(handle)),
    spyOn(plainTimers, "setTimeout").mockImplementation((run) => {
      held.push(run);
      return run as unknown as Timer;
    })
  );
  return { held, cleared };
}

describe("a counted interval", () => {
  test("shows in the host's pendingWork() until it is stopped, and runs nothing after", () => {
    const host = managedTimersStandIn();
    let runs = 0;
    const stop = countedInterval(
      host,
      () => {
        runs += 1;
      },
      1_000
    );
    expect(host.pendingWork().earliestWakeup).not.toBeNull();
    host.tick();
    expect(runs).toBe(1);

    stop();
    expect(host.pendingWork().earliestWakeup).toBeNull();
    host.tick();
    expect(runs).toBe(1);
  });

  test("on a host that cannot clear its timers runs nothing once stopped", () => {
    const calls: (() => void)[] = [];
    let runs = 0;
    const stop = countedInterval(
      { setInterval: (run: () => void) => void calls.push(run) },
      () => {
        runs += 1;
      },
      1_000
    );
    stop();
    for (const call of calls) call();
    expect(runs).toBe(0);
  });
});

describe("a passive timer", () => {
  test("never shows in the host's pendingWork()", () => {
    const host = managedTimersStandIn();
    const { held } = holdPlain();
    passiveInterval(
      () => undefined,
      1_000,
      () => undefined
    );
    passiveTimeout(
      () => undefined,
      100,
      () => undefined
    );
    expect(held).toHaveLength(2);
    expect(host.pendingWork().earliestWakeup).toBeNull();
  });

  test("hands a throw and a rejection to its own catch, and keeps running", async () => {
    const { held } = holdPlain();
    const failed: string[] = [];
    let beat = 0;
    passiveInterval(
      () => {
        beat += 1;
        if (beat === 1) throw new Error("thrown");
        if (beat === 2) return Promise.reject(new Error("rejected"));
        return undefined;
      },
      1_000,
      (error) => failed.push((error as Error).message)
    );
    for (let tick = 0; tick < 3; tick += 1) held[0]?.();
    const { promise, resolve } = Promise.withResolvers<void>();
    setImmediate(resolve);
    await promise;
    expect(failed).toEqual(["thrown", "rejected"]);
    expect(beat).toBe(3);
  });

  test("stopped, clears its timer and runs nothing if the clock still calls it", () => {
    const { held, cleared } = holdPlain();
    let runs = 0;
    const stop = passiveInterval(
      () => {
        runs += 1;
      },
      1_000,
      () => undefined
    );
    stop();
    held[0]?.();
    expect(cleared).toHaveLength(1);
    expect(runs).toBe(0);
  });
});
