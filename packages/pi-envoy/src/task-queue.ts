/** A queued task abandoned at its deadline: the queue has moved on, and the task's own
 *  continuation writes nothing when its await finally resolves. Module-private, so
 *  {@link taskWasAbandoned} is the one way to ask: the extension reads the rejection without
 *  naming the class. */
class AbandonedTaskError extends Error {}

/** Whether `error` is a queued task's deadline rejection, which a caller reads as a stall rather
 *  than as a failure of the work the task was doing. */
export function taskWasAbandoned(error: unknown): boolean {
  return error instanceof AbandonedTaskError;
}

class StepRefused extends Error {}

/** Refuses a step of a queued task: throws the error {@link stepWasRefused} recognizes, which ends
 *  the task. A task's handle calls it before the step acts. */
export function refuseStep(message: string): never {
  throw new StepRefused(message);
}

/** Whether `error` is a step the task's handle refused ({@link refuseStep}), which a caller reads
 *  as the end of the task rather than as a failure of the work the task was doing. */
export function stepWasRefused(error: unknown): boolean {
  return error instanceof StepRefused;
}

/** What the handle builder answers for one task: the handle the task acts through, and the record
 *  the queue gives `onRefused` when a refused step ended the task. */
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
  buildHandle: (live: () => boolean, deadlineAt: number) => RunningTask<Handle, Refusal>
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
              reject(
                new AbandonedTaskError(
                  `a queued task did not settle within ${taskDeadlineMs}ms and was abandoned; the queue moved on`
                )
              );
            }, taskDeadlineMs);
            const running = buildHandle(() => !abandoned, deadlineAt);
            // The task runs inside this promise so a synchronous throw is its rejection too.
            void (async () => task(running.handle))().then(
              (value) => {
                // Clear first: a healthy task must not leave a pending timer holding the process
                // open for a whole deadline.
                clearTimeout(timer);
                if (!abandoned) resolve(value);
              },
              (error: unknown) => {
                clearTimeout(timer);
                // An abandoned task's settlement is swallowed: the caller's promise rejected at
                // the deadline, and an unhandled rejection is fatal to the host.
                if (abandoned) return;
                // The task's handle refused a step, which ended the task. That is not a failure
                // to report. The caller gets the task's refusal record, because what the task
                // left behind is not always nothing.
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
