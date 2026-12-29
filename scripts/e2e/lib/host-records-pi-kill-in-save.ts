import assert from "node:assert/strict";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { record, rowText, until } from "./host-records-runtime";

const TRIES = 6;
const QUIET_MS = 15_000;
const REPEAT = /may be a repeat/i;

/** The save that is under way at the kill: that of the message's own line, or that of its record. */
type Save = "line" | "record";

/** Returns whether the kill came while exactly that save was under way. */
async function killedInTheSave(
  scenarios: PiScenarios,
  host: PiHost,
  dir: string,
  from: "session" | "person",
  save: Save
): Promise<boolean> {
  const { relay, door } = scenarios;
  const words = piTag(`killed-in-the-save-of-the-${save}-${from}`);
  const hold = await host.holdSave(
    save === "line" ? [words] : ["envoy-host-record", '"kind":"completion"']
  );
  const delivery = await scenarios.send(host, words, from === "person");
  await until(
    `PostgreSQL to hold the save of the ${save}`,
    async () => ((await hold.isHeld()) ? true : undefined),
    60_000
  );
  await until("the agent to read the message", () =>
    door.requests(words).length > 0 ? true : undefined
  );
  relay.assertHeld(delivery);
  const savedAtKill = (await scenarios.rows(host, words)).length;
  await host.kill();
  await hold.release();
  relay.assertHeld(delivery);
  const kept = (await scenarios.rows(host, words)).length;
  const floor = relay.deliveries.length;
  await host.start(true);
  await until(
    "the message to end after the restart",
    () => relay.answered(host.id, words, floor),
    180_000
  );
  await Bun.sleep(QUIET_MS);
  const rows = await scenarios.rows(host, words);
  const says = rows.map((row) => REPEAT.test(rowText(row)));
  record(join(dir, "killed-in-the-save.jsonl"), { words, from, save, savedAtKill, kept, says });
  assert.equal(rows.length, 1, `The conversation has the message ${rows.length} times`);
  assert.deepEqual(
    says,
    [kept === 0],
    kept === 0
      ? "A message that the agent had read came again without a word that it may be a repeat"
      : "A message whose line was saved showed again"
  );
  await scenarios.again(host, delivery, words);
  return savedAtKill === (save === "line" ? 0 : 1);
}

/** The program is killed while PostgreSQL holds the save of a message's line, and of its record. */
export async function killInTheSave(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir, { storage: "sql" });
  await host.start();
  for (const from of ["session", "person"] as const)
    for (const save of ["line", "record"] as const) {
      let isBetween = false;
      for (let count = 1; count <= TRIES && !isBetween; count += 1)
        isBetween = await killedInTheSave(scenarios, host, dir, from, save);
      assert(isBetween, `None of ${TRIES} kills came in the save of the ${save} (${from})`);
    }
}
