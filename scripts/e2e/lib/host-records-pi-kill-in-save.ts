import assert from "node:assert/strict";
import { join } from "node:path";
import type { PiHost, SaveHold } from "./host-records-pi-host";
import { piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { holdRecordBehindRow } from "./host-records-pi-sql-row-freeze";
import { type Json, record, rowText, until } from "./host-records-runtime";

const QUIET_MS = 15_000;

type Moment = "line" | "line-after-the-wait" | "commit" | "record";

const kills: readonly (readonly ["session" | "person", Moment])[] = [
  ["session", "line"],
  ["person", "line"],
  ["session", "record"],
  ["person", "record"],
  ["person", "line-after-the-wait"],
  ["session", "commit"],
];

/** Runs `work` while PostgreSQL holds a save, and lets that save go at its end, also when `work` fails. */
export async function whileHeld<Result>(
  hold: SaveHold,
  work: () => Promise<Result>
): Promise<Result> {
  try {
    return await work();
  } finally {
    await hold.release();
  }
}

/** Waits until PostgreSQL holds the save. */
export async function untilHeld(hold: SaveHold): Promise<void> {
  await until(
    "PostgreSQL to hold the save",
    async () => ((await hold.isHeld()) ? true : undefined),
    60_000
  );
}

async function killWhileHeld(
  scenarios: PiScenarios,
  host: PiHost,
  hold: SaveHold,
  words: string,
  [from, moment]: (typeof kills)[number]
): Promise<{ readonly delivery: Json; readonly savedAtKill: number }> {
  const { relay, door } = scenarios;
  const waits = host.savesGivenUp().length;
  const delivery = await scenarios.send(host, words, from === "person");
  await untilHeld(hold);
  await until("the agent to read the message", () =>
    door.requests(words).length > 0 ? true : undefined
  );
  if (moment === "line-after-the-wait")
    await until(
      "the plugin to give up a wait for the save",
      () => (host.savesGivenUp().length > waits ? true : undefined),
      120_000
    );
  relay.assertHeld(delivery);
  const savedAtKill = (await scenarios.rows(host, words)).length;
  await host.kill();
  return { delivery, savedAtKill };
}

async function killedInTheSave(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  kill: (typeof kills)[number]
): Promise<boolean> {
  const { relay } = scenarios;
  const [from, moment] = kill;
  const words = piTag(`killed-in-the-save-${moment}-${from}`);
  const recordHold = moment === "record" ? await holdRecordBehindRow(host, words) : undefined;
  const hold =
    recordHold ?? await host.holdSave([words], moment === "commit" ? "commit" : "insert");
  const { delivery, savedAtKill } = await whileHeld(hold, async () => {
    const killed = await killWhileHeld(scenarios, host, hold, words, kill);
    await recordHold?.endConnections();
    return killed;
  });
  relay.assertHeld(delivery);
  const kept = (await scenarios.rows(host, words)).length;
  const { event_id: eventId } = JSON.parse(delivery.data) as Json;
  const completionsAfterRelease = (await scenarios.records(host, "completion")).filter(
    ({ payload }) => payload.identity.eventId === eventId
  ).length;
  record(join(dir, "killed-in-the-save.jsonl"), {
    stage: "released-before-restart", words, from, moment, savedAtKill, kept, completionsAfterRelease,
  });
  if (moment === "record")
    assert.equal(
      completionsAfterRelease, 0, "PostgreSQL saved the record of the killed program"
    );
  const floor = relay.deliveries.length;
  await host.start(true);
  await until(
    "the message to end after the restart",
    () => relay.answered(host.id, words, floor),
    180_000
  );
  await Bun.sleep(QUIET_MS);
  const rows = await scenarios.rows(host, words);
  const says = rows.map((row) => saysItMayBeARepeat(rowText(row)));
  record(join(dir, "killed-in-the-save.jsonl"), { words, from, moment, savedAtKill, kept, says });
  assert.equal(rows.length, 1, `The conversation has the message ${rows.length} times`);
  assert.deepEqual(
    says,
    [kept === 0],
    kept === 0
      ? "A message that the agent had read came again without a word that it may be a repeat"
      : "A message whose line was saved showed again"
  );
  await scenarios.again(host, delivery, words);
  return moment === "record"
    ? savedAtKill === 1
    : savedAtKill === 0 && kept === (moment === "commit" ? 1 : 0);
}

/** The program is killed while PostgreSQL holds the save or the commit of a message's line, or the save of its record. */
export async function killInTheSave(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir, { storage: "sql" });
  await host.start();
  for (const kill of kills) {
    assert(
      await killedInTheSave(scenarios, host, dir, kill),
      `The kill did not come at the moment that was wanted: ${kill.join(", ")}`
    );
  }
}
