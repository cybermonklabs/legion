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
/** A card comes within 0.1 s. Claude Code goes on without a plugin that keeps a turn's start for 3 s. */
const LINE_MS = 700;
const KEPT_MS = 900;
const TAKEN_MS = 1_500;
/** Longer than the plugin waits before it takes a request that it was not told of as sent. */
const STEP_WAITS_MS = 500;
const REACHED_MS = 30_000;
const PLACES = ["its-start", "its-first-step", "no-answer-yet", "its-answer"] as const;
const STARTERS = ["a-wake", "another-message", "a-typed-prompt"] as const;
const SENDERS = ["agent", "person", "two-agents"] as const;

type Loads = "first" | "last";

/** Asks at each turn's end what Claude Code gives below each line. It delays the end, so a verdict is taken without it. */
const LOOKS = process.env.HOST_RECORDS_LOOKS_AT_TURN_ENDS === "1";

interface Case {
  readonly place: (typeof PLACES)[number];
  readonly startedBy: (typeof STARTERS)[number];
  readonly from: (typeof SENDERS)[number];
}

const CASES: readonly Case[] = PLACES.flatMap((place) =>
  STARTERS.flatMap((startedBy) => SENDERS.map((from) => ({ place, startedBy, from })))
);

const reads = ({ input }: Json, words: string): boolean =>
  (input.tools ?? []).length > 0 && JSON.stringify(input.messages).includes(words);

async function soon(read: () => boolean, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(20)) if (read()) return true;
  return read();
}

async function orRefuse(what: string, read: () => boolean): Promise<void> {
  if (!(await soon(read, REACHED_MS))) throw new Refusal(what);
}

interface Outcome {
  readonly stuck?: string;
  /** Whether the message stood as a card before the turn was let go. */
  readonly wasCardInTime: boolean;
}

