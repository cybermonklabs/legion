import { jest } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { HOST_SHUTDOWN_HANDLER_MS } from "../src/session-shutdown";

export async function shutdownOnFakeClock(
  shutdown: () => Promise<unknown> | undefined
): Promise<{ readonly began: number; readonly tookMs: number }> {
  jest.useFakeTimers();
  try {
    const began = Date.now();
    let done = false;
    void shutdown()?.then(() => {
      done = true;
    });
    await turnsUntil(
      "the session_shutdown handler to settle, or the clock to reach the host's limit",
      () => done || Date.now() - began >= HOST_SHUTDOWN_HANDLER_MS,
      { each: () => jest.advanceTimersByTime(1) }
    );
    return { began, tookMs: done ? Date.now() - began : HOST_SHUTDOWN_HANDLER_MS };
  } finally {
    jest.useRealTimers();
  }
}
