import { jest } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";

const BUN_DEFAULT_GUARD_MS = 5_000;

let timeOrigin: number | undefined = jest.isFakeTimers() ? undefined : performance.timeOrigin;

let realmClock: (() => number) | undefined;

function realOrigin(): number {
  if (timeOrigin === undefined && !jest.isFakeTimers()) timeOrigin = performance.timeOrigin;
  if (timeOrigin === undefined) {
    throw new Error(
      "@legion/test-fixtures/deadline was first loaded under jest.useFakeTimers(), which moves " +
        "performance.timeOrigin, so it cannot read the real clock: import it before the fake clock starts"
    );
  }
  return timeOrigin;
}

/** Now, in performance.now() milliseconds of the real clock, also while Bun's fake clock runs. */
export function realNow(): number {
  const origin = realOrigin();
  if (performance.timeOrigin === origin) return performance.now();
  realmClock ??= runInNewContext("() => Date.now()") as () => number;
  return realmClock() - origin;
}

export interface Runner {
  readonly inBunTest: boolean;
  readonly guardMs: number;
}

export interface Deadline {
  readonly at: number;
  readonly left: number;
  readonly source: string;
}

export function runnerFrom(args: readonly string[], declaredGuardMs: number | undefined): Runner {
  const inBunTest = args.slice(1).find((arg) => !arg.startsWith("-")) === "test";
  if (declaredGuardMs !== undefined) return { inBunTest, guardMs: declaredGuardMs };
  let timeout: string | undefined;
  for (const [index, arg] of args.entries()) {
    if (arg === "--timeout") timeout = args[index + 1];
    else if (arg.startsWith("--timeout=")) timeout = arg.slice("--timeout=".length);
  }
  if (timeout === undefined) return { inBunTest, guardMs: BUN_DEFAULT_GUARD_MS };
  const guardMs = Number(timeout);
  if (!Number.isInteger(guardMs) || guardMs < 0) {
    throw new Error(`the command line's --timeout is ${JSON.stringify(timeout)}, not milliseconds`);
  }
  return { inBunTest, guardMs };
}

function psCommandLine(pid: number): string[] {
  const run = Bun.spawnSync(["ps", "-ww", "-o", "args=", "-p", String(pid)]);
  if (run.exitCode !== 0) {
    throw new Error(
      `could not read the command line of process ${pid}: \`ps -ww -o args= -p ${pid}\` ` +
        `exited ${run.exitCode}: ${run.stderr.toString().trim()}`
    );
  }
  return run.stdout.toString().trim().split(/\s+/);
}

/** This process's own command line, from /proc or else from ps. */
export function ownCommandLine(): string[] {
  if (!existsSync("/proc/self/cmdline")) return psCommandLine(process.pid);
  return readFileSync("/proc/self/cmdline", "utf8")
    .split("\0")
    .filter((arg) => arg !== "");
}

export function isParallelWorker(): boolean {
  return ownCommandLine().includes("--test-worker");
}

let runner: Runner | undefined;

let declaredGuardMs: number | undefined;

export function declareGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms < 0) {
    throw new Error(`declareGuard needs whole milliseconds, not ${JSON.stringify(ms)}`);
  }
  declaredGuardMs = ms;
  runner = undefined;
}

let newestMark: number | undefined;

let rowGuardMs: number | undefined;

export function useRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(`useRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`);
  }
  rowGuardMs = ms;
  if (newestMark !== undefined) {
    if (markAlarm !== undefined) Atomics.notify(markAlarm.cell, 0);
    const { at } = deadlineFor(newestMark, "the row-deadline preload");
    markAlarm = Number.isFinite(at) ? alarmAfter(at - realNow()) : undefined;
  }
}

export function restartRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(
      `restartRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`
    );
  }
  if (newestMark !== undefined) newestMark = realNow();
  useRowGuard(ms);
}

/** A real-time alarm, which Bun's fake clock does not hold; Atomics.notify on its cell stops it. */
export interface Alarm {
  readonly cell: Int32Array;
  passed: boolean;
  readonly reached: Promise<void>;
}

type WaitAsyncResult =
  | { readonly async: false; readonly value: string }
  | { readonly async: true; readonly value: Promise<string> };

const atomics = Atomics as unknown as {
  readonly waitAsync: (
    array: Int32Array,
    index: number,
    value: number,
    timeoutMs: number
  ) => WaitAsyncResult;
};

