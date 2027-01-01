import { spyOn } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { NatsConnectionImpl } from "@nats-io/nats-core/internal";

export function captureStallPings() {
  const schedule = globalThis.setTimeout;
  const pending = new Map<unknown, () => void>();
  const timers = spyOn(globalThis, "setTimeout").mockImplementation(((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => {
    if (delay !== 10_000) return schedule(callback, delay, ...args);
    const timer = schedule(() => {
      pending.delete(timer);
      callback(...args);
    }, delay);
    pending.set(timer, () => {
      pending.delete(timer);
      clearTimeout(timer);
      callback(...args);
    });
    return timer;
  }) as typeof setTimeout);

  return {
    async drive(connection: NatsConnectionImpl): Promise<void> {
      const heartbeat = connection.protocol.heartbeats;
      for (let pass = 0; pass <= heartbeat.maxOut; pass++) {
        const run = pending.get(heartbeat.timer);
        if (run === undefined) throw new Error("the frozen NATS connection has no armed heartbeat");
        run();
        if (heartbeat.timer === undefined) return;
        await turn();
      }
      throw new Error("the frozen NATS connection did not stop its heartbeat");
    },
    restore(): void {
      timers.mockRestore();
      pending.clear();
    },
  };
}
