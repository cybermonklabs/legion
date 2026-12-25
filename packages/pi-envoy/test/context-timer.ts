import { AsyncLocalStorage } from "node:async_hooks";

const dueOfRunningTimer = new AsyncLocalStorage<number>();

export function contextTimeout(
  horizonMs: number,
  ran: Promise<void>[]
): (callback: () => void, delayMs: number) => void {
  return (callback, delayMs) => {
    const due = (dueOfRunningTimer.getStore() ?? 0) + Math.max(delayMs, 1);
    if (due > horizonMs) return;
    ran.push(Promise.resolve().then(() => dueOfRunningTimer.run(due, callback)));
  };
}
