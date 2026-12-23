import { existsSync, readFileSync } from "node:fs";

const BUN_DEFAULT_GUARD_MS = 5_000;

const BUDGET_VARIABLE = "LEGION_BUN_BUDGET_END_MS";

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
  // Set under the fake clock, this alarm counts from the fake clock's reading, which is why
  // realTimeDeadline also races the budget's alarm, which was armed in real time.
  if (newestMark !== undefined) armGuardAlarm(performance.now());
}

export function restartRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(
      `restartRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`
    );
  }
  if (newestMark !== undefined) newestMark = performance.now();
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

function epochMs(name: string, raw: string): Date {
  const moment = new Date(Number(raw));
  if (!/^[0-9]+$/.test(raw) || Number.isNaN(moment.getTime())) {
    throw new Error(`${name} is ${JSON.stringify(raw)}, not epoch milliseconds`);
  }
  return moment;
}

interface Budget {
  readonly at: number;
  readonly end: string;
  readonly source: string;
  readonly alarm: Alarm;
}

/**
 * Read once, at this module's load, so its alarm is armed in real time: no row holds the fake
 * clock yet, which would hold `performance.now()` too.
 */
const budget: Budget | undefined = (() => {
  const raw = process.env[BUDGET_VARIABLE];
  if (raw === undefined || raw === "") return undefined;
  const end = epochMs(BUDGET_VARIABLE, raw);
  const at = end.getTime() - performance.timeOrigin;
  const words =
    `the end of the Bazel test's budget, ${end.toISOString()} ` +
    `(${BUDGET_VARIABLE}, which bazel/bun/runner.sh exports)`;
  return { at, end: words, source: `at ${words}`, alarm: alarmAfter(at - performance.now()) };
})();

export interface BudgetBound {
  readonly leftMs: number;
  readonly end: string;
  readonly source: string;
}

export function budgetBound(): BudgetBound | undefined {
  if (budget === undefined) return undefined;
  return {
    leftMs: Math.floor(budget.at - performance.now()),
    end: budget.end,
    source: budget.source,
  };
}

const ROW_GRACE_MS = 1_000;

let rowsRunning = 0;

if (budget !== undefined) {
  const { end } = budget;
  // A throw in this callback fails the row Bun is running, by its name, and Bun goes on to the next
  // row; measured on Bun 1.4.4, also under `jest.useFakeTimers()`.
  void alarmAfter(budget.at + ROW_GRACE_MS - performance.now()).reached.then(() => {
    if (rowsRunning > 0) {
      throw new Error(
        `this row was still running ${ROW_GRACE_MS} ms after ${end}, so it fails here, before ` +
          "Bazel's TERM ends the run as a TIMEOUT that names no row"
      );
    }
  });
}

export function startRow(): () => void {
  if (budget?.alarm.passed === true) {
    throw new Error(
      `this row started after ${budget.end}, so it fails at once, before Bazel's TERM ends the ` +
        "run as a TIMEOUT that names no row"
    );
  }
  rowsRunning += 1;
  let ended = false;
  return () => {
    if (ended) return;
    ended = true;
    rowsRunning -= 1;
  };
}

export function markRow(): void {
  rowGuardMs = undefined;
  newestMark = performance.now();
  armGuardAlarm(newestMark);
}

function armGuardAlarm(now: number): void {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (markAlarm !== undefined) Atomics.notify(markAlarm.cell, 0);
  const { at } = guardDeadline(newestMark ?? now, runner.guardMs);
  markAlarm = Number.isFinite(at) ? alarmAfter(at - now) : undefined;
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
  const guarded = guardDeadline(newestMark ?? 0, runner.guardMs);
  const guardAlarm =
    newestMark !== undefined
      ? markAlarm
      : Number.isFinite(guarded.at)
        ? alarmAfter(guarded.at)
        : undefined;
  const ends: { readonly alarm: Alarm; readonly source: string }[] = [];
  if (guardAlarm !== undefined) ends.push({ alarm: guardAlarm, source: guarded.source });
  if (budget !== undefined) {
    ends.push({ alarm: budget.alarm, source: budgetDeadline(budget, guarded, 0).source });
  }
  let first: string | undefined;
  for (const end of ends) {
    void end.alarm.reached.then(() => {
      first ??= end.source;
    });
  }
  return {
    passed: () => ends.some((end) => end.alarm.passed),
    reached:
      ends.length === 0
        ? new Promise<void>(() => undefined)
        : Promise.race(ends.map((end) => end.alarm.reached)),
    get source() {
      return first ?? ends.find((end) => end.alarm.passed)?.source ?? guarded.source;
    },
  };
}

interface GuardDeadline extends Deadline {
  readonly guard: string;
}

function guardDeadline(start: number, commandGuardMs: number): GuardDeadline {
  const guard = rowGuardMs ?? commandGuardMs;
  if (guard === 0) {
    return {
      at: Number.POSITIVE_INFINITY,
      left: Number.POSITIVE_INFINITY,
      source: "with no deadline (bun test --timeout 0)",
      guard: "the row's guard, none under bun test --timeout 0",
    };
  }
  const kind = rowGuardMs !== undefined ? "useRowGuard" : "bun test --timeout";
  const margin = Math.max(1_000, guard / 20);
  const counted =
    newestMark === undefined
      ? ", counted from the wait's own start because no row-deadline preload took a mark"
      : "";
  const at = (newestMark ?? start) + guard - margin;
  return {
    at,
    left: newestMark === undefined ? guard - margin : at - start,
    source: `${margin} ms before the row's guard of ${guard} ms (${kind})${counted}`,
    guard: `the row's guard of ${guard} ms (${kind}) less its margin of ${margin} ms`,
  };
}

function budgetDeadline(bound: Budget, guarded: GuardDeadline, start: number): Deadline {
  return {
    at: bound.at,
    left: bound.at - start,
    source: `${bound.source}, before ${guarded.guard}`,
  };
}

export function deadlineFor(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (runner.inBunTest) {
    const guarded = guardDeadline(start, runner.guardMs);
    if (budget === undefined || budget.at >= guarded.at) return guarded;
    return budgetDeadline(budget, guarded, start);
  }
  const proof = process.env["LEGION_PROOF_DEADLINE_MS"];
  if (proof === undefined || proof === "") {
    throw new Error(
      `${caller} has no deadline to end by: this process is not \`bun test\`, and ` +
        "LEGION_PROOF_DEADLINE_MS (epoch milliseconds, which a proof's script sets for its Bun " +
        "drivers) is not set"
    );
  }
  const deadline = epochMs("LEGION_PROOF_DEADLINE_MS", proof);
  const at = deadline.getTime() - performance.timeOrigin;
  return {
    at,
    left: at - start,
    source: `at the proof's deadline ${deadline.toISOString()} (LEGION_PROOF_DEADLINE_MS)`,
  };
}
