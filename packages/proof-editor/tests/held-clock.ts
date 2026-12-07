// A clock a row holds: a stand-in for the bare global `setTimeout` and `clearTimeout` that runs
// no timer until the row steps it, so the row fixes the order timers run in and how long a batch
// holds the thread; and `withStandIn`, which puts that stand-in, or any other, in a global's place
// for the length of a row's act.
import { turn } from "@legion/test-fixtures/fake-clock";

/** A timer on the held clock `createHeldClock` drives. */
interface HeldTimer {
  readonly callback: () => void;
  readonly due: number;
  readonly id: number;
}

/** A stand-in clock for the bare global `setTimeout` and `clearTimeout`, so a row fixes the
 *  order timers run in and how long a batch holds the thread. */
export function createHeldClock() {
  let now = 0;
  let nextId = 1;
  const scheduled: HeldTimer[] = [];

  const setTimeoutStandIn = (
    callback: (...args: unknown[]) => void,
    delay = 0,
    ...args: unknown[]
  ): number => {
    const wait = Math.max(0, Number(delay) || 0);
    const id = nextId;
    nextId += 1;
    scheduled.push({ callback: () => callback(...args), due: now + wait, id });
    return id;
  };

  const clearTimeoutStandIn = (id: number | undefined): void => {
    const index = scheduled.findIndex((timer) => timer.id === id);
    if (index >= 0) scheduled.splice(index, 1);
  };

  /** Runs the earliest due timer (ties broken by registration order), advances `now` to at least
   *  its `due`, and waits out one turn of the real event loop (`turn`), inside which every
   *  promise the timer's code has chained settles: `turn` waits on `setImmediate`, which this
   *  clock does not stand in for. Answers false when no timer remains. */
  const runNext = async (): Promise<boolean> => {
    if (scheduled.length === 0) return false;
    let earliest = 0;
    for (let index = 1; index < scheduled.length; index += 1) {
      if (scheduled[index].due < scheduled[earliest].due) earliest = index;
    }
    const [timer] = scheduled.splice(earliest, 1);
    if (timer.due > now) now = timer.due;
    timer.callback();
    await turn();
    return true;
  };

  return {
    clearTimeout: clearTimeoutStandIn,
    runNext,
    setTimeout: setTimeoutStandIn,
    /** Advances the clock while a synchronous task (such as a batch) holds the thread. */
    spend: (ms: number): void => {
      now += ms;
    },
  };
}

/** Runs `act` with `value` standing in for `target`'s own `key`, and puts back whatever was
 *  there. `undefined` runs it with no `key` on `target` at all. */
export async function withStandIn<T>(
  target: object,
  key: string,
  value: unknown,
  act: () => Promise<T>
): Promise<T> {
  const had = Object.getOwnPropertyDescriptor(target, key);
  if (value === undefined) {
    Reflect.deleteProperty(target, key);
  } else {
    Object.defineProperty(target, key, { configurable: true, value, writable: true });
  }
  try {
    return await act();
  } finally {
    Reflect.deleteProperty(target, key);
    if (had !== undefined) Object.defineProperty(target, key, had);
  }
}
