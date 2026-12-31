import { AsyncLocalStorage } from "node:async_hooks";

export class WakeDeadlineExceeded extends Error {
  override name = "WakeDeadlineExceeded";

  constructor() {
    super("The wake reached its time limit");
  }
}

interface WakeTiming {
  deadlineMs?: number;
  monotonicNow?(): number;
}

interface WakeDeadline {
  end: number;
  now(): number;
  cancellation: AbortController;
}

const deadlines = new AsyncLocalStorage<WakeDeadline>();
const defaultDeadlineMs = 235_000;

export function remainingWakeMs(): number {
  const deadline = deadlines.getStore();
  if (!deadline) return Infinity;
  return deadline.cancellation.signal.aborted ? 0 : Math.max(0, deadline.end - deadline.now());
}

export function wakeDeadlineSignal(): AbortSignal | undefined {
  return deadlines.getStore()?.cancellation.signal;
}

export function checkWakeDeadline(): void {
  if (remainingWakeMs() > 0) return;
  const cancellation = deadlines.getStore()?.cancellation;
  const expired = new WakeDeadlineExceeded();
  cancellation?.abort(expired);
  throw expired;
}

async function raceDeadline<T>(action: () => Promise<T>): Promise<T> {
  checkWakeDeadline();
  const signal = wakeDeadlineSignal();
  const expired = Promise.withResolvers<never>();
  const onExpiry = () => expired.reject(new WakeDeadlineExceeded());
  signal?.addEventListener("abort", onExpiry, { once: true });
  try {
    const running = Promise.resolve().then(() => {
      checkWakeDeadline();
      return action();
    });
    const result = await Promise.race([running, expired.promise]);
    checkWakeDeadline();
    return result;
  } finally {
    signal?.removeEventListener("abort", onExpiry);
  }
}

export function withWakeDeadline<T>(timing: WakeTiming, action: () => Promise<T>): Promise<T> {
  return deadlines.getStore() ? raceDeadline(action) : withIndependentWakeDeadline(timing, action);
}

export async function withIndependentWakeDeadline<T>(
  { deadlineMs = defaultDeadlineMs, monotonicNow = () => performance.now() }: WakeTiming,
  action: () => Promise<T>
): Promise<T> {
  const cancellation = new AbortController();
  const timer = setTimeout(() => cancellation.abort(new WakeDeadlineExceeded()), deadlineMs);
  try {
    const deadline = { end: monotonicNow() + deadlineMs, now: monotonicNow, cancellation };
    return await deadlines.run(deadline, () => raceDeadline(action));
  } finally {
    clearTimeout(timer);
    cancellation.abort(new WakeDeadlineExceeded());
  }
}
