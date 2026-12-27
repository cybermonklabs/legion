import { afterEach, beforeEach } from "bun:test";
import { AsyncLocalStorage } from "node:async_hooks";
import type { Subprocess } from "bun";
import { useRowGuard } from "./deadline";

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

export async function spawnWithinAsync(
  wait: Wait,
  command: string[],
  options: {
    readonly cwd?: string;
    readonly env?: Record<string, string | undefined>;
  } = {},
  fallback?: { readonly part: string; readonly command: string[] }
): Promise<{ exitCode: number | null; stderr: string }> {
  const running = currentClock();
  const timeout = timeoutOf(wait, running);
  let child: Subprocess | undefined;
  let killed = false;
  const timer = Number.isFinite(timeout)
    ? setTimeout(() => {
        killed = true;
        child?.kill("SIGKILL");
      }, timeout)
    : undefined;
  const run = async (part: string, argv: string[]) => {
    const started = Bun.spawn(argv, {
      ...options,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    });
    child = started;
    const [exitCode, buffer] = await Promise.all([
      started.exited,
      new Response(started.stderr).arrayBuffer(),
    ]);
    if (killed) throw timedOut({ ...wait, part }, running, timeout, new Uint8Array(buffer));
    return { exitCode, stderr: new TextDecoder().decode(buffer) };
  };
  try {
    if (fallback === undefined) return await run(wait.part, command);
    const first = await run(wait.part, command).catch(notStarted);
    if (first?.exitCode === 0) return first;
    return await run(fallback.part, fallback.command);
  } finally {
    clearTimeout(timer);
  }
}

function notStarted(error: unknown): undefined {
  const code = (error as NodeJS.ErrnoException).code;
  if (code === "ENOENT" || code === "EACCES") return undefined;
  throw error;
}

function timeoutOf(wait: Wait, running: Clock | undefined): number {
  const left =
    running === undefined
      ? Number.POSITIVE_INFINITY
      : Math.floor(running.limitMs - (performance.now() - running.started) - ROW_MARGIN_MS);
  return Math.max(1, Math.min(wait.boundMs, left));
}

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
  const why = Number.isFinite(wait.boundMs)
    ? ": the limit counts less than the parts the row waits for"
    : "";
  return new Error(
    `${wait.part} did not end within the ${timeout} ms ${running.of} left it${why}${written}`
  );
}

const STDERR_TAIL_BYTES = 65_536;

function stderrTail(stderr: Uint8Array): string {
  const left = stderr.byteLength - STDERR_TAIL_BYTES;
  if (left <= 0) return new TextDecoder().decode(stderr);
  const tail = new TextDecoder().decode(stderr.subarray(left));
  return `(${left} bytes of standard error before this tail are left out)\n${tail}`;
}
