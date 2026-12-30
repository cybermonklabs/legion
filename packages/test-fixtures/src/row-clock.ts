import { afterEach, beforeEach } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import { bazelBudgetLeft, useRowGuard } from "./deadline";

export interface Wait {
  readonly part: string;
  readonly boundMs: number;
}

export const ROW_MARGIN_MS = 5_000;

interface Clock {
  readonly started: number;
  readonly limitMs: number;
  readonly of: string;
}

type ClockScope = {
  readonly parent: ClockScope | undefined;
  ended: boolean;
} & ((Clock & { readonly bounded: true }) | { readonly bounded: false });

const callbackClocks = new AsyncLocalStorage<ClockScope>();
let fileClock: Clock | undefined;

function currentClock(): Clock | undefined {
  let scope = callbackClocks.getStore();
  while (scope?.ended) scope = scope.parent;
  if (scope === undefined) return fileClock;
  return scope.bounded ? scope : undefined;
}

const stated = new Map<string, number>();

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

export async function onHookClock<T>(run: () => Promise<T>): Promise<T> {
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
    return await callbackClocks.run(scope, run);
  } finally {
    scope.ended = true;
  }
}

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
  const bound = timeoutOf(wait, running);
  const result = Bun.spawnSync(command, {
    ...options,
    stdout: "pipe",
    stderr: "pipe",
    ...(Number.isFinite(bound.timeout)
      ? { timeout: bound.timeout, killSignal: "SIGKILL" as const }
      : {}),
  });
  if (!result.exitedDueToTimeout) return result;
  throw timedOut(wait, bound, result.stderr);
}

export async function spawnWithinAsync(
  wait: Wait,
  command: string[],
  options: {
    readonly cwd?: string;
    readonly env?: Record<string, string | undefined>;
  } = {}
): Promise<{ exitCode: number | null; stderr: string }> {
  const running = currentClock();
  const bound = timeoutOf(wait, running);
  const child = Bun.spawn(command, {
    ...options,
    stdin: "ignore",
    stdout: "ignore",
    stderr: "pipe",
  });
  const reader = child.stderr.getReader();
  const chunks: Uint8Array[] = [];
  const read = (async () => {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      chunks.push(value);
    }
  })();
  const due = Promise.withResolvers<"killed">();
  let killed = false;
  const timer = Number.isFinite(bound.timeout)
    ? setTimeout(() => {
        killed = true;
        child.kill("SIGKILL");
        due.resolve("killed");
      }, bound.timeout)
    : undefined;
  let exitCode: number | null;
  try {
    // A process the child started can hold standard error open after the child ends, so once the
    // bound kills the child the wait stops reading instead of waiting for that pipe to close: the
    // row names its fact with the standard error read so far.
    const ended = await Promise.race([
      Promise.all([child.exited, read]).then(() => "ended" as const),
      due.promise,
    ]);
    exitCode = await child.exited;
    if (ended === "killed") await reader.cancel();
  } finally {
    clearTimeout(timer);
  }
  const stderr = Buffer.concat(chunks);
  if (!killed) return { exitCode, stderr: new TextDecoder().decode(stderr) };
  throw timedOut(wait, bound, stderr);
}

interface Bound {
  /** the milliseconds the child is given, at least 1 */
  readonly timeout: number;
  /** the row clock that left it that time, where the clock is shorter than the child's bound */
  readonly of: string | undefined;
  /** the target's budget, where that end is sooner than both */
  readonly budget: string | undefined;
}

/**
 * The time a child is given: the shortest of its own bound, the time its row clock leaves it (less
 * ROW_MARGIN_MS), and the time left before the target's budget ends. The last is what makes a child
 * of a row that started late end before Bazel's TERM, so the row names the fact it waited for
 * instead of the wrapper exiting 124 with nothing named.
 */
function timeoutOf(wait: Wait, running: Clock | undefined): Bound {
  const now = performance.now();
  let timeout = wait.boundMs;
  let of: string | undefined;
  let budget: string | undefined;
  if (running !== undefined) {
    const left = Math.floor(running.limitMs - (now - running.started) - ROW_MARGIN_MS);
    if (left < timeout) {
      timeout = left;
      of = running.of;
    }
  }
  const end = bazelBudgetLeft(now, `the child of ${wait.part}`);
  if (end !== undefined) {
    const left = Math.floor(end.leftMs);
    if (left < timeout) {
      timeout = left;
      of = undefined;
      budget = end.source;
    }
  }
  return { timeout: Math.max(1, timeout), of, budget };
}

function timedOut(wait: Wait, bound: Bound, stderr: Uint8Array): Error {
  const tail = stderrTail(stderr);
  const written = tail === "" ? "" : `; its standard error before the kill:\n${tail}`;
  if (bound.budget !== undefined) {
    return new Error(
      `${wait.part} did not end within the ${bound.timeout} ms left before the end of ` +
        `${bound.budget}${written}`
    );
  }
  if (bound.of === undefined) {
    return new Error(`${wait.part} did not end within its bound of ${wait.boundMs} ms${written}`);
  }
  const why = Number.isFinite(wait.boundMs)
    ? ": the limit counts less than the parts the row waits for"
    : "";
  return new Error(
    `${wait.part} did not end within the ${bound.timeout} ms ${bound.of} left it${why}${written}`
  );
}

const STDERR_TAIL_BYTES = 65_536;

function stderrTail(stderr: Uint8Array): string {
  const left = stderr.byteLength - STDERR_TAIL_BYTES;
  if (left <= 0) return new TextDecoder().decode(stderr);
  const tail = new TextDecoder().decode(stderr.subarray(left));
  return `(${left} bytes of standard error before this tail are left out)\n${tail}`;
}
