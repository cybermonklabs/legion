import { jest } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import type { StallWatchdog } from "../src/stall-watchdog";

const DRAIN_TURNS = 25;

async function drain(): Promise<void> {
  for (let turns = 0; turns < DRAIN_TURNS; turns += 1) await turn();
}

export interface HeldSweep {
  readonly handedBack: () => boolean;
  readonly advance: (ms: number) => Promise<void>;
}

export async function sweepOnFakeClock(
  watchdog: StallWatchdog,
  look: (sweep: HeldSweep) => Promise<void> | void
): Promise<void> {
  jest.useFakeTimers();
  try {
    let handedBack = false;
    const sweeping = watchdog.sweep().then(() => {
      handedBack = true;
    });
    await drain();
    await look({
      handedBack: () => handedBack,
      advance: async (ms) => {
        jest.advanceTimersByTime(ms);
        await drain();
      },
    });
    await sweeping;
  } finally {
    jest.useRealTimers();
  }
}
