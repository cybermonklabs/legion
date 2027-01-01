// Oh My Pi's pendingWork() names the next deadline of the timers that an extension makes with
// `ctx.setInterval` and `ctx.setTimeout` (`earliestWakeup`), and counts no plain timer. So the
// plugin puts work that the session owes on those timers, and work that only keeps a registration
// or a view fresh on plain ones.

export interface CountingHost {
  readonly setInterval: (callback: () => void, intervalMs: number) => unknown;
  readonly clearTimer?: (handle: never) => void;
}

/**
 * Runs `run` every `delayMs` on the host's timers, which its pendingWork() counts, until the
 * returned function stops it. A host without `clearTimer` keeps calling, so a stopped timer runs
 * nothing.
 */
export function countedInterval(host: CountingHost, run: () => void, delayMs: number): () => void {
  let stopped = false;
  const handle = host.setInterval(() => {
    if (!stopped) run();
  }, delayMs);
  return () => {
    stopped = true;
    if (handle !== undefined) host.clearTimer?.(handle as never);
  };
}

/**
 * The process's own timers, which the host does not count. The passive helpers below reach them
 * through this object, so a test can hold them and tick them by hand.
 */
export const plainTimers = {
  setInterval: (run: () => void, delayMs: number): Timer => setInterval(run, delayMs),
  clearInterval: (handle: Timer): void => clearInterval(handle),
  setTimeout: (run: () => void, delayMs: number): Timer => setTimeout(run, delayMs),
};

/**
 * Runs `run` on a plain timer, which the host does not count. The host's timers report a throw
 * and carry on; a throw from a plain timer would end the process, so `failed` gets it here.
 */
function passive(run: () => void | Promise<void>, failed: (error: unknown) => void): () => void {
  return () => {
    try {
      const result = run();
      if (result instanceof Promise) result.catch(failed);
    } catch (error) {
      failed(error);
    }
  };
}

/** A plain repeating timer that does not keep the process alive; the returned function stops it. */
export function passiveInterval(
  run: () => void | Promise<void>,
  delayMs: number,
  failed: (error: unknown) => void
): () => void {
  let stopped = false;
  const guarded = passive(run, failed);
  const handle = plainTimers.setInterval(() => {
    if (!stopped) guarded();
  }, delayMs);
  handle.unref?.();
  return () => {
    stopped = true;
    plainTimers.clearInterval(handle);
  };
}

/** A plain one-shot timer that does not keep the process alive. */
export function passiveTimeout(
  run: () => void | Promise<void>,
  delayMs: number,
  failed: (error: unknown) => void
): Timer {
  const handle = plainTimers.setTimeout(passive(run, failed), delayMs);
  handle.unref?.();
  return handle;
}
