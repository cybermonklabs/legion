import { afterEach, beforeEach } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { useRowGuard } from "./deadline";

/**
 * One thing a row or a hook waits for: what it is, and the bound it must end within, in
 * milliseconds. A part with no bound of its own takes `Number.POSITIVE_INFINITY`: then only the
 * clock it runs on stops it (temporary-directories.ts's removal outside Bazel is one).
 */
export interface Wait {
  readonly part: string;
  readonly boundMs: number;
}

/**
 * What spawnWithin leaves between a process's kill and the end of the clock it runs on, in
 * milliseconds: bun's own 5 s. A process that would outlast its row's limit is killed this long
 * before it, so the row fails naming the process, never on bun's own timeout.
 */
export const ROW_MARGIN_MS = 5_000;

/**
 * A clock spawnWithin counts from: when it started, its limit, and what that limit is, in the
 * words a failure names it by.
 */
interface Clock {
  readonly started: number;
  readonly limitMs: number;
  readonly of: string;
}

/** A callback's clock, or an explicit hook with no clock, and its enclosing callback scope. */
type ClockScope = {
  readonly parent: ClockScope | undefined;
  ended: boolean;
} & ((Clock & { readonly bounded: true }) | { readonly bounded: false });

const callbackClocks = new AsyncLocalStorage<ClockScope>();
/** The running row's fileLimit clock, used outside a live callback scope. */
let fileClock: Clock | undefined;

function currentClock(): Clock | undefined {
  let scope = callbackClocks.getStore();
  while (scope?.ended) scope = scope.parent;
  if (scope === undefined) return fileClock;
  return scope.bounded ? scope : undefined;
}

/**
 * The limit each test file states through fileLimit, by the file's path. Bun runs every file of
 * a package in one process and evaluates this module once, so one limit kept for the process
 * would reach the next file, which may state none; `Bun.main` names the file Bun runs, when the
 * file is evaluated and in each of its rows and hooks.
 */
const stated = new Map<string, number>();

/**
 * States `limitMs` as the calling file's limit, for every row and hook: the file passes the
 * answer to `setDefaultTimeout`. It registers, in the file's scope, the hooks that start each
 * row's clock at that limit and stop it after the row, so spawnWithin gives a process no more
 * than its row has left: a process that would outlast the row's limit is killed ROW_MARGIN_MS
 * before it, and the row fails naming that process, never on bun's own timeout. A hook that runs
 * between rows (a describe's beforeAll or afterAll) runs on no row's clock, so its processes get
 * their own bounds, not what an earlier row left. The fixture's hooks run on a clock of their own
 * at this limit (onHookClock).
 */
export function fileLimit(limitMs: number): number {
  stated.set(Bun.main, limitMs);
  beforeEach(() => {
    fileClock = { started: performance.now(), limitMs, of: `its row's limit of ${limitMs} ms` };
  });
  afterEach(() => {
    fileClock = undefined;
  });
  return limitMs;
}

/**
 * Runs `run` at a row's own limit, keeping the start of its live callback or file clock so earlier
 * work still counts. Without an existing clock it starts now. Shared waits take the same limit
 * through useRowGuard, until the row-deadline preload's next mark. The process clock belongs to
 * the callback's async chain until `run` settles, not to other rows Bun starts after a timeout.
 * Work after completion skips this scope for a live parent or the file clock.
 */
export async function onRowClock<T>(limitMs: number, run: () => T | Promise<T>): Promise<T> {
  const found = currentClock();
  useRowGuard(limitMs);
  const scope: ClockScope = {
    bounded: true,
    started: found?.started ?? performance.now(),
    limitMs,
    of: `its row's limit of ${limitMs} ms`,
    parent: callbackClocks.getStore(),
    ended: false,
  };
  try {
    return await callbackClocks.run(scope, run);
  } finally {
    scope.ended = true;
  }
}

/**
 * Runs `run` synchronously on a clock of its own, started now at the limit the running file states
 * (fileLimit). A file that states no limit gives the scope explicitly no clock, and then only a
 * part's own bound stops a process, or, for a part with none, the CI job's own timeout.
 * The scope ends when `run` returns or throws, even when its answer is a promise.
 *
 * It is for a hook of temporary-directories.ts. Bun times each hook apart from its row, and the
 * fixture's afterEach can run after fileLimit's own has stopped the row's clock (Bun runs an
 * inner scope's afterEach hooks first, and a scope's in the order they were registered), so a
 * hook's process is held to the file's limit from the hook's start, wherever the hook runs.
 */
export function onHookClock<T>(run: () => T): T {
  const parent = callbackClocks.getStore();
  const limitMs = stated.get(Bun.main);
  const scope: ClockScope =
    limitMs === undefined
      ? { bounded: false, parent, ended: false }
      : {
          bounded: true,
          started: performance.now(),
          limitMs,
          of: `the file's limit of ${limitMs} ms`,
          parent,
          ended: false,
        };
  try {
    return callbackClocks.run(scope, run);
  } finally {
    scope.ended = true;
  }
}

