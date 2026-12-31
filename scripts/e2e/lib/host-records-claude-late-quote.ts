import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { addSecondPlugin } from "./host-records-second-plugin";

const REACHED_MS = 30_000;
const TAKEN_MS = 1_500;
/** Long enough for a turn that a prompt starts by itself. */
const TURN_MS = 10_000;
/** Whether another plugin keeps the typed prompt, so that it is surely ahead of the quote, or Claude Code orders both by itself. */
const ROUNDS = ["kept", "kept", "by-itself", "by-itself", "by-itself"] as const;

const isOfTheAgent = ({ input }: Json): boolean => (input.tools ?? []).length > 0;
const reads = (request: Json, words: string): boolean =>
  isOfTheAgent(request) && JSON.stringify(request.input.messages).includes(words);
const timesIn = (request: Json, words: string): number =>
  JSON.stringify(request.input.messages).split(words).length - 1;

async function orRefuse(what: string, read: () => boolean): Promise<void> {
  for (const end = Date.now() + REACHED_MS; Date.now() < end; await Bun.sleep(20)) if (read()) return;
  if (!read()) throw new Refusal(what);
}

/**
 * A message comes while the model answers, and a person types beside it. Another plugin keeps the typed prompt, so the plugin's
 * prompt that quotes the message waits behind it. The typed prompt's request has the message. The late prompt then shows
 * nothing and starts no turn.
 */
async function lateQuote(scenarios: Scenarios, host: Host, dir: string, round: number, order: (typeof ROUNDS)[number]): Promise<Json> {
  const { model, relay } = scenarios;
  const [busy, words, typed] = ["busy", "words", "typed"].map((name) => tag(`late-quote-${round}-${name}`));
  const since = model.toldByThePlugin.length;
  const told = (kind: string, text: string): Json[] =>
    model.toldByThePlugin
      .slice(since)
      .filter((each) => each.kind === kind && String(each.text).includes(text));
  const isRead = (what: string): boolean => model.requests.some((each) => reads(each, what));
  try {
    model.hold(busy!);
    model.hold(typed!);
    await host.prompt(busy!);
    await orRefuse("The first turn did not begin", () => isRead(busy!));
    const isKept = order === "kept";
    if (isKept) for (const each of [typed!, words!]) model.keepsPrompts.add(each);
    await orRefuse("The second plugin does not know the hold", () => model.isPluginReady());
    await relay.publish(host.id, words!);
    await relay.delivery(host.id, words!);
    await orRefuse("The message was not written as a card", () =>
      told("line", words!).some(({ door }) => door === "note")
    );
    await host.press("-l", typed!);
    await Bun.sleep(TAKEN_MS);
    await host.press("Enter");
    await Bun.sleep(TAKEN_MS);
    const wasTypedKeptInTheTurn = told("kept", typed!).length > 0;
    model.release(busy!);
    if (isKept) {
      await orRefuse("The second plugin did not check the typed prompt", () => told("kept", typed!).length > 0);
      await Bun.sleep(TAKEN_MS);
      if (isRead(words!)) throw new Refusal("The agent had the message before the typed prompt");
    }
    model.keepsPrompts.delete(typed!);
    await orRefuse("The typed prompt started no turn", () => isRead(typed!));
    const first = model.requests.findIndex((each) => reads(each, typed!));
    const isTypedFirst = !model.requests.slice(0, first).some((each) => reads(each, words!));
    if (!isTypedFirst) return { round, order, isTypedFirst };
    const asked = model.requests.length;
    await Bun.sleep(TAKEN_MS);
    const typedAt = Number(model.requests[first]!.at);
    if (told("line", words!).some(({ at, door }) => door !== "note" && Number(at) < typedAt))
      return { round, order, isTypedFirst: false };
    const wasCarried = model.requests.some((each) => reads(each, typed!) && reads(each, words!));
    const wasQuoteKept = told("kept", words!).length > 0;
    model.keepsPrompts.delete(words!);
    await Bun.sleep(TAKEN_MS);
    model.release(typed!);
    await Bun.sleep(TURN_MS);
    const later = model.requests.slice(asked).filter(isOfTheAgent);
    const last = model.requests.filter(isOfTheAgent).at(-1)!;
    return {
      round,
      order,
      words,
      isTypedFirst,
      inTheTranscript: matching(await host.stored("transcript"), host.id, words!).length,
      wasTypedKeptInTheTurn,
      wasQuoteKept,
      wasCarried,
      turnsOfTheLatePrompt: later.length,
      timesInTheLastRequest: timesIn(last, words!),
      latePrompt: told("prompt", words!).map(({ drop, error }) => ({ drop: drop ?? null, error: error ?? null })),
      latePromptLines: told("line", words!)
        .filter(({ door }) => door !== "note")
        .map(({ door, isRefused }) => ({ door, isRefused })),
      denied: told("denied-line", words!).map(({ door, deny }) => ({ door, deny })),
    };
  } finally {
    for (const each of [typed!, words!]) model.keepsPrompts.delete(each);
    for (const each of [busy!, typed!]) model.release(each);
    await Bun.sleep(TAKEN_MS);
    record(join(dir, "late-quote.jsonl"), {
      at: Date.now(),
      round,
      told: model.toldByThePlugin.slice(since),
    });
  }
}

export async function claudeLateQuote(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "This row drives a terminal");
  const host = scenarios.host(dir, true);
  addSecondPlugin(host, scenarios.model.url, "last");
  const rounds: Json[] = [];
  const refused: string[] = [];
  try {
    await host.start();
    await orRefuse("The second plugin does not run", () => scenarios.model.isPluginReady());
    await Bun.sleep(TAKEN_MS);
    for (const [round, order] of ROUNDS.entries())
      try {
        rounds.push(await lateQuote(scenarios, host, dir, round, order));
      } catch (error) {
        refused.push(error instanceof Error ? error.message : String(error));
      }
    await host.prompt(tag("late-quote-end"));
    await Bun.sleep(TURN_MS);
    const last = scenarios.model.requests.filter(isOfTheAgent).at(-1)!;
    for (const each of rounds)
      if (each.words !== undefined) each.timesAtTheEnd = timesIn(last, each.words);
  } finally {
    record(join(dir, "end.json"), { rounds, refused });
    await host.kill();
  }
  const late = rounds.filter(({ isTypedFirst }) => isTypedFirst === true);
  const carried = late.filter(({ wasCarried }) => wasCarried === true);
  assert(
    carried.every(
      ({ turnsOfTheLatePrompt, timesInTheLastRequest, timesAtTheEnd }) =>
        turnsOfTheLatePrompt <= 1 && timesInTheLastRequest === 1 && timesAtTheEnd === 1
    ),
    `The agent read a message again in the plugin's late prompt: ${JSON.stringify(rounds)}`
  );
  if (refused.length > 0) throw new Refusal(refused.join("; "));
  if (late.some(({ latePrompt }) => latePrompt.length === 0))
    throw new Refusal(`The plugin sent no quote beside the typed prompt: ${JSON.stringify(rounds)}`);
  if (!late.some(({ order }) => order === "kept"))
    throw new Refusal(`No quote was late: ${JSON.stringify(rounds)}`);
  if (carried.length < late.length)
    throw new Refusal(`The typed prompt's request did not have the message: ${JSON.stringify(rounds)}`);
}