/** An alarm that passes after ms milliseconds of real time. */
export function alarmAfter(ms: number): Alarm {
  const cell = new Int32Array(new SharedArrayBuffer(4));
  const reached = Promise.withResolvers<void>();
  const alarm: Alarm = { cell, passed: false, reached: reached.promise };
  const waited = atomics.waitAsync(cell, 0, 0, Math.max(0, ms));
  if (!waited.async) {
    if (waited.value === "timed-out") {
      alarm.passed = true;
      reached.resolve();
    }
    return alarm;
  }
  void waited.value.then((outcome) => {
    if (outcome !== "timed-out") return;
    alarm.passed = true;
    reached.resolve();
  });
  return alarm;
}

let markAlarm: Alarm | undefined;

export function markRow(): void {
  rowGuardMs = undefined;
  newestMark = realNow();
  if (markAlarm !== undefined) Atomics.notify(markAlarm.cell, 0);
  const { at } = deadlineFor(newestMark, "the row-deadline preload");
  markAlarm = Number.isFinite(at) ? alarmAfter(at - newestMark) : undefined;
}

export function realTimeDeadline(caller: string): {
  readonly passed: () => boolean;
  readonly reached: Promise<void>;
  readonly source: string;
} {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (!runner.inBunTest) {
    throw new Error(`${caller} waits on Bun's fake clock, which only \`bun test\` runs`);
  }
  const now = realNow();
  const { at, source } = deadlineFor(newestMark ?? now, caller);
  const never = new Promise<void>(() => undefined);
  if (!Number.isFinite(at)) return { passed: () => false, reached: never, source };
  const alarm = newestMark === undefined ? alarmAfter(at - now) : markAlarm;
  return { passed: () => alarm?.passed === true, reached: alarm?.reached ?? never, source };
}

/**
 * The end of the target's budget (LEGION_DEADLINE_END, whole epoch seconds), in performance.now()
 * milliseconds, or undefined where nothing exported it.
 */
export function targetEndAt(): number | undefined {
  const end = process.env["LEGION_DEADLINE_END"];
  if (end === undefined || end === "") return undefined;
  if (!/^[0-9]+$/.test(end)) {
    throw new Error(
      `LEGION_DEADLINE_END is ${JSON.stringify(end)}, not the whole epoch seconds that ` +
        "bazel/sh/deadline.sh or bazel/bun/runner.sh exports as the end of the target's budget"
    );
  }
  return Number(end) * 1_000 - realOrigin();
}

export function deadlineFor(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (runner.inBunTest) {
    const end = targetEndAt();
    const endSource =
      "at the end of the target's budget (LEGION_DEADLINE_END), 5 s before its TERM";
    const guard = rowGuardMs ?? runner.guardMs;
    if (guard === 0) {
      if (end === undefined) {
        return {
          at: Number.POSITIVE_INFINITY,
          left: Number.POSITIVE_INFINITY,
          source: "with no deadline (bun test --timeout 0)",
        };
      }
      return { at: end, left: end - start, source: `${endSource} (bun test --timeout 0)` };
    }
    const margin = Math.max(1_000, guard / 20);
    const counted =
      newestMark === undefined
        ? ", counted from the wait's own start because no row-deadline preload took a mark"
        : "";
    const at = (newestMark ?? start) + guard - margin;
    const guardSource =
      `${margin} ms before the row's guard of ${guard} ms ` +
      `(${rowGuardMs !== undefined ? "useRowGuard" : "bun test --timeout"})${counted}`;
    if (end !== undefined && end < at) {
      return { at: end, left: end - start, source: `${endSource}, sooner than ${guardSource}` };
    }
    return { at, left: at - start, source: guardSource };
  }
  const proof = process.env["LEGION_PROOF_DEADLINE_MS"];
  if (proof === undefined || proof === "") {
    throw new Error(
      `${caller} has no deadline to end by: this process is not \`bun test\`, and ` +
        "LEGION_PROOF_DEADLINE_MS (epoch milliseconds, which a proof's script sets for its Bun " +
        "drivers) is not set"
    );
  }
  const deadline = new Date(Number(proof));
  if (Number.isNaN(deadline.getTime())) {
    throw new Error(`LEGION_PROOF_DEADLINE_MS is ${JSON.stringify(proof)}, not epoch milliseconds`);
  }
  const at = deadline.getTime() - performance.timeOrigin;
  return {
    at,
    left: at - start,
    source: `at the proof's deadline ${deadline.toISOString()} (LEGION_PROOF_DEADLINE_MS)`,
  };
}