/**
 * `Bun.spawnSync(command, options)` for `wait`: the process is killed at `wait.boundMs`, or where
 * the clock it runs on leaves it less, and then the row or hook fails naming `wait.part`, with the
 * tail of what the process wrote on standard error before the kill (stderrTail). With no clock and
 * no bound of its own, nothing here stops the process.
 */
export function spawnWithin(
  wait: Wait,
  command: string[],
  options: {
    readonly cwd?: string;
    readonly env?: Record<string, string | undefined>;
    readonly stdout?: "pipe";
    readonly stderr?: "pipe";
  } = {}
) {
  const running = currentClock();
  const timeout = timeoutOf(wait, running);
  const result = Bun.spawnSync(command, {
    ...options,
    stdout: "pipe",
    stderr: "pipe",
    ...(Number.isFinite(timeout) ? { timeout, killSignal: "SIGKILL" as const } : {}),
  });
  if (!result.exitedDueToTimeout) return result;
  throw timedOut(wait, running, timeout, result.stderr);
}

/**
 * spawnWithin's form that holds no event loop: `Bun.spawn(command, options)`, awaited, killed at
 * the same bound on the same clock, answering the process's exit code and its stderr, and failing
 * as spawnWithin does, with the tail of that stderr. The clock is read when it is called, so a
 * caller on onHookClock's clock keeps that clock for the whole wait.
 */
export async function spawnWithinAsync(
  wait: Wait,
  command: string[],
  options: {
    readonly cwd?: string;
    readonly env?: Record<string, string | undefined>;
  } = {}
): Promise<{ exitCode: number | null; stderr: string }> {
  const running = currentClock();
  const timeout = timeoutOf(wait, running);
  const child = Bun.spawn(command, {
    ...options,
    stdin: "ignore",
    stdout: "ignore",
    stderr: "pipe",
  });
  let killed = false;
  const timer = Number.isFinite(timeout)
    ? setTimeout(() => {
        killed = true;
        child.kill("SIGKILL");
      }, timeout)
    : undefined;
  let exitCode: number | null;
  let stderr: Uint8Array;
  try {
    let buffer: ArrayBuffer;
    [exitCode, buffer] = await Promise.all([
      child.exited,
      new Response(child.stderr).arrayBuffer(),
    ]);
    stderr = new Uint8Array(buffer);
  } finally {
    clearTimeout(timer);
  }
  if (!killed) return { exitCode, stderr: new TextDecoder().decode(stderr) };
  throw timedOut(wait, running, timeout, stderr);
}

/** How long a process for `wait` may run on the clock `running`: its bound, or less where the
 * clock leaves it less, and at least 1 ms. */
function timeoutOf(wait: Wait, running: Clock | undefined): number {
  const left =
    running === undefined
      ? Number.POSITIVE_INFINITY
      : Math.floor(running.limitMs - (performance.now() - running.started) - ROW_MARGIN_MS);
  return Math.max(1, Math.min(wait.boundMs, left));
}

/**
 * The failure of a process for `wait` that was killed at `timeout` on the clock `running`, with
 * the tail of what it wrote on standard error before the kill (stderrTail).
 */
function timedOut(
  wait: Wait,
  running: Clock | undefined,
  timeout: number,
  stderr: Uint8Array
): Error {
  const tail = stderrTail(stderr);
  const written = tail === "" ? "" : `; its standard error before the kill:\n${tail}`;
  if (running === undefined || timeout === wait.boundMs) {
    return new Error(`${wait.part} did not end within its bound of ${wait.boundMs} ms${written}`);
  }
  // A part with a bound of its own that the clock cut short names the limit that left it out; a
  // part with none had only the clock, so the clock alone is what it did not end within.
  const why = Number.isFinite(wait.boundMs)
    ? ": the limit counts less than the parts the row waits for"
    : "";
  return new Error(
    `${wait.part} did not end within the ${timeout} ms ${running.of} left it${why}${written}`
  );
}

/** The most of a killed process's standard error its failure carries: the last 64 KiB. */
const STDERR_TAIL_BYTES = 65_536;

/**
 * The last STDERR_TAIL_BYTES bytes of `stderr`, after a line that counts the bytes before them
 * when there were any. A process killed in a stall often names what it waited on last, so the
 * tail is the part of its output that says why it did not end.
 */
function stderrTail(stderr: Uint8Array): string {
  const left = stderr.byteLength - STDERR_TAIL_BYTES;
  if (left <= 0) return new TextDecoder().decode(stderr);
  const tail = new TextDecoder().decode(stderr.subarray(left));
  return `(${left} bytes of standard error before this tail are left out)\n${tail}`;
}
