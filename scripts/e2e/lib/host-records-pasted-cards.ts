import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { restart, tag } from "./host-records-claude-handled";
import { takesPromptsInATurn } from "./host-records-claude-version";
import type { Host } from "./host-records-host";
import { type Json, jsonl, Refusal, record, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";
import { firstHalf } from "./host-records-upgrade-boundary";

const IN_THE_TURN_MS = 5_000;
const IDLE_MS = 3_000;

interface Card {
  readonly words: string;
  /** The parts of the message's envelope that each copy of it shares. */
  readonly event: Json;
  /** The card as the base release shows it. */
  readonly text: string;
}

async function cardOf(scenarios: Scenarios, reader: Host, name: string): Promise<Card> {
  const { relay } = scenarios;
  const words = tag(name);
  const id = randomUUID();
  const event = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
  await relay.publish(reader.id, words, event);
  const delivery = await relay.delivery(reader.id, words);
  const [row] = await scenarios.shown(reader, words);
  await relay.done(delivery);
  const shown = rowText(row!).trim();
  const card = shown.indexOf("envoy:\n");
  assert(card >= 0, `The base release showed no card: ${shown.slice(0, 80)}`);
  return { words, event, text: shown.slice(card) };
}

async function idleTerminal(host: Host): Promise<void> {
  await until(
    "Claude Code to be idle",
    async () => {
      const last = jsonl(await host.stored("transcript")).findLast((row) =>
        ["user", "assistant", "system"].includes(row.type)
      );
      const isOver = last?.subtype === "turn_duration";
      return isOver && Date.now() - Date.parse(last.timestamp) > IDLE_MS ? true : undefined;
    },
    120_000
  );
}

/**
 * A person posts the text of a card before the upgrade, and the card's own message comes after it.
 * One post came during a running turn, and the base release's file names its row; the other came to the idle terminal, and the file no longer does.
 */
export async function pastedCards(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay, rig } = scenarios;
  const reader = scenarios.host(join(host.dir, "reader"), true);
  await reader.start(false, rig.basePlugin);
  const listed = await cardOf(scenarios, reader, "pasted-in-a-running-turn");
  const unlisted = await cardOf(scenarios, reader, "pasted-in-the-idle-terminal");
  await reader.capture("cards");

  const post = async ({ text, words }: Card): Promise<{ id: string; delivery: Json }> => {
    const { id } = await relay.person(host.id, text);
    return { id, delivery: await relay.delivery(host.id, words) };
  };
  const busy = await startBusyTurn(scenarios, host);
  const first = await post(listed);
  await Bun.sleep(IN_THE_TURN_MS);
  model.release(busy);
  await relay.done(first.delivery);
  const [inTurn] = await scenarios.shown(host, listed.words);
  await idleTerminal(host);
  const second = await post(unlisted);
  await relay.done(second.delivery);
  const [idle] = await scenarios.shown(host, unlisted.words);
  await host.capture("base-release");
  await host.kill();

  const file = join(
    host.root,
    "config",
    host.pluginData,
    "turns",
    `${encodeURIComponent(host.id)}.json`
  );
  if (!existsSync(file)) throw new Refusal(`The base release wrote no ${file}`);
  const turns = JSON.parse(readFileSync(file, "utf8")) as Json;
  const names = (id: string): boolean => turns.rows.some((row: Json) => row.message_id === id);
  const saysPerson = (row: Json): boolean =>
    [row, row.attachment].some((holder) => holder?.origin?.asUser === true);
  record(join(host.dir, "pasted-cards.jsonl"), {
    at: Date.now(),
    listed: { id: first.id, named: names(first.id), saysPerson: saysPerson(inTurn!) },
    unlisted: { id: second.id, named: names(second.id), saysPerson: saysPerson(idle!) },
  });
  assert(names(first.id), "The base release's file does not name the row of the first post");
  assert(
    takesPromptsInATurn(rig.claudeVersion) || !saysPerson(inTurn!),
    "The row of the first post says itself that a person wrote it"
  );
  assert(saysPerson(idle!), "The row of the second post does not say that a person wrote it");
  const read = await Promise.all(
    [listed, unlisted].map(async ({ words }) => ({
      words,
      delivery: await relay.delivery(reader.id, words),
    }))
  );
  const posted = [
    { words: listed.words, delivery: first.delivery },
    { words: unlisted.words, delivery: second.delivery },
  ];
  if (await firstHalf(scenarios, host, posted, [{ host: reader, messages: read }])) return;
  turns.rows = turns.rows.filter((row: Json) => row.message_id !== second.id);
  writeFileSync(file, `${JSON.stringify(turns)}\n`, { mode: 0o600 });

  await host.start(true, rig.plugin);
  const cards = [listed, unlisted];
  for (const { words, event } of cards) {
    const floor = relay.deliveries.length;
    await relay.publish(host.id, words, event);
    const delivery = await relay.delivery(host.id, words, floor);
    await scenarios.shown(host, words, 2);
    await relay.done(delivery);
  }
  await host.capture("upgraded");
  await restart(host);
  for (const { words, event } of cards) {
    const floor = relay.deliveries.length;
    await relay.publish(host.id, words, event);
    await relay.done(await relay.delivery(host.id, words, floor));
    await scenarios.shown(host, words, 2);
  }
}
