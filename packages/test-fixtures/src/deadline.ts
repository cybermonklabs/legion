import { existsSync, readFileSync } from "node:fs";

// The deadline every wait of `./wait` ends by, and the marks `./row-deadline` takes to set it. The
// package exports this module as `./deadline` (`package.json`).

/** Bun's own `--timeout` when a `bun test` command line sets none (`bun test --help`). */
const BUN_DEFAULT_GUARD_MS = 5_000;

/** The end of the Bazel test run's budget, in epoch milliseconds: the end of the test's Bazel
 *  timeout less a margin, which `bazel/bun/runner.sh` exports once, so `bun test` and each of its
 *  `--parallel` workers read one moment. */
const BUDGET_VARIABLE = "LEGION_BUN_BUDGET_END_MS";

export interface Runner {
  /** Whether the process is `bun test`, or one of the workers `bun test --parallel` starts. */
  readonly inBunTest: boolean;
  /** That command's `--timeout` in milliseconds, Bun's default when it sets none; 0 is no guard. */
  readonly guardMs: number;
}

export interface Deadline {
  /** The moment on `performance.now()`'s clock; Infinity under `bun test --timeout 0` outside
   *  Bazel. */
  readonly at: number;
  /** The milliseconds from the wait's start to `at`: with no mark and the guard binding, exactly
   *  the guard less the margin, since the wait's own start is then the mark. */
  readonly left: number;
  readonly source: string;
}

/**
 * The runner a command line names. The command is the first argument after the program that is
 * no flag: `bun test …`, and `bun test --test-worker …` for a `--parallel` worker. The guard the
 * waits of `./wait` end by is the package's declared guard (`declareGuard`, from its test preload)
 * when it declared one, whatever the command line says: the preload also calls `bun:test`'s
 * `setDefaultTimeout(ms)`, which wins over the command line's `--timeout` for Bun's own per-test
 * kill (measured on Bun 1.4.4), so the declared guard is the length Bun enforces and the one these
 * waits must end before. A package that declares none takes the command line's last `--timeout=<ms>`
 * or `--timeout <ms>`, else Bun's default. This matters most under `bun test --parallel`, whose
 * worker command line carries the parent's `--timeout`, and `--timeout=5000` when the parent sets
 * none (measured on Bun 1.4.4: a parent's `--timeout=150000` reaches its workers as is): without
 * the declared guard, that worker value, not the preload's `setDefaultTimeout`, would set these
 * waits' deadline.
 */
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

/**
 * A process's command line as `ps` prints it, for a host with no `/proc` (macOS). `-ww` asks for
 * the whole line, which a `ps` that sizes its output to a terminal would otherwise cut.
 */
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
  // `Bun.argv` and `process.argv` hold neither `test` nor `--timeout` under `bun test`: they name
  // the test file being run (measured on Bun 1.4.4).
  if (!existsSync("/proc/self/cmdline")) return psCommandLine(process.pid);
  return readFileSync("/proc/self/cmdline", "utf8")
    .split("\0")
    .filter((arg) => arg !== "");
}

/**
 * Whether this process is a worker of `bun test --parallel`, from `--test-worker` on its command
 * line (Bun 1.4.4). A package's test preload declares its guard only here: a non-parallel `bun test`
 * runs every file in one process, where a preload's `setDefaultTimeout` reaches only the first file
 * (Bun reads no `[test] timeout` from bunfig.toml and resets the default to 5000 ms between files),
 * so declaring there would raise this deadline for every file while Bun kills the later ones at
 * 5000 ms. Under `--parallel`, with more than one file, each file is its own worker process and
 * reloads the preload, so the declaration reaches them all. A `--parallel` run of a single file
 * takes no worker and so keeps the non-parallel behaviour.
 */
export function isParallelWorker(): boolean {
  return ownCommandLine().includes("--test-worker");
}

let runner: Runner | undefined;

/** The guard a package's test preload declared (`declareGuard`); it wins over the command line, so
 *  the deadline these waits end by follows the preload's `setDefaultTimeout`. Undefined until a
 *  preload declares one. */
let declaredGuardMs: number | undefined;

/**
 * Declares the per-test guard for this package's `bun test`, from its test preload. The preload
 * calls `bun:test`'s `setDefaultTimeout(ms)` with the same value, which wins over the command
 * line's `--timeout` for Bun's own per-test kill (Bun 1.4.4); this guard wins the same way for the
 * deadline every wait of `./wait` ends by, so Bun's kill and that deadline are one length whatever
 * the command — `bun test`, `bun test --parallel` (whose worker carries `--timeout=5000`), or the
 * package's `bun run test`. It forgets any runner read before the declaration, so the next wait
 * reads the declared guard.
 */
