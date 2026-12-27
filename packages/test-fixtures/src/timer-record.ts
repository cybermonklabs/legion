import { appendFileSync } from "node:fs";

export const TIMER_RECORD_FILE = "LEGION_TIMER_RECORD_FILE";
export const TIMER_RECORD_ROOTS = "LEGION_TIMER_RECORD_ROOTS";

export const TIMER_RECORD_ALIVE_MS = 100;

const WRAPPED_APIS = ["setTimeout", "setInterval", "Bun.sleep", "AbortSignal.timeout"] as const;
type WrappedApi = (typeof WRAPPED_APIS)[number];
export const TIMER_APIS = [...WRAPPED_APIS, "node:timers/promises"] as const;
export type TimerApi = (typeof TIMER_APIS)[number];

export type TimerStep =
  | { readonly timer: number; readonly delayMs: number; readonly from: string }
  | { readonly unplaced: number; readonly delayMs: number }
  | { readonly fired: number }
  | { readonly alive: number; readonly canary: readonly TimerApi[] }
  | { readonly mark: string };

export interface TimerOnTheWay {
  readonly delayMs: number;
  readonly from: string;
}

let canaryCalling = false;
const canarySeen = new Set<WrappedApi>();
let timersPromises: { readonly setTimeout: (ms: number) => Promise<unknown> } | undefined;

function canaryThrough(call: () => void): ReadonlySet<WrappedApi> {
  canarySeen.clear();
  canaryCalling = true;
  try {
    call();
  } finally {
    canaryCalling = false;
  }
  return new Set(canarySeen);
}

export function probeCanary(): TimerApi[] {
  const wrapped = canaryThrough(() => {
    globalThis.clearTimeout(globalThis.setTimeout(() => undefined, 0));
    globalThis.clearInterval(globalThis.setInterval(() => undefined, 1_000_000));
    void Bun.sleep(0);
    AbortSignal.timeout(0);
  });
  const seen: TimerApi[] = WRAPPED_APIS.filter((api) => wrapped.has(api));
  const promises = timersPromises;
  if (
    promises !== undefined &&
    canaryThrough(() => {
      void promises.setTimeout(0);
    }).has("setTimeout")
  ) {
    seen.push("node:timers/promises");
  }
  return seen;
}

const thisFile = new URL(import.meta.url).pathname;

const COMPILED_BUNDLE = "/$bunfs/";

const FRAME_PATTERNS = {
  tail: /:(\d+)(?::\d+)?\)?\s*$/,
  fileUrlPath: /^\/\/\/[^?]/,
  pathStart: /\/[^?]/,
} as const;

export function frameLocation(
  frame: string
): { readonly file: string; readonly at: string } | undefined {
  const tail = FRAME_PATTERNS.tail.exec(frame);
  const line = tail?.[1];
  if (tail === null || line === undefined) return undefined;
  const head = frame.slice(0, tail.index);
  const opened = Math.max(head.lastIndexOf("("), head.lastIndexOf(")"), head.lastIndexOf(":"));
  if (head.endsWith("node:", opened + 1)) return undefined;
  const location = head.slice(opened + 1);
  const start =
    head.endsWith("file:", opened + 1) && FRAME_PATTERNS.fileUrlPath.test(location)
      ? 2
      : location.search(FRAME_PATTERNS.pathStart);
  if (start === -1) return undefined;
  const query = location.indexOf("?", start);
  const file = location.slice(start, query === -1 ? location.length : query);
  return { file, at: `${file}:${line}` };
}

function isTestPath(path: string): boolean {
  return (
    /\.test\.[cm]?[jt]sx?$/.test(path) || path.includes("/__tests__/") || path.includes("/test/")
  );
}

export function placeArming(
  stack: string,
  prefixes: readonly string[]
): { readonly from: string } | "foreign" | "unplaced" {
  let bundled = false;
  for (const frame of stack.split("\n").slice(1)) {
    const location = frameLocation(frame);
    if (location === undefined || location.file === thisFile) continue;
    if (location.file.startsWith(COMPILED_BUNDLE)) {
      bundled = true;
      continue;
    }
    const prefix = prefixes.find((candidate) => location.file.startsWith(candidate));
    if (prefix === undefined) return "foreign";
    return isTestPath(location.file.slice(prefix.length - 1)) ? "foreign" : { from: location.at };
  }
  return bundled ? "foreign" : "unplaced";
}

function armingStack(): string {
  const limit = Error.stackTraceLimit;
  Error.stackTraceLimit = Number.POSITIVE_INFINITY;
  try {
    return new Error().stack ?? "";
  } finally {
    Error.stackTraceLimit = limit;
  }
}

