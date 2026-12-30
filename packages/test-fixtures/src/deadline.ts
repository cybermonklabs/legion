import { jest } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";

const BUN_DEFAULT_GUARD_MS = 5_000;

let realm: (() => number) | undefined;

function uptimeMs(): number | undefined {
  try {
    const seconds = Number(readFileSync("/proc/uptime", "utf8").split(" ")[0]);
    return Number.isFinite(seconds) ? seconds * 1_000 : undefined;
  } catch {
    return undefined;
  }
}

function wallNow(): number {
  if (!jest.isFakeTimers()) return performance.timeOrigin + performance.now();
  realm ??= runInNewContext("() => Date.now()") as () => number;
  return realm();
}

function offsetFromPerformance(): number | undefined {
  const uptime = uptimeMs();
  return uptime === undefined ? undefined : performance.timeOrigin + performance.now() - uptime;
}

let clockOffset = jest.isFakeTimers() ? undefined : offsetFromPerformance();

function monotonicNow(): number {
  const uptime = uptimeMs();
  if (uptime === undefined) return wallNow();
  clockOffset ??= wallNow() - uptime;
  return clockOffset + uptime;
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

function ownCommandLine(): string[] {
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
    rearm(rowDeadline(newestMark, "the row-deadline preload"), true);
  }
}

export function restartRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(
      `restartRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`
    );
  }
  if (newestMark !== undefined) newestMark = monotonicNow();
  useRowGuard(ms);
}

interface Alarm {
  readonly cell: Int32Array;
  readonly at: number;
  readonly source: string;
  passed: boolean;
  next: Alarm | undefined;
  readonly reached: Promise<void>;
  readonly reach: () => void;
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

function alarmAt(at: number, source: string): Alarm {
  const cell = new Int32Array(new SharedArrayBuffer(4));
  const reached = Promise.withResolvers<void>();
  const alarm: Alarm = {
    cell,
    at,
    source,
    passed: false,
    next: undefined,
    reached: reached.promise,
    reach: () => {
      alarm.passed = true;
      reached.resolve();
    },
  };
  const waited = atomics.waitAsync(cell, 0, 0, Math.max(0, at - monotonicNow()));
  if (!waited.async) {
    if (waited.value === "timed-out") alarm.reach();
    return alarm;
  }
  void waited.value.then((outcome) => {
    if (outcome === "timed-out") alarm.reach();
  });
  return alarm;
}

let markAlarm: Alarm | undefined;

function rearm({ at, source }: Deadline, carry: boolean): void {
  const replaced = markAlarm;
  markAlarm = Number.isFinite(at) ? alarmAt(at, source) : undefined;
  if (replaced === undefined) return;
  Atomics.notify(replaced.cell, 0);
  if (replaced.passed || monotonicNow() >= replaced.at) {
    replaced.reach();
  } else if (carry && markAlarm !== undefined) {
    replaced.next = markAlarm;
    void markAlarm.reached.then(replaced.reach);
  }
}

function newest(alarm: Alarm): Alarm {
  return alarm.next === undefined ? alarm : newest(alarm.next);
}

export function markRow(): void {
  rowGuardMs = undefined;
  newestMark = monotonicNow();
  rearm(rowDeadline(newestMark, "the row-deadline preload"), false);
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
  const now = monotonicNow();
  const { at, source } = rowDeadline(newestMark ?? now, caller);
  const never = new Promise<void>(() => undefined);
  if (!Number.isFinite(at)) return { passed: () => false, reached: never, source };
  const alarm = newestMark === undefined ? alarmAt(at, source) : markAlarm;
  return {
    passed: () => alarm?.passed === true,
    reached: alarm?.reached ?? never,
    get source() {
      return alarm === undefined ? source : newest(alarm).source;
    },
  };
}

export function bazelDeadlineEndMs(caller: string): number | undefined {
  const end = process.env["LEGION_DEADLINE_END"];
  if (end === undefined) return undefined;
  if (!/^[0-9]+$/.test(end) || !Number.isSafeInteger(Number(end) * 1_000)) {
    throw notWholeSeconds(end, caller);
  }
  return Number(end) * 1_000;
}

function notWholeSeconds(end: string | undefined, caller: string): Error {
  return new Error(
    `LEGION_DEADLINE_END is ${JSON.stringify(end)}, not whole epoch seconds, so ${caller} has no deadline`
  );
}

export function useBazelDeadline(caller: string, marginMs = 0): void {
  const end = bazelDeadlineEndMs(caller);
  if (end === undefined) throw notWholeSeconds(end, caller);
  process.env["LEGION_PROOF_DEADLINE_MS"] = String(end - marginMs);
}

const endFromText = new Map([
  ["wrapper", ", at least 5 s before its TERM"],
  ["own", ", at least 5 s before the TERM deadline.sh sends"],
  [
    "short",
    ", 1 s after the test's start, as its limit is 5 s or less, so it can be less than 5 s before its TERM",
  ],
  [
    "parent",
    ", counted from the oldest process below a parent that gave it a TEST_TIMEOUT of its own (as rules_itest's svcinit does, counting from its own start), not from Bazel's start, so it can come after the TERM",
  ],
  [
    "oldest",
    ", counted from the oldest process of the test that could be read, not from Bazel's start, so it can come after the TERM",
  ],
  ["now", ", counted from when it was set, not from Bazel's start, so it can come after the TERM"],
  [
    "action",
    ", at LEGION_ACTION_DEADLINE_MS, which test-path.sh counts from Bazel's start, about 1 s before its TERM",
  ],
]);

export interface BudgetLeft {
  /** the milliseconds left before the end, on the clock a row's marks and waits are read on */
  readonly leftMs: number;
  /** the end, named as a wait's failure names it */
  readonly source: string;
}

/**
 * The time left before the target's budget ends (LEGION_DEADLINE_END), counted from `start` on
 * `performance.now()`'s scale, or undefined where the target set no end. A child a row starts is
 * bounded by this too, so a child that outlives the budget is named by the row instead of reaching
 * Bazel's TERM unnamed (row-clock.ts).
 */
export function bazelBudgetLeft(start: number, caller: string): BudgetLeft | undefined {
  const end = bazelDeadlineEndMs(caller);
  if (end === undefined) return undefined;
  const from = endFromText.get(process.env["LEGION_DEADLINE_FROM"] ?? "") ?? "";
  return {
    leftMs: end - (start + monotonicNow() - performance.now()),
    source: `the target's budget (LEGION_DEADLINE_END)${from}`,
  };
}

function rowDeadline(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  const end = bazelDeadlineEndMs(caller);
  const from = endFromText.get(process.env["LEGION_DEADLINE_FROM"] ?? "") ?? "";
  const endSource = `at the end of the target's budget (LEGION_DEADLINE_END)${from}`;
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

export function deadlineFor(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (runner.inBunTest) {
    const shift = monotonicNow() - performance.now();
    const { at, left, source } = rowDeadline(start + shift, caller);
    return { at: at - shift, left, source };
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
