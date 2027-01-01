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
  /** The two cards of one turn's end came in two turns. */
  readonly apart?: string;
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
    if (place !== "its-start") await Bun.sleep(STEP_WAITS_MS);
    const asked = model.requests.length;
    for (const each of all) {
      if (from === "person") await relay.person(host.id, each, "steer");
      else await relay.publish(host.id, each);
      await relay.delivery(host.id, each);
    }
    const areCards = (): boolean =>
      all.every((each) => told("line", ({ door, text }) => door === "note" && String(text).includes(each)));
    const wasCardInTime = from !== "person" && (await soon(areCards, LINE_MS));
    seen.wasCardInTime = wasCardInTime;
    await Bun.sleep(KEPT_MS);
    const endedByItself = ofTheAgent(asked).length > 0;
    const letGoAt = Date.now();
    letGo();
    const wasLetGo = isAnswer || (await soon(() => told("let-turn-go"), REACHED_MS));
    const isCarried = await soon(() => all.every(isRead), COMES_MS);
    const later = ofTheAgent(asked);
    const wasAnotherTurn = !isAnswer && later[0] !== undefined && !reads(later[0], ahead);
    const carriers = all.map((what) => later.findIndex((each) => reads(each, what)));
    const carrying = Math.max(...carriers);
    Object.assign(seen, {
      isCarried,
      endedByItself,
      wasLetGo,
      wasAnotherTurn,
      cameAfterMs: isCarried ? later[carrying]!.at - letGoAt : null,
      inRequest: isCarried ? carrying + 1 : null,
      requests: later.length,
      carriers,
      held: heldNotes(await host.stored("transcript")).filter((each) => each.includes(words)).length,
    });
    if (!isCarried) {
      const prompt = tag(`${name}-prompt`);
      await host.prompt(prompt).catch(() => undefined);
      await soon(() => isRead(prompt), REACHED_MS);
      await Bun.sleep(TAKEN_MS);
      seen.cameWithTheNextPrompt = all.map(isRead);
      return { stuck: name, wasCardInTime };
    }
    if (endedByItself) throw new Refusal(`The hold ended by itself: ${name}`);
    if (!wasLetGo) throw new Refusal(`The second plugin did not let the turn go: ${name}`);
    if (wasAnotherTurn) throw new Refusal(`Another turn was kept than the one that the row started: ${name}`);
    if (wasCardInTime && new Set(carriers).size > 1) return { apart: name, wasCardInTime };
    return { wasCardInTime };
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
  const apart: string[] = [];
  const refused: string[] = [];
  const withoutACard: string[] = [];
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
        if (outcome.apart !== undefined) apart.push(outcome.apart);
        if (each.from === "person" || outcome.wasCardInTime) continue;
        const what = `${each.place}-of-${each.startedBy}-from-${each.from}`;
        if (each.place === "its-start" && loads === "first") withoutACard.push(what);
        else refused.push(`The card did not stand in time: ${what}`);
      } catch (error) {
        refused.push(error instanceof Error ? error.message : String(error));
      }
  } finally {
    model.looksAtTurnEnds = false;
    record(join(own, "end.json"), { cases: CASES.length, stuck, apart, refused, withoutACard });
    await host.kill();
  }
  assert.deepEqual(
    stuck,
    [],
    `A message that came before a turn's first answer waited ${COMES_MS} ms in an idle session, and nothing woke the agent`
  );
  assert.deepEqual(apart, [], "Two cards that waited at one turn's end came in two turns");
  if (LOOKS) refused.push("The look delays the turn's end, so this run gives no verdict");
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