export function recordTimers(
  roots: readonly string[],
  write: (step: TimerStep) => void
): () => void {
  const prefixes = roots.map((root) => (root.endsWith("/") ? root : `${root}/`));
  const original = {
    setTimeout: globalThis.setTimeout,
    setInterval: globalThis.setInterval,
    sleep: Bun.sleep,
    abortTimeout: AbortSignal.timeout,
  };
  let armed = 0;
  const arm = (api: WrappedApi, delay: unknown): number | undefined => {
    if (canaryCalling) {
      canarySeen.add(api);
      return undefined;
    }
    const place = placeArming(armingStack(), prefixes);
    if (place === "foreign") return undefined;
    armed += 1;
    const delayMs = typeof delay === "number" && Number.isFinite(delay) ? Math.max(0, delay) : 0;
    write(
      place === "unplaced"
        ? { unplaced: armed, delayMs }
        : { timer: armed, delayMs, from: place.from }
    );
    return armed;
  };
  const firing =
    (timer: number, handler: (...args: unknown[]) => unknown) =>
    (...args: unknown[]): unknown => {
      write({ fired: timer });
      return handler(...args);
    };
  const wrapped = (api: WrappedApi, scheduler: typeof setTimeout | typeof setInterval) =>
    ((handler: unknown, delay?: unknown, ...args: unknown[]) => {
      const timer = typeof handler === "function" ? arm(api, delay) : undefined;
      const callback =
        timer === undefined ? handler : firing(timer, handler as (...args: unknown[]) => unknown);
      return (scheduler as (...args: unknown[]) => unknown)(callback, delay, ...args);
    }) as unknown;
  globalThis.setTimeout = wrapped("setTimeout", original.setTimeout) as typeof setTimeout;
  globalThis.setInterval = wrapped("setInterval", original.setInterval) as typeof setInterval;
  Bun.sleep = ((until: number | Date) => {
    const timer = typeof until === "number" ? arm("Bun.sleep", until) : undefined;
    const sleeping = original.sleep(until);
    return timer === undefined ? sleeping : sleeping.then(() => write({ fired: timer }));
  }) as typeof Bun.sleep;
  AbortSignal.timeout = (delay: number): AbortSignal => {
    const timer = arm("AbortSignal.timeout", delay);
    const signal = original.abortTimeout.call(AbortSignal, delay);
    if (timer !== undefined) {
      signal.addEventListener("abort", () => write({ fired: timer }), { once: true });
    }
    return signal;
  };
  return () => {
    globalThis.setTimeout = original.setTimeout;
    globalThis.setInterval = original.setInterval;
    Bun.sleep = original.sleep;
    AbortSignal.timeout = original.abortTimeout;
  };
}

const PRELOAD_FILE = "timer-record-preload.ts";
const BUN_OPTIONS = "BUN_OPTIONS";

function forgetRecordEnvironment(): void {
  delete process.env[TIMER_RECORD_FILE];
  delete process.env[TIMER_RECORD_ROOTS];
  const options = process.env[BUN_OPTIONS];
  if (options === undefined) return;
  const kept: string[] = [];
  const words = options.split(/\s+/).filter((word) => word !== "");
  for (let index = 0; index < words.length; index += 1) {
    const word = words[index] ?? "";
    const next = words[index + 1] ?? "";
    if (word === "--preload" && next.endsWith(PRELOAD_FILE)) {
      index += 1;
    } else if (!(word.startsWith("--preload=") && word.endsWith(PRELOAD_FILE))) {
      kept.push(word);
    }
  }
  if (kept.length === 0) delete process.env[BUN_OPTIONS];
  else process.env[BUN_OPTIONS] = kept.join(" ");
}

export function recordTimersFromEnvironment(env: Record<string, string | undefined>): void {
  const file = env[TIMER_RECORD_FILE];
  const roots = (env[TIMER_RECORD_ROOTS] ?? "").split(":").filter((root) => root !== "");
  if (file === undefined || file === "" || roots.length === 0) return;
  forgetRecordEnvironment();
  const realSetInterval = globalThis.setInterval;
  const pid = process.pid;
  const write = (step: TimerStep): void => {
    try {
      appendFileSync(file, `${JSON.stringify({ ...step, pid })}\n`);
    } catch {}
  };
  recordTimers(roots, write);
  void import("node:timers/promises").then((module) => {
    timersPromises = module;
  });
  let alive = 0;
  realSetInterval(() => {
    alive += 1;
    write({ alive, canary: probeCanary() });
  }, TIMER_RECORD_ALIVE_MS).unref();
}

function isArming(step: unknown): step is Extract<TimerStep, { timer: number }> {
  return typeof step === "object" && step !== null && "timer" in step && "delayMs" in step;
}

function isUnplaced(step: unknown): step is Extract<TimerStep, { unplaced: number }> {
  return typeof step === "object" && step !== null && "unplaced" in step && "delayMs" in step;
}

function isFiring(step: unknown): step is Extract<TimerStep, { fired: number }> {
  return typeof step === "object" && step !== null && "fired" in step;
}

export function markRecord(file: string, mark: string): void {
  appendFileSync(file, `${JSON.stringify({ mark } satisfies TimerStep)}\n`);
}

export function markIndex(steps: readonly unknown[], mark: string): number {
  return steps.findIndex(
    (step) => typeof step === "object" && step !== null && "mark" in step && step.mark === mark
  );
}

export function stampAfter(
  steps: readonly unknown[],
  index: number
): Extract<TimerStep, { alive: number }> | undefined {
  return steps
    .slice(Math.max(0, index + 1))
    .find(
      (step): step is Extract<TimerStep, { alive: number }> =>
        typeof step === "object" &&
        step !== null &&
        "alive" in step &&
        "canary" in step &&
        Array.isArray(step.canary)
    );
}

export function timersBetween(
  steps: readonly unknown[],
  after: number,
  before: number
): TimerOnTheWay[] {
  const fired = new Set<number>();
  for (const step of steps.slice(0, Math.max(0, before))) {
    if (isFiring(step)) fired.add(step.fired);
  }
  const window = steps.slice(after + 1, Math.max(after + 1, before));
  const unplaced = window.filter(isUnplaced).filter((step) => fired.has(step.unplaced));
  if (unplaced.length > 0) {
    throw new Error(
      `the timer record could not place ${unplaced.length} timer(s) that ran on the way, whose ` +
        `arming stacks named no file: ${JSON.stringify(unplaced)}`
    );
  }
  return window
    .filter(isArming)
    .filter((step) => fired.has(step.timer))
    .map(({ delayMs, from }) => ({ delayMs, from }));
}

export function stepsOf(steps: readonly unknown[], pid: number): unknown[] {
  return steps.filter(
    (step) =>
      typeof step === "object" &&
      step !== null &&
      ("mark" in step || ("pid" in step && step.pid === pid))
  );
}