/** Brings one message while a turn is kept at `place`, and tells whether the agent got it with nothing typed. */
async function broughtAt(
  { model, relay }: Scenarios,
  host: Host,
  dir: string,
  { place, startedBy, from }: Case
): Promise<Outcome> {
  const name = `${place}-of-${startedBy}-from-${from}`;
  const [words, ahead, busy] = [tag(name), tag(`${name}-ahead`), tag(`${name}-busy`)];
  const all = from === "two-agents" ? [words, tag(`${name}-second`)] : [words];
  const since = model.toldByThePlugin.length;
  const told = (kind: string, holds: (row: Json) => boolean = () => true): boolean =>
    model.toldByThePlugin.slice(since).some((row) => row.kind === kind && holds(row));
  const isRead = (what: string): boolean => model.requests.some((each) => reads(each, what));
  const ofTheAgent = (from: number): Json[] =>
    model.requests.slice(from).filter(({ input }) => (input.tools ?? []).length > 0);
  const isAnswer = place === "its-answer" || place === "no-answer-yet";
  const keep = async (): Promise<void> => {
    if (place === "no-answer-yet") return model.holdSilently(ahead);
    if (isAnswer) return model.hold(ahead);
    model.keepsTurns.add(place);
    await orRefuse(`The second plugin does not know the hold: ${name}`, () => model.isPluginReady());
  };
  const letGo = (): void => {
    model.keepsTurns.clear();
    model.release(ahead);
  };
  const isKept = (): boolean =>
    isAnswer ? isRead(ahead) : told("kept-turn", (row) => row.place === place);
  const seen: Json = { name };
  try {
    if (startedBy === "a-wake") {
      model.hold(busy);
      await host.prompt(busy);
      await orRefuse(`The turn before the wake did not begin: ${name}`, () => isRead(busy));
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
    if (!(await soon(isKept, REACHED_MS))) {
      if (startedBy !== "a-typed-prompt" && !isRead(ahead)) return { stuck: `${name}: the message ahead of it`, wasCardInTime: false };
      throw new Refusal(`The turn did not stop at its place: ${name}`);
    }
    await Bun.sleep(STEP_WAITS_MS);
    const asked = model.requests.length;
    for (const each of all) {
      if (from === "person") await relay.person(host.id, each, "steer");
      else await relay.publish(host.id, each);
      await relay.delivery(host.id, each);
    }
    const areCards = (): boolean =>
      all.every((each) => told("line", ({ door, text }) => door === "note" && String(text).includes(each)));
    const wasCardInTime = await soon(areCards, LINE_MS);
    seen.wasCardInTime = wasCardInTime;
    await Bun.sleep(KEPT_MS);
    if (ofTheAgent(asked).length > 0) throw new Refusal(`The hold ended by itself: ${name}`);
    const letGoAt = Date.now();
    letGo();
    if (!isAnswer)
      await orRefuse(`The second plugin did not let the turn go: ${name}`, () => told("let-turn-go"));
    const isCarried = await soon(() => all.every(isRead), COMES_MS);
    const later = ofTheAgent(asked);
    if (!isAnswer && later[0] !== undefined && !reads(later[0], ahead))
      throw new Refusal(`Another turn was kept than the one that the row started: ${name}`);
    const carriers = all.map((what) => later.findIndex((each) => reads(each, what)));
    const carrying = Math.max(...carriers);
    Object.assign(seen, {
      isCarried,
      cameAfterMs: isCarried ? later[carrying]!.at - letGoAt : null,
      inRequest: isCarried ? carrying + 1 : null,
      requests: later.length,
      carriers,
      held: heldNotes(await host.stored("transcript")).filter((each) => each.includes(words)).length,
    });
    if (isCarried && wasCardInTime && new Set(carriers).size > 1)
      return { stuck: `${name}: the two cards did not come together`, wasCardInTime };
    if (isCarried) return { wasCardInTime };
    const prompt = tag(`${name}-prompt`);
    await host.prompt(prompt);
    await until("the turn of the next prompt", () => (isRead(prompt) ? true : undefined));
    await Bun.sleep(TAKEN_MS);
    seen.cameWithTheNextPrompt = all.map(isRead);
    return { stuck: name, wasCardInTime };
  } finally {
    letGo();
    model.release(busy);
    await Bun.sleep(TAKEN_MS);
    record(join(dir, "before-the-step.jsonl"), {
      at: Date.now(),
      ...seen,
      told: model.toldByThePlugin.slice(since),
    });
  }
}

/**
 * A message comes while another plugin keeps a turn before its first request, or while the model keeps its answer. The
 * agent gets the message in that turn or in one that the plugin starts, with nothing typed.
 */
async function beforeTheStep(scenarios: Scenarios, dir: string, loads: Loads): Promise<void> {
  const { model } = scenarios;
  const own = join(dir, `the-other-plugin-loads-${loads}`);
  const host: Host = scenarios.host(own, true);
  const stuck: string[] = [];
  const refused: string[] = [];
  const placesWithACard = new Set<string>();
  try {
    addSecondPlugin(host, model.url, loads);
    model.looksAtTurnEnds = LOOKS;
    await host.start();
    await orRefuse("The second plugin does not run", () => model.isPluginReady());
    await Bun.sleep(TAKEN_MS);
    for (const each of CASES)
      try {
        const outcome = await broughtAt(scenarios, host, own, each);
        if (outcome.stuck !== undefined) stuck.push(outcome.stuck);
        if (outcome.wasCardInTime) placesWithACard.add(each.place);
      } catch (error) {
        refused.push(error instanceof Error ? error.message : String(error));
      }
    for (const place of PLACES)
      if (!placesWithACard.has(place)) refused.push(`No card stood while the turn was kept at ${place}`);
  } finally {
    model.looksAtTurnEnds = false;
    record(join(own, "end.json"), { cases: CASES.length, stuck, refused });
    await host.kill();
  }
  assert.deepEqual(
    stuck,
    [],
    `A message that came before a turn's first answer waited ${COMES_MS} ms in an idle session, and nothing woke the agent`
  );
  if (refused.length > 0) throw new Refusal(refused.join("; "));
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
