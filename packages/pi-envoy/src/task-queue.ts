class AbandonedTaskError extends Error {
  override readonly name = "AbandonedTaskError";
}

export function taskWasAbandoned(error: unknown): boolean {
  return error instanceof AbandonedTaskError;
}

class StepRefused extends Error {}

export function refuseStep(message: string): never {
  throw new StepRefused(message);
}

export function stepWasRefused(error: unknown): boolean {
  return error instanceof StepRefused;
}

export interface RunningTask<Handle, Refusal> {
  readonly handle: Handle;
  readonly refusal: Refusal;
}

export interface TaskQueue<Handle, Refusal> {
  readonly run: <T>(
    task: (handle: Handle) => Promise<T>,
    onRefused?: (refusal: Refusal) => void
  ) => Promise<T | undefined>;
  readonly settled: () => Promise<unknown>;
}

export const createQueue = <Handle, Refusal>(
  deadlineMs: () => number,
  buildHandle: (givenUp: AbortSignal, deadlineAt: number) => RunningTask<Handle, Refusal>
): TaskQueue<Handle, Refusal> => {
  let tail: Promise<unknown> = Promise.resolve();
  return {
    run<T>(
      task: (handle: Handle) => Promise<T>,
      onRefused?: (refusal: Refusal) => void
    ): Promise<T | undefined> {
      const next = tail.then(
        () =>
          new Promise<T | undefined>((resolve, reject) => {
            const givenUp = new AbortController();
            const taskDeadlineMs = deadlineMs();
            const deadlineAt = performance.now() + taskDeadlineMs;
            const timer = setTimeout(() => {
              const abandoned = new AbandonedTaskError(
                `a queued task did not settle within ${taskDeadlineMs}ms and was abandoned; the queue moved on`
              );
              givenUp.abort(abandoned);
              reject(abandoned);
            }, taskDeadlineMs);
            const running = buildHandle(givenUp.signal, deadlineAt);
            const work = (async () => task(running.handle))();
            tail = Promise.all([tail, work.catch(() => undefined)]);
            void work.then(
              (value) => {
                clearTimeout(timer);
                if (!givenUp.signal.aborted) resolve(value);
              },
              (error: unknown) => {
                clearTimeout(timer);
                if (givenUp.signal.aborted) return;
                if (error instanceof StepRefused) {
                  onRefused?.(running.refusal);
                  resolve(undefined);
                } else reject(error);
              }
            );
          })
      );
      tail = next.catch(() => undefined);
      return next;
    },
    settled: (): Promise<unknown> => tail,
  };
};
