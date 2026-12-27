import assert from "node:assert/strict";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { until } from "./host-records-runtime";

/** Startup holds each extension's message until its handlers return, so a handler that waited for its own message would wait for the harness's limit of 30 seconds. */
const LONGER_MS = 10_000;

/** A session that comes back to waiting mail starts as fast as one with none, and each message shows once. */
export async function waitingMail(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const resumed = async (): Promise<number> => {
    const began = performance.now();
    await host.start(true);
    return performance.now() - began;
  };
  await host.kill();
  const quietMs = await resumed();

  await host.kill();
  const floor = relay.deliveries.length;
  const waiting = [piTag("waiting-card"), piTag("waiting-turn")] as const;
  await relay.agent(host.id, waiting[0]);
  await relay.person(host.id, waiting[1]);
  const waitingMs = await resumed();
  scenarios.note(host, "start-times", { quietMs, waitingMs });
  for (const words of waiting) {
    await scenarios.shown(host, words);
    // The listener can send a frame to the stopped process too, and nothing answers that one.
    await until(`an answer to ${words}`, () =>
      relay.deliveries.slice(floor).some((frame) => frame.data.includes(words) && relay.answers(frame).some((row) => row.data === "done")) ? true : undefined
    , 120_000);
  }
  for (const words of waiting) assert.equal((await scenarios.rows(host, words)).length, 1, "Waiting mail did not show exactly once");
  assert(waitingMs < quietMs + LONGER_MS, `The start with waiting mail took ${Math.round(waitingMs)} ms, and the one without took ${Math.round(quietMs)} ms`);
}
