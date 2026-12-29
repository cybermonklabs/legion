import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { restart, tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import {
  DeadlineError,
  type Json,
  matching,
  Refusal,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

/** A person's message waits for the running turn when the base release is killed. After the upgrade it shows once. */
export async function waitingAtTheUpgrade(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay, rig } = scenarios;
  const words = tag("waits-at-the-upgrade");
  const busy = await startBusyTurn(scenarios, host);
  const { id } = await relay.person(host.id, words, "steer");
  const delivery = await relay.delivery(host.id, words);
  const file = join(
    host.root,
    "config",
    host.pluginData,
    "turns",
    `${encodeURIComponent(host.id)}.json`
  );
  const turns = await until<Json>(
    "the base release to keep the message that waits",
    () => {
      const kept: Json = existsSync(file) ? JSON.parse(readFileSync(file, "utf8")) : {};
      return kept.waiting?.some((each: Json) => each.message_id === id) ? kept : undefined;
    },
    30_000
  ).catch((error: unknown) => {
    if (error instanceof DeadlineError)
      throw new Refusal("The base release keeps no message that waits for the running turn");
    throw error;
  });
  assert(
    turns.handled.includes(`${id}#1`),
    "The base release does not count a waiting message as handled, so this run proves nothing"
  );
  assert.equal(matching(await host.stored("transcript"), host.id, words).length, 0);
  await host.capture("base-release");
  await host.kill();
  model.release(busy);

  await host.start(true, rig.plugin);
  const [row] = await scenarios.shown(host, words);
  assert(!rowText(row!).includes("envoy:"), "The person's message came as a card");
  await relay.settled(host.id, words);
  await relay.done(await relay.redeliver(delivery));
  await restart(host);
  await relay.done(await relay.redeliver(delivery));
  await scenarios.shown(host, words);
  await host.capture("upgraded");
}
