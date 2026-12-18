import { realTimeDeadline } from "@legion/test-fixtures/deadline";

/**
 * Waits for the fact `promise` carries, by the row's deadline read in real time, where
 * `@legion/test-fixtures/wait`'s `settled` cannot wait: while the row runs on Bun's fake clock,
 * which holds every timer, or while it records `globalThis.setTimeout`, whose records `settled`'s
 * own timer would join. It races the promise's fulfilment and its rejection against the deadline,
 * resolves with the value or rethrows the original error, and fails naming `what` when the deadline
 * comes first. It takes no duration and moves no clock.
 */
export async function settledInRealTime<T>(what: string, promise: PromiseLike<T>): Promise<T> {
  const deadline = realTimeDeadline("settledInRealTime");
  return await Promise.race([
    promise,
    deadline.reached.then((): never => {
      throw new Error(`settledInRealTime gave up waiting for ${what}, ${deadline.source}`);
    }),
  ]);
}