export function declareGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms < 0) {
    throw new Error(`declareGuard needs whole milliseconds, not ${JSON.stringify(ms)}`);
  }
  declaredGuardMs = ms;
  runner = undefined;
}

let newestMark: number | undefined;

/**
 * A guard a single row set for its own waits (`useRowGuard`), for a row that needs more than the
 * command's guard by design, such as one that starts a cold role pane (5-6 s). It is forgotten at
 * each mark, so it belongs to the one row that set it. The row also passes the same value as the
 * third argument of `test`/`it`, which Bun honours under `bun test`, `--parallel` and `bun run test`
 * alike, so Bun's per-test kill and this deadline agree.
 */
let rowGuardMs: number | undefined;

export function useRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(`useRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`);
  }
  rowGuardMs = ms;
  // Re-arm the mark's alarm (the fake-clock path of `realTimeDeadline`) at the new guard; the
  // real-time `deadlineFor` reads the row guard live at each wait.
  if (newestMark !== undefined) {
    if (markAlarm !== undefined) Atomics.notify(markAlarm.cell, 0);
    const { at } = deadlineFor(newestMark, "the row-deadline preload");
    markAlarm = Number.isFinite(at) ? alarmAfter(at - performance.now()) : undefined;
  }
}

/**
 * Counts a guard of `ms` for the row's waits from this call, as `useRowGuard` would from the row's
 * mark: for a row whose subject starts only after a setup it does not test, such as a cold role
 * pane's start. The setup runs under the guard the row set first; the subject's waits then end by
 * this call plus `ms`, less the margin, so the subject's bound holds whatever the setup took. The
 * row passes `test`/`it` both guards' sum as its third argument, which Bun's per-test kill reads.
 * Without the row-deadline preload each wait counts from its own start anyway, so this sets the
 * guard alone. It is forgotten at the next mark, as `useRowGuard`'s is.
 */
export function restartRowGuard(ms: number): void {
  if (!Number.isInteger(ms) || ms <= 0) {
    throw new Error(
      `restartRowGuard needs whole milliseconds above zero, not ${JSON.stringify(ms)}`
    );
  }
  if (newestMark !== undefined) newestMark = performance.now();
  useRowGuard(ms);
}

/**
 * A real-time alarm: `passed` turns true, and `reached` resolves, once its delay has gone by in
 * real time. Bun's fake clock (`jest.useFakeTimers()`) holds every clock a row could read,
 * `performance.now()`, `Date.now()`, `process.hrtime` and `Bun.nanoseconds()` alike, and every
 * timer the row sets (measured on Bun 1.4.4), but not the timeout of `Atomics.waitAsync`, which the
 * alarm waits on. A pending alarm holds no process open. An alarm woken early (a later mark's)
 * never passes, and its `reached` never resolves.
 */
interface Alarm {
  readonly cell: Int32Array;
  passed: boolean;
  readonly reached: Promise<void>;
}

type WaitAsyncResult =
  | { readonly async: false; readonly value: string }
  | { readonly async: true; readonly value: Promise<string> };

/** `Atomics.waitAsync`, cast because the `lib` of the packages that use this module does not
 *  declare it (ES2024). */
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

/** The Bazel test run's budget, as this process read it from `BUDGET_VARIABLE`. */
interface Budget {
  /** The variable's value: a read of another value (a test's) arms an alarm of its own. */
  readonly raw: string;
  /** The end on `performance.now()`'s clock. */
  readonly at: number;
  readonly source: string;
  readonly alarm: Alarm;
}

let budget: Budget | undefined;

/**
 * The Bazel test run's budget, or undefined where `BUDGET_VARIABLE` is unset (outside Bazel). Its
 * alarm is armed when a value is first read, which for the runner's value is this module's load:
 * no row holds the fake clock yet, which would hold `performance.now()` too.
 */
function bazelBudget(): Budget | undefined {
  const raw = process.env[BUDGET_VARIABLE];
  if (raw === undefined || raw === "") return undefined;
  if (budget?.raw === raw) return budget;
  const end = new Date(Number(raw));
  if (!/^[0-9]+$/.test(raw) || Number.isNaN(end.getTime())) {
    throw new Error(`${BUDGET_VARIABLE} is ${JSON.stringify(raw)}, not epoch milliseconds`);
  }
  const at = end.getTime() - performance.timeOrigin;
  budget = {
    raw,
    at,
    source:
      `at the end of the Bazel test's budget, ${end.toISOString()} ` +
      `(${BUDGET_VARIABLE}, which bazel/bun/runner.sh exports)`,
    alarm: alarmAfter(at - performance.now()),
  };
  return budget;
}

