class AbandonedTaskError extends Error {}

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
  readonly finished?: () => void;
  readonly abandoned?: () => void;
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
  buildHandle: (live: () => boolean, deadlineAt: number) => RunningTask<Handle, Refusal>,
  onAbandoned?: () => void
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
            let abandoned = false;
            const taskDeadlineMs = deadlineMs();
            const deadlineAt = performance.now() + taskDeadlineMs;
            const timer = setTimeout(() => {
              abandoned = true;
              onAbandoned?.();
              running.abandoned?.();
              reject(
                new AbandonedTaskError(
                  `a queued task did not settle within ${taskDeadlineMs}ms and was abandoned; the queue moved on`
                )
              );
            }, taskDeadlineMs);
            const running = buildHandle(() => !abandoned, deadlineAt);
            void (async () => task(running.handle))().then(
              (value) => {
                clearTimeout(timer);
                if (!abandoned) running.finished?.();
                if (!abandoned) resolve(value);
              },
              (error: unknown) => {
                clearTimeout(timer);
                if (abandoned) return;
                running.finished?.();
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
