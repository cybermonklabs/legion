import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { IN_THE_BACKGROUND } from "./host-records-model";
import { type Json, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";

const REACHED_MS = 60_000;
const COMES_MS = 60_000;
/** A turn that waits for the background agent never starts here, because the row holds that agent for as long as it looks. */
const AT_ONCE_MS = 10_000;
const QUIET_MS = 4_000;
/** A card that waits at a turn's end goes to the model with the prompt that quotes it, in one request. */
const CARD_AND_QUOTE = 2;
const PLACES = ["in-the-last-answer", "in-the-last-answer", "after-the-turn"] as const;

async function soon(read: () => boolean, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(20)) if (read()) return true;
  return read();
}

async function orRefuse(what: string, read: () => boolean): Promise<void> {
  if (!(await soon(read, REACHED_MS))) throw new Refusal(what);
}

/**
 * The agent starts another agent in the background, and its own turn ends while that one still works. A message that came as a card
 * during the turn's last answer, or that comes after the turn, starts a turn at once and does not wait for the background agent.
 */
async function besideIt(scenarios: Scenarios, host: Host, dir: string, place: (typeof PLACES)[number]): Promise<Json> {
  const { model, relay } = scenarios;
  const busy = tag(`starts-an-agent-${place}`);
  const words = tag(`beside-it-${place}`);
  const mark = randomUUID();
  const task = `${IN_THE_BACKGROUND}${mark}`;
  const since = model.toldByThePlugin.length;
  const asked = model.requests.length;
  const isOfTheOther = ({ input }: Json): boolean => {
    const said = JSON.stringify(input.messages);
    return said.includes(task) && !said.includes(busy);
  };
  const reading = (): Json[] =>
    model.requests
      .slice(asked)
      .filter(
        (each) =>
          (each.input.tools ?? []).length > 0 &&
          !isOfTheOther(each) &&
          JSON.stringify(each.input.messages).includes(words)
      );
  model.hold(task);
  model.holdAfterWork(busy);
  try {
    await host.prompt(`${busy} HOST-RECORDS-AGENT:${mark}`);
    await orRefuse("No background agent asked the model", () =>
      model.requests.slice(asked).some(isOfTheOther)
    );
    await orRefuse("The turn went on only after its background agent", () => model.hasWorked(busy));
    const send = async (): Promise<void> => {
      await relay.publish(host.id, words);
      await relay.delivery(host.id, words);
    };
    if (place === "in-the-last-answer") {
      await send();
      await orRefuse("The message was not written as a card in the turn", () =>
        model.toldByThePlugin
          .slice(since)
          .some(({ kind, door, text }) => kind === "line" && door === "note" && String(text).includes(words))
      );
    }
    const wasReadBefore = reading().length > 0;
    model.release(busy);
    if (place === "after-the-turn") {
      await Bun.sleep(QUIET_MS);
      await send();
    }
    const from = Date.now();
    const isThere = await soon(() => reading().length > 0, COMES_MS);
    const cameAfterMs = isThere ? Number(reading()[0]!.at) - from : null;
    await Bun.sleep(QUIET_MS);
    const other = model.requests.slice(asked).find(isOfTheOther)!;
    const isTheOtherStillAtWork = other.abortedAt === undefined && model.held.has(task);
    model.release(task);
    await Bun.sleep(QUIET_MS * 2);
    const linesWith = (isIt: (door: unknown) => boolean): number =>
      model.toldByThePlugin
        .slice(since)
        .filter(({ kind, door, text }) => kind === "line" && isIt(door) && String(text).includes(words)).length;
    const timesIn = (request: Json | undefined): number =>
      request === undefined ? 0 : JSON.stringify(request.input.messages).split(words).length - 1;
    return {
      place,
      wasReadBefore,
      cameAfterMs,
      isTheOtherStillAtWork,
      timesAtFirst: timesIn(reading()[0]),
      timesAtTheEnd: timesIn(reading().at(-1)),
      requests: reading().length,
      isDone: relay.answered(host.id, words) !== undefined,
      cards: linesWith((door) => door === "note"),
      quotes: linesWith((door) => door !== "note"),
    };
  } finally {
    model.release(busy);
    model.release(task);
    await Bun.sleep(QUIET_MS);
  }
}

export async function claudeBesideABackgroundAgent(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "This row drives a terminal");
  const host = scenarios.host(dir, true);
  addSecondPlugin(host, scenarios.model.url);
  const seen: Json[] = [];
  const refused: string[] = [];
  try {
    await host.start();
    await orRefuse("The second plugin does not run", () => scenarios.model.isPluginReady());
    for (const place of PLACES)
      try {
        seen.push(await besideIt(scenarios, host, dir, place));
      } catch (error) {
        refused.push(`${place}: ${error instanceof Error ? error.message : String(error)}`);
      }
    await host.capture("final");
  } finally {
    record(join(dir, "beside-a-background-agent.jsonl"), { at: Date.now(), seen, refused });
    await host.kill();
  }
  const told = JSON.stringify(seen);
  const isTested = ({ wasReadBefore, isTheOtherStillAtWork }: Json): boolean =>
    wasReadBefore === false && isTheOtherStillAtWork === true;
  const tested = seen.filter(isTested);
  assert(
    tested.every(({ cameAfterMs }) => cameAfterMs !== null && cameAfterMs < AT_ONCE_MS),
    `A message waited for a background agent: ${told}`
  );
  assert(
    tested.every(
      ({ place, timesAtFirst, timesAtTheEnd, cards, quotes }) =>
        cards <= 1 && quotes <= 1 && timesAtFirst === timesAtTheEnd && timesAtFirst <= (place === "in-the-last-answer" ? CARD_AND_QUOTE : 1)
    ),
    `The agent read a message beside a background agent more than once: ${told}`
  );
  assert(
    tested.every(({ isDone }) => isDone === true),
    `A message that the agent read does not count as done: ${told}`
  );
  if (refused.length > 0) throw new Refusal(refused.join("; "));
  if (tested.length < PLACES.length)
    throw new Refusal(`The background agent did not work through the turn's end: ${told}`);
}