bazelBudget();

export function markRow(): void {
  rowGuardMs = undefined;
  newestMark = performance.now();
  if (markAlarm !== undefined) Atomics.notify(markAlarm.cell, 0);
  const { at } = deadlineFor(newestMark, "the row-deadline preload");
  markAlarm = Number.isFinite(at) ? alarmAfter(at - newestMark) : undefined;
}

/**
 * The row's deadline as a wait under Bun's fake clock reads it (`./fake-clock`'s `turnsUntil`):
 * whether it has passed in real time, a promise that resolves when it does, and the words a
 * failure says that with. It is the newest mark's deadline, which the mark armed in real time when
 * it was taken, before the row's fake clock stood still. With no mark the guard counts from the
 * call, and the Bazel budget's own alarm, armed in real time at this module's load, ends the wait
 * if it passes first; the words name the alarm that passed first. Under `bun test --timeout 0`
 * outside Bazel it never passes. Outside `bun test` no fake clock runs, so it throws.
 */
export function realTimeDeadline(caller: string): {
  readonly passed: () => boolean;
  readonly reached: Promise<void>;
  readonly source: string;
} {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (!runner.inBunTest) {
    throw new Error(`${caller} waits on Bun's fake clock, which only \`bun test\` runs`);
  }
  const never = new Promise<void>(() => undefined);
  if (newestMark !== undefined) {
    const { at, source } = deadlineFor(newestMark, caller);
    if (!Number.isFinite(at)) return { passed: () => false, reached: never, source };
    const alarm = markAlarm;
    return { passed: () => alarm?.passed === true, reached: alarm?.reached ?? never, source };
  }
  const guarded = guardDeadline(0, runner.guardMs);
  const guardAlarm = Number.isFinite(guarded.at) ? alarmAfter(guarded.at) : undefined;
  const bound = bazelBudget();
  if (bound === undefined) {
    return {
      passed: () => guardAlarm?.passed === true,
      reached: guardAlarm?.reached ?? never,
      source: guarded.source,
    };
  }
  const budgetSource = budgetDeadline(bound, guarded, 0).source;
  let first: string | undefined;
  void bound.alarm.reached.then(() => {
    first ??= budgetSource;
  });
  void guardAlarm?.reached.then(() => {
    first ??= guarded.source;
  });
  return {
    passed: () => bound.alarm.passed || guardAlarm?.passed === true,
    reached: Promise.race([bound.alarm.reached, guardAlarm?.reached ?? never]),
    get source() {
      return first ?? (bound.alarm.passed ? budgetSource : guarded.source);
    },
  };
}

interface GuardDeadline extends Deadline {
  /** The guard's words, for a deadline the Bazel budget sets before it. */
  readonly guard: string;
}

/** The deadline the row's guard alone sets, for a wait that starts at `start`. */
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
    // With no mark the wait counts from its own start, so its time left is exactly the guard
    // less the margin: `at - start` would land a rounding step either side of it.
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

/**
 * The deadline of a wait that starts at `start` (on `performance.now()`'s clock), `caller` being
 * the wait's name for the refusal.
 *
 * Under `bun test` it is the newest mark plus the command's guard, less a margin of
 * `max(1000 ms, guard / 20)` in which the wait's failure is reported and the row's own cleanups
 * run before Bun's timeout would fire. With no mark (no row-deadline preload) the wait's own start
 * is the mark. Under Bazel it is the end of the test's budget instead where that comes first,
 * `LEGION_BUN_BUDGET_END_MS`, so the wait's failure is reported before Bazel's TERM ends the run
 * as a timeout that names no wait. Outside `bun test` it is `LEGION_PROOF_DEADLINE_MS`, epoch
 * milliseconds that a proof's script sets for its Bun drivers, and with neither there is no
 * deadline to end by, so it throws.
 */
export function deadlineFor(start: number, caller: string): Deadline {
  runner ??= runnerFrom(ownCommandLine(), declaredGuardMs);
  if (runner.inBunTest) {
    const guarded = guardDeadline(start, runner.guardMs);
    const bound = bazelBudget();
    if (bound === undefined || bound.at >= guarded.at) return guarded;
    return budgetDeadline(bound, guarded, start);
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
