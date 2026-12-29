import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, until } from "./host-records-runtime";

const LONGER_MS = 10_000;
const OLDER_BUILD = "scripts/e2e/lib/host-records-pi-older-build.ts";

/** Oh My Pi lacks the function that tells when a line is saved, at a first start and at a restart, and has it at the last one. */
export async function cannotTellSaves(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, rig } = scenarios;
  const host = scenarios.pi(dir);
  const sent: { words: string; delivery: Json }[] = [];
  const showsOnce = async (words: string, delivery: Json): Promise<void> => {
    await scenarios.shown(host, words);
    await scenarios.committed(host, delivery);
    await relay.done(delivery);
    sent.push({ words, delivery });
  };
  const requireSaid = (starts: number): void => {
    const removals = jsonl(readFileSync(join(host.root, "proof", "older-build.jsonl"), "utf8"));
    assert.deepEqual(
      removals.map(({ had, has }) => [had, has]),
      Array.from({ length: starts }, () => [true, false]),
      "The driver did not take the function from this Oh My Pi, so nothing was proven"
    );
    assert.equal(
      host.programLog().split("cannot say when a line is saved").length - 1,
      starts,
      "The plugin did not say exactly once for each start that this Oh My Pi cannot tell a save"
    );
  };
  host.extensionsBefore = [join(rig.root, OLDER_BUILD)];
  await host.start();
  const topic = teamTopic("cannot-tell-saves");
  await scenarios.follow(host, topic);
  for (const from of ["session", "person"] as const) {
    const words = piTag(`older-build-${from}`);
    await showsOnce(words, await scenarios.send(host, words, from === "person"));
  }
  requireSaid(1);
  for (const [label, extensions] of [
    ["older-build", host.extensionsBefore],
    ["full-build", []],
  ] as const) {
    const words = piTag(`before-the-${label}`);
    const floor = relay.deliveries.length;
    await scenarios.restart(host, async () => {
      host.extensionsBefore = extensions;
      await relay.publish(host.id, words, {}, topic);
    });
    await showsOnce(words, await relay.settled(host.id, words, floor));
    for (const { words, delivery } of sent) await scenarios.again(host, delivery, words);
    requireSaid(2);
  }
}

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
    await until(
      `an answer to ${words}`,
      () =>
        relay.deliveries
          .slice(floor)
          .some(
            (frame) =>
              frame.data.includes(words) && relay.answers(frame).some((row) => row.data === "done")
          )
          ? true
          : undefined,
      120_000
    );
  }
  for (const words of waiting)
    assert.equal(
      (await scenarios.rows(host, words)).length,
      1,
      "Waiting mail did not show exactly once"
    );
  assert(
    waitingMs < quietMs + LONGER_MS,
    `The start with waiting mail took ${Math.round(waitingMs)} ms, and the one without took ${Math.round(quietMs)} ms`
  );
}
