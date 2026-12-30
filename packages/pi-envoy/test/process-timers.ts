export interface TimerOwner {
  readonly name: string;
  readonly alive: () => boolean;
  readonly run: <T>(body: () => T) => T;
  readonly touched: () => void;
}

export interface ProcessTimers {
  readonly pending: (owner: TimerOwner) => number;
  readonly freeze: (owner: TimerOwner) => void;
  readonly uninstall: () => void;
}

const TIMED_OUT = "The operation timed out.";

export function installProcessTimers(current: () => TimerOwner | undefined): ProcessTimers {
  const underlying = {
    setTimeout: globalThis.setTimeout,
    setInterval: globalThis.setInterval,
    clearTimeout: globalThis.clearTimeout,
    clearInterval: globalThis.clearInterval,
    abortTimeout: AbortSignal.timeout,
  };
  const armed = new Map<TimerOwner, Set<Timer>>();
  const owned = (owner: TimerOwner): Set<Timer> => {
    let handles = armed.get(owner);
    if (handles === undefined) {
      handles = new Set();
      armed.set(owner, handles);
    }
    return handles;
  };
  const forget = (handle: Timer | undefined): void => {
    if (handle === undefined) return;
    for (const handles of armed.values()) handles.delete(handle);
  };
  const arm = (
    repeat: boolean,
    callback: (...args: unknown[]) => void,
    delay: number | undefined,
    args: unknown[]
  ): Timer => {
    const start = repeat ? underlying.setInterval : underlying.setTimeout;
    const owner = current();
    if (owner === undefined) return start(callback, delay, ...args);
    if (!owner.alive()) {
      const never = start(() => undefined, delay);
      (repeat ? underlying.clearInterval : underlying.clearTimeout)(never);
      return never;
    }
    const handle: Timer = start(() => {
      if (!repeat) owned(owner).delete(handle);
      if (!owner.alive()) return;
      owner.touched();
      owner.run(() => callback(...args));
    }, delay);
    owned(owner).add(handle);
    return handle;
  };
  globalThis.setTimeout = ((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => arm(false, callback, delay, args)) as typeof setTimeout;
  globalThis.setInterval = ((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => arm(true, callback, delay, args)) as typeof setInterval;
  globalThis.clearTimeout = ((handle?: Timer) => {
    forget(handle);
    underlying.clearTimeout(handle);
  }) as typeof clearTimeout;
  globalThis.clearInterval = ((handle?: Timer) => {
    forget(handle);
    underlying.clearInterval(handle);
  }) as typeof clearInterval;
  AbortSignal.timeout = (ms: number): AbortSignal => {
    const owner = current();
    const source = underlying.abortTimeout.call(AbortSignal, ms);
    if (owner === undefined) return source;
    const gated = new AbortController();
    source.addEventListener(
      "abort",
      () => {
        if (!owner.alive()) return;
        owner.touched();
        gated.abort(source.reason ?? new DOMException(TIMED_OUT, "TimeoutError"));
      },
      { once: true }
    );
    return gated.signal;
  };
  return {
    pending: (owner) => armed.get(owner)?.size ?? 0,
    freeze: (owner) => {
      for (const handle of armed.get(owner) ?? []) {
        underlying.clearTimeout(handle);
        underlying.clearInterval(handle);
      }
      armed.delete(owner);
    },
    uninstall: () => {
      globalThis.setTimeout = underlying.setTimeout;
      globalThis.setInterval = underlying.setInterval;
      globalThis.clearTimeout = underlying.clearTimeout;
      globalThis.clearInterval = underlying.clearInterval;
      AbortSignal.timeout = underlying.abortTimeout;
    },
  };
}
