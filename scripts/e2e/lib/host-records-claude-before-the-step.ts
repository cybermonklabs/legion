import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import {
  heldNotes,
  type Json,
  Refusal,
  record,
  sideBySide,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";

const COMES_MS = 10_000;
/** The hand-over and the write of a message that has reached the host. */
const TAKEN_MS = 1_500;
const REACHED_MS = 30_000;
const PLACES = ["its-start", "its-first-step"] as const;
const STARTERS = ["a-wake", "another-message", "a-typed-prompt"] as const;
const SENDERS = ["agent", "person"] as const;

const reads = ({ input }: Json, words: string): boolean =>
  (input.tools ?? []).length > 0 && JSON.stringify(input.messages).includes(words);

async function soon(read: () => boolean, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(20)) if (read()) return true;
  return read();
}

/**
 * Another plugin keeps a turn at its start or before its first request, and a message comes meanwhile. The agent gets the
 * message in that turn or in one that the plugin starts, with nothing typed.
 */
async function beforeTheStep(
  scenarios: Scenarios,
  dir: string,
  loads: "first" | "last"
): Promise<void> {
  const { model, relay } = scenarios;
  const own = join(dir, `the-other-plugin-loads-${loads}`);
  const host: Host = scenarios.host(own, true);
  addSecondPlugin(host, model.url, loads);
  await host.start();
  const isRead = (words: string): boolean => model.requests.some((each) => reads(each, words));
  const orRefuse = async (what: string, read: () => boolean): Promise<void> => {
    if (!(await soon(read, REACHED_MS))) throw new Refusal(what);
  };
  await host.prompt(tag("first"));
  await orRefuse("The first turn did not begin", () => model.requests.length > 0);
  await Bun.sleep(TAKEN_MS);
  const stuck: string[] = [];
  let kept = 0;
  for (const place of PLACES)
    for (const startedBy of STARTERS)
      for (const from of SENDERS) {
        const name = `${place}-of-${startedBy}-from-${from}`;
        const words = tag(name);
        const since = model.toldByThePlugin.length;
        const keptNow = (): number =>
          model.toldByThePlugin
            .slice(since)
            .filter((each) => each.kind === "kept-turn" && each.place === place).length;
        const keep = async (): Promise<void> => {
          model.keepsTurns.add(place);
          await orRefuse("The second plugin does not run", () => model.isPluginReady());
        };
        const ahead = tag(`${name}-ahead`);
        if (startedBy === "a-wake") {
          const busy = tag(`${name}-busy`);
          model.hold(busy);
          await host.prompt(busy);
          await orRefuse("The turn before the wake did not begin", () => isRead(busy));
          await relay.publish(host.id, ahead);
          await relay.delivery(host.id, ahead);
          await Bun.sleep(TAKEN_MS);
          await keep();
          model.release(busy);
        } else {
          await keep();
          if (startedBy === "another-message") await relay.publish(host.id, ahead);
          else await host.prompt(ahead);
        }
        await orRefuse(`The turn did not stop at ${place}: ${name}`, () => keptNow() > 0);
        kept += 1;
        const asked = model.requests.length;
        if (from === "agent") await relay.publish(host.id, words);
        else await relay.person(host.id, words, "steer");
        await relay.delivery(host.id, words);
        await Bun.sleep(TAKEN_MS);
        const early = isRead(words);
        const letGoAt = Date.now();
        model.keepsTurns.clear();
        const isCarried = await soon(() => isRead(words), COMES_MS);
        const carrying = model.requests.findIndex((each) => reads(each, words));
        const seen: Json = {
          at: Date.now(),
          name,
          early,
          isCarried,
          cameAfterMs: isCarried ? model.requests[carrying]!.at - letGoAt : null,
          inRequest: isCarried ? carrying - asked + 1 : null,
          requestsMeanwhile: model.requests.length - asked,
          held: heldNotes(await host.stored("transcript")).filter((each) => each.includes(words)).length,
        };
        if (!isCarried) {
          stuck.push(name);
          const prompt = tag(`${name}-prompt`);
          await host.prompt(prompt);
          await until("the turn of the next prompt", () => (isRead(prompt) ? true : undefined));
          await Bun.sleep(TAKEN_MS);
          seen.cameWithTheNextPrompt = isRead(words);
        }
        await Bun.sleep(TAKEN_MS);
        seen.told = model.toldByThePlugin.slice(since);
        record(join(own, "before-the-step.jsonl"), seen);
      }
  record(join(own, "end.json"), { kept, stuck });
  assert.deepEqual(
    stuck,
    [],
    `A message that came before a turn's first request waited ${COMES_MS} ms in an idle session, and nothing woke the agent`
  );
}

export async function claudeCardBeforeTheStep(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "This row drives a terminal");
  await sideBySide(
    (["last", "first"] as const).map((loads) => () => beforeTheStep(scenarios, dir, loads)),
    1
  );
}
