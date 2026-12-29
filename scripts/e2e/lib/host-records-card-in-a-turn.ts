import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { follow, restart, tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record, rowText } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const IN_THE_TURN_MS = 5_000;

/**
 * Another session's message and a topic post come while the base release's agent is in a turn, and are handled.
 * From 2.1.326 on Claude Code stores each as a note of the plugin, a row of a type of its own. After the upgrade neither shows again.
 */
export async function cardsInATurn(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay, rig } = scenarios;
  const topic = `notifications.team.host-records-in-a-turn-${randomUUID()}`;
  await follow(scenarios, host, topic);
  const busy = await startBusyTurn(scenarios, host);
  const cards: { words: string; event: Json; topic?: string; delivery: Json }[] = [];
  for (const place of [undefined, topic]) {
    const words = tag(place === undefined ? "session-in-a-turn" : "topic-in-a-turn");
    const id = randomUUID();
    const event = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
    await relay.publish(host.id, words, event, place);
    cards.push({ words, event, topic: place, delivery: await relay.delivery(host.id, words) });
  }
  await Bun.sleep(IN_THE_TURN_MS);
  const during = await host.stored("transcript");
  model.release(busy);
  for (const { words, delivery } of cards) {
    const [row] = await scenarios.shown(host, words);
    await relay.done(delivery);
    record(join(host.dir, "cards-in-a-turn.jsonl"), {
      at: Date.now(),
      words,
      type: row!.type,
      attachment: row!.attachment?.type,
      storedInTheTurn: matching(during, host.id, words).length,
    });
    assert(!rowText(row!).includes("mark:"), "The base release already writes a mark");
    if (row!.attachment?.type !== "plugin_note")
      throw new Refusal(
        `This Claude Code stores the card as a row of type ${row!.type}, so this run proves nothing of a plugin's note`
      );
  }
  await host.capture("base-release");
  await host.kill();

  await host.start(true, rig.plugin);
  const broughtAgain = async (): Promise<void> => {
    for (const { words, event, topic: place, delivery } of cards) {
      await relay.done(await relay.redeliver(delivery));
      const floor = relay.deliveries.length;
      await relay.publish(host.id, words, event, place);
      await relay.done(await relay.delivery(host.id, words, floor));
    }
    const stored = await host.stored("transcript");
    assert.deepEqual(
      cards.map(({ words }) => matching(stored, host.id, words).length),
      [1, 1],
      "A card that the base release showed in a turn came again after the upgrade"
    );
  };
  await broughtAgain();
  await host.capture("upgraded");
  await restart(host);
  await broughtAgain();
}
