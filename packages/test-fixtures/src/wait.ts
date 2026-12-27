import { jest } from "bun:test";
import { type Deadline, deadlineFor } from "./deadline";

const PACE_MS = 10;

export const LONGEST_TIMER_MS = 2 ** 31 - 1;

export type Truthy<T> = Exclude<T, false | 0 | 0n | "" | null | undefined>;

export async function until<T>(
  what: string,
  probe: () => T | PromiseLike<T>,
  ...extra: never[]
): Promise<Truthy<Awaited<T>>> {
  refuseExtra("until(what, probe)", extra);
  if (typeof probe !== "function") throw new TypeError("until's probe must be a function");
  const deadline = begin("until", what);
  let last = "the probe had returned nothing yet";
  for (;;) {
    const reading = await beforeDeadline(Promise.resolve(probe()), deadline);
    if (reading === undefined) {
      throw gaveUp("until", what, deadline, `the probe's promise had not settled; ${last}`);
    }
    if (isTruthy(reading.value)) return reading.value;
    last = `last read: ${Bun.inspect(reading.value)}`;
    refuseFakeTimers("until");
    const left = deadline.at - performance.now();
    if (left <= 0) throw gaveUp("until", what, deadline, last);
    await Bun.sleep(Math.min(PACE_MS, left));
  }
}

export async function settled<T>(
  what: string,
  promise: PromiseLike<T>,
  ...extra: never[]
): Promise<T> {
  refuseExtra("settled(what, promise)", extra);
  const deadline = begin("settled", what);
  const outcome = await beforeDeadline(Promise.resolve(promise), deadline);
  if (outcome === undefined) {
    throw gaveUp("settled", what, deadline, "the promise had not settled");
  }
  return outcome.value;
}

export async function span(ms: number, why: string, ...extra: never[]): Promise<void> {
  refuseExtra("span(ms, why)", extra);
  requireSpan("span", ms, why);
  const deadline = begin("span", why);
  refuseSpanPastDeadline("span", ms, why, deadline);
  await Bun.sleep(ms);
}

export function timeLeft(...extra: never[]): number {
  refuseExtra("timeLeft()", extra);
  refuseFakeTimers("timeLeft");
  return Math.min(LONGEST_TIMER_MS, Math.max(0, deadlineFor(performance.now(), "timeLeft").left));
}

function isTruthy<T>(value: T): value is Truthy<T> {
  return Boolean(value);
}

function refuseExtra(signature: string, extra: readonly unknown[]): void {
  if (extra.length === 0) return;
  throw new TypeError(
    `${signature} was given ${extra.length} argument${extra.length === 1 ? "" : "s"} more than ` +
      `it takes (${extra.map((argument) => Bun.inspect(argument)).join(", ")}). No wait takes a ` +
      "duration: each ends at its row's deadline, which the command's --timeout sets " +
      "(@legion/test-fixtures/wait)."
  );
}

function refuseFakeTimers(caller: string): void {
  if (!jest.isFakeTimers()) return;
  throw new Error(
    `${caller} refuses to wait under jest.useFakeTimers(): the fake clock holds Date.now(), ` +
      "performance.now() and every timer still, so the wait would never reach its deadline. " +
      "Advance the fake clock to the moment the fact happens (jest.advanceTimersByTime), then " +
      "read it."
  );
}

function requireSpan(caller: string, ms: number, why: string): void {
  if (typeof ms !== "number" || !Number.isFinite(ms) || ms < 0) {
    throw new TypeError(
      `${caller}'s span must be a number of milliseconds, not ${Bun.inspect(ms)}`
    );
  }
  if (typeof why !== "string" || why.trim() === "") {
    throw new TypeError(
      `${caller} needs a why: which proof from state, or from a later action, does not reach ` +
        "the code"
    );
  }
}

function begin(caller: string, what: string): Deadline {
  if (typeof what !== "string" || what.trim() === "") {
    throw new TypeError(`${caller} needs a what that names the fact it waits for`);
  }
  refuseFakeTimers(caller);
  return deadlineFor(performance.now(), caller);
}

function refuseSpanPastDeadline(caller: string, ms: number, why: string, deadline: Deadline): void {
  const left = deadline.at - performance.now();
  if (ms <= left) return;
  throw new Error(
    `${caller}: a span of ${ms} ms (${why}) would end after the deadline, ${deadline.source}: ` +
      `${Math.max(0, Math.floor(left))} ms are left`
  );
}

async function beforeDeadline<T>(
  promise: Promise<T>,
  deadline: Deadline
): Promise<{ readonly value: T } | undefined> {
  const left = deadline.at - performance.now();
  if (left > LONGEST_TIMER_MS) return { value: await promise };
  const passed = Promise.withResolvers<undefined>();
  const timer = setTimeout(passed.resolve, Math.max(0, left), undefined);
  try {
    return await Promise.race([promise.then((value) => ({ value })), passed.promise]);
  } finally {
    clearTimeout(timer);
  }
}

function gaveUp(caller: string, what: string, deadline: Deadline, detail: string): Error {
  return new Error(`${caller} gave up waiting for ${what}, ${deadline.source}; ${detail}`);
}
