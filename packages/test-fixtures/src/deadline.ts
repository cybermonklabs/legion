import { existsSync, readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";

const BUN_DEFAULT_GUARD_MS = 5_000;

// Bun's fake clock holds every clock of this realm still until the test advances it:
// performance.now(), Date.now(), process.hrtime, Bun.nanoseconds and Temporal.Now; and it moves
// performance.timeOrigin to the moment the fake clock started. The origin is read once here, as
// this module loads, before any row can start a fake clock.
const TIME_ORIGIN = performance.timeOrigin;

let realmClock: (() => number) | undefined;

// Now, in performance.now() milliseconds of the real clock, under Bun's fake clock too. A row's
// mark, the end of the target's budget and every alarm are real time, so each moment set against
// them is read here, never from performance.now(), which the fake clock may hold at 0 or have
// advanced by minutes. The fake clock runs where performance.timeOrigin is no longer the origin
// read at load; then the time is Date.now() of a realm of its own, which Bun does not hold, on the
// same origin.
function realNow(): number {
  if (performance.timeOrigin === TIME_ORIGIN) return performance.now();
  realmClock ??= runInNewContext("() => Date.now()") as () => number;
  return realmClock() - TIME_ORIGIN;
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

interface Alarm {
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

function alarmAfter(ms: number): Alarm {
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
  // With no mark, the wait's own start is now, so the deadline is read from now and the alarm
  // takes the time between. A mark's alarm is already armed, at the same moment. Now is the real
  // clock's, because the end of the target is real time and this wait runs under the fake clock.
  const now = realNow();
  const { at, source } = deadlineFor(newestMark ?? now, caller);
  const never = new Promise<void>(() => undefined);
  if (!Number.isFinite(at)) return { passed: () => false, reached: never, source };
  const alarm = newestMark === undefined ? alarmAfter(at - now) : markAlarm;
  return { passed: () => alarm?.passed === true, reached: alarm?.reached ?? never, source };
}

// The end of the target's budget, LEGION_DEADLINE_END, in epoch milliseconds, or undefined where
// nothing names one (a run outside Bazel). bazel/sh/deadline.sh exports it, and where no
// deadline.sh runs the target, bazel/bun/runner.sh does from Bazel's own TEST_TIMEOUT, as whole
// epoch seconds, 5 s before the target's TERM, so it is the room a failure has to be printed and
// read. This is the one parse of the variable.
function bazelDeadlineEndMs(caller: string): number | undefined {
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

export function deadlineFor(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (runner.inBunTest) {
    // Two moments bound the wait, and the earlier of them is its deadline: the row's guard less
    // its margin, and the end of the target's budget. A guard that reaches or passes the end of
    // the target would expire after the target is already dead, so a hang under it could only
    // appear as a bare TIMEOUT; the end is what gives the failure its room to name the fact it
    // waited for. The end is the deadline of every row whose guard, less its margin, would pass
    // it: in a target whose budget is shorter than the guard, that is every row, from its start.
    // Such a row reads a shorter timeLeft(), but only a row still waiting at the end fails by it.
    const endMs = bazelDeadlineEndMs(caller);
    const end = endMs === undefined ? undefined : endMs - TIME_ORIGIN;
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
