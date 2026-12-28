import { realTimeDeadline } from "./deadline";

export function turn(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setImmediate(resolve);
  return promise;
}

export interface TurnsUntilOptions {
  readonly state?: () => string;
  readonly each?: () => void;
  readonly turn?: () => Promise<void>;
}

const OPTIONS: readonly string[] = ["state", "each", "turn"];

export async function turnsUntil(
  what: string,
  done: () => boolean,
  options: TurnsUntilOptions = {},
  ...extra: never[]
): Promise<void> {
  const unknown = Object.keys(options).filter((name) => !OPTIONS.includes(name));
  if (extra.length > 0 || unknown.length > 0 || typeof done !== "function") {
    throw new TypeError(
      `turnsUntil(what, done, { state, each, turn }) was given ${Bun.inspect([...unknown, ...extra])} ` +
        "beside what it takes, or a done that is no function. No wait takes a duration: each " +
        "ends at its row's deadline, which the command's --timeout sets (@legion/test-fixtures/wait)."
    );
  }
  if (typeof what !== "string" || what.trim() === "") {
    throw new TypeError("turnsUntil needs a what that names the fact it waits for");
  }
  const deadline = realTimeDeadline("turnsUntil");
  for (;;) {
    if (done()) return;
    if (deadline.passed()) {
      const state = options.state === undefined ? "" : ` (${options.state()})`;
      throw new Error(`turnsUntil gave up waiting for ${what}, ${deadline.source}${state}`);
    }
    options.each?.();
    await (options.turn ?? turn)();
  }
}

export async function settledInRealTime<T>(
  what: string,
  promise: PromiseLike<T>,
  state?: () => string
): Promise<T> {
  const deadline = realTimeDeadline("settledInRealTime");
  return await Promise.race([
    promise,
    deadline.reached.then((): never => {
      const told = state === undefined ? "" : ` (${state()})`;
      throw new Error(`settledInRealTime gave up waiting for ${what}, ${deadline.source}${told}`);
    }),
  ]);
}

export function rejectAtDeadline<T>(
  what: string,
  fact: { readonly promise: Promise<T>; readonly reject: (reason: Error) => void },
  state?: () => string
): Promise<T> {
  settledInRealTime(what, fact.promise, state).catch(fact.reject);
  return fact.promise;
}
