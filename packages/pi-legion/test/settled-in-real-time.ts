import { realTimeDeadline } from "@legion/test-fixtures/deadline";

export async function settledInRealTime<T>(what: string, promise: PromiseLike<T>): Promise<T> {
  const deadline = realTimeDeadline("settledInRealTime");
  return await Promise.race([
    promise,
    deadline.reached.then((): never => {
      throw new Error(`settledInRealTime gave up waiting for ${what}, ${deadline.source}`);
    }),
  ]);
}
