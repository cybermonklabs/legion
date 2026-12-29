import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const ROUNDS = 3;
const WRITES_ON_MS = 6_000;
const LATE_SAVE_MS = 8_000;

const isWhole = (line: string): boolean => {
  try {
    JSON.parse(line);
    return true;
  } catch {
    return false;
  }
};

/**
 * A pod is replaced while it still runs and writes, with a plugin that keeps no records.
 * Its launcher may save nothing over the conversation once the replacement has taken the session.
 */
export async function oldLauncherSaves(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const taken = async (at: Host, name: string): Promise<{ words: string; delivery: Json }> => {
    const words = tag(name);
    const floor = relay.deliveries.length;
    await relay.publish(at.id, words);
    const delivery = await relay.delivery(at.id, words, floor);
    await scenarios.shown(at, words);
    await relay.done(delivery);
    return { words, delivery };
  };
  let old = host;
  const seen: Json[] = [];
  for (let round = 0; round < ROUNDS; round += 1) {
    const before = await taken(old, `replace-${round}-before`);
    const next = scenarios.host(join(host.dir, `replacement-${round}`), false, old.id, old.run);
    next.generation = old.generation;
    const typed: string[] = [];
    let isWriting = true;
    const writes = (async () => {
      while (isWriting) {
        const words = tag(`replace-${round}-old-pod-${typed.length}`);
        typed.push(words);
        await old.prompt(words);
        await Bun.sleep(250);
      }
    })();
    let atTheTake = 0;
    try {
      await next.start(true);
      atTheTake = typed.length;
      await Bun.sleep(WRITES_ON_MS);
    } finally {
      isWriting = false;
      await writes;
    }
    const saved = await next.stored("transcript");
    const after = await taken(next, `replace-${round}-after`);
    await Bun.sleep(LATE_SAVE_MS);
    const settled = await next.stored("transcript");
    const inTheOldPod = await old.file("transcript");
    const again = await relay.deliverDirectly(next.id, before.delivery.data);
    await relay.done(again);
    const kept = typed.map((words) => settled.includes(words));
    const result = {
      round,
      typed: typed.length,
      typedAfterTheTake: typed.length - atTheTake,
      writtenInTheOldPodAfterTheTake: typed
        .slice(atTheTake)
        .filter((words) => inTheOldPod.includes(words)).length,
      savedAfterTheTake: typed.slice(atTheTake).filter((words) => settled.includes(words)).length,
      changedLate: typed.filter((words) => saved.includes(words) !== settled.includes(words)).length,
      hasGap: kept.slice(0, kept.lastIndexOf(true) + 1).includes(false),
      brokenLines: settled.split("\n").filter((line) => line.trim() !== "" && !isWhole(line)).length,
      afterRows: matching(settled, next.id, after.words).length,
      beforeRowsAfterARepeat: matching(await next.stored("transcript"), next.id, before.words).length,
    };
    seen.push(result);
    record(join(host.dir, "old-launcher.jsonl"), result);
    console.log(`LIST old-launcher ${JSON.stringify(result)}`);
    await next.capture(`replacement-${round}`);
    await old.kill(true);
    old = next;
  }
  for (const { round, writtenInTheOldPodAfterTheTake, ...row } of seen) {
    if (writtenInTheOldPodAfterTheTake === 0)
      throw new Refusal(
        `The old pod of round ${round} wrote nothing after the replacement took the session, so its launcher had nothing to save`
      );
    assert.deepEqual(
      {
        savedAfterTheTake: row.savedAfterTheTake,
        changedLate: row.changedLate,
        hasGap: row.hasGap,
        brokenLines: row.brokenLines,
        afterRows: row.afterRows,
      },
      { savedAfterTheTake: 0, changedLate: 0, hasGap: false, brokenLines: 0, afterRows: 1 },
      `The old pod's launcher changed what the replacement of round ${round} holds`
    );
  }
}
