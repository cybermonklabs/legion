import assert from "node:assert/strict";
import { rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { restart, tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { heldNotes, type Json, quotesNotes, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const IN_THE_TURN_MS = 5_000;
const REPEAT_MS = 20_000;

/** Gives the session a hook of the project that keeps each prompt from its request while a file is there, and returns that file. */
export function promptGate(host: Host): string {
  const file = join(host.root, "prompts-wait");
  const command = `while [ -e '${file}' ]; do sleep 0.05; done`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: { UserPromptSubmit: [{ hooks: [{ type: "command", command, timeout: 300 }] }] },
  });
  return file;
}

/** How often a model request holds the words, without the plugin's prompts that quote them. */
export function timesRead(input: Json, words: string): number {
  const parts = (input.messages as Json[]).flatMap(({ content }) =>
    typeof content === "string"
      ? [content]
      : (content as Json[]).map((part) => JSON.stringify(part))
  );
  return parts
    .filter((part) => !quotesNotes(part))
    .reduce((times, part) => times + part.split(words).length - 1, 0);
}

/** Another session's message comes during a turn, and the host is killed while Claude Code still keeps it back for the next request. */
export async function heldCard(scenarios: Scenarios, dir: string): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(dir, true);
  const gate = promptGate(host);
  await host.start();
  const busy = await startBusyTurn(scenarios, host);
  const words = tag("kept-back-at-the-kill");
  await relay.publish(host.id, words);
  const delivery = await relay.delivery(host.id, words);
  await Bun.sleep(IN_THE_TURN_MS);
  writeFileSync(gate, "");
  model.release(busy);
  const isHeld = async (): Promise<boolean> =>
    heldNotes(await host.stored("transcript")).some((text) => text.includes(words));
  await until("the card's line that Claude Code keeps back", async () =>
    (await isHeld()) ? true : undefined
  );
  relay.assertHeld(delivery);
  await host.capture("kept-back");
  await host.kill();
  assert(await isHeld(), "The card had left its held line before the kill");
  rmSync(gate);

  const floor = relay.deliveries.length;
  const from = model.requests.length;
  await host.start(true, rig.plugin, false);
  await relay.delivery(host.id, words, floor);
  await Bun.sleep(REPEAT_MS);
  const prompt = tag("the-person-goes-on");
  await host.prompt(prompt);
  const { input } = await until("the model request with the person's prompt", () =>
    model.requests.slice(from).find((each) => JSON.stringify(each.input.messages).includes(prompt))
  );
  const times = timesRead(input, words);
  record(join(host.dir, "held-card.jsonl"), {
    at: Date.now(),
    times,
    requestsBeforeThePrompt: model.requests
      .slice(from)
      .filter((each) => !JSON.stringify(each.input.messages).includes(prompt))
      .map((each) => ({ at: each.at, times: timesRead(each.input, words) })),
  });
  await host.capture("resumed");
  assert.equal(times, 1, `After the kill the agent read the card ${times} times`);
  await relay.settled(host.id, words, floor);
  await scenarios.shown(host, words);

  await restart(host);
  await relay.done(await relay.redeliver(delivery));
  await scenarios.shown(host, words);
}
