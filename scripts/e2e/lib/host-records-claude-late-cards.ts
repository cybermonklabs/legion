import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import {
  heldNotes,
  type Json,
  matching,
  Refusal,
  record,
  rowText,
  sideBySide,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

/** A session that nobody writes to brings a message well within this time, or not by itself. */
const COMES_MS = 10_000;
const QUIET_MS = 1_000;
const ROUNDS = 30;
/** The first message wakes the agent. The others come while its turn starts, runs or ends. */
const PAUSES_MS = [0, 15, 30, 45, 60, 80, 100, 125, 150, 200] as const;
const LAST_FROM = ["agent", "person"] as const;

type LastFrom = (typeof LAST_FROM)[number];

const reads = ({ input }: Json, words: string): boolean =>
  (input.tools ?? []).length > 0 && JSON.stringify(input.messages).includes(words);

async function lateCards(scenarios: Scenarios, dir: string, lastFrom: LastFrom): Promise<void> {
  const { model, relay } = scenarios;
  const own = join(dir, `last-of-${lastFrom === "agent" ? "an-agent" : "a-person"}`);
  const host: Host = scenarios.host(own, true);
  await host.start();
  await host.prompt(tag("first"));
  await until("the first turn", () => (model.requests.length > 0 ? true : undefined));
  const isRead = (words: string): boolean => model.requests.some((each) => reads(each, words));
  const stuck: string[] = [];
  let came = 0;
  let cameLate = 0;
  let stuckRounds = 0;
  for (let round = 0; round < ROUNDS; round += 1) {
    await Bun.sleep(QUIET_MS);
    const from = model.toldByThePlugin.length;
    const pauses = [PAUSES_MS[round % 10]!, PAUSES_MS[(round * 3 + Math.floor(round / 10)) % 10]!];
    const words = ["one", "two", "three"].map((each) => tag(`late-${round}-${each}`));
    const sending: Promise<unknown>[] = [relay.publish(host.id, words[0]!)];
    await Bun.sleep(pauses[0]!);
    sending.push(relay.publish(host.id, words[1]!));
    await Bun.sleep(pauses[1]!);
    sending.push(
      lastFrom === "agent"
        ? relay.publish(host.id, words[2]!)
        : relay.person(host.id, words[2]!, "steer")
    );
    await Promise.all(sending);
    const deliveredAt: number[] = [];
    for (const each of words) deliveredAt.push((await relay.delivery(host.id, each)).at as number);
    const sentAt = Date.now();
    while (!words.every(isRead) && Date.now() - sentAt < COMES_MS) await Bun.sleep(20);
    const missing = words.filter((each) => !isRead(each));
    came += words.length - missing.length;
    const transcript = await host.stored("transcript");
    const seen: Json = {
      round,
      pauses,
      sentAt,
      deliveredAt,
      requestedAt: words.map((each) => model.requests.find((one) => reads(one, each))?.at ?? null),
      missing,
      held: heldNotes(transcript).filter((each) => missing.some((one) => each.includes(one))).length,
      rows: missing.map((each) =>
        matching(transcript, host.id, each).map((row) => `${row.type} ${rowText(row).slice(0, 40)}`)
      ),
      told: model.toldByThePlugin
        .slice(from)
        .filter(({ kind }) => String(kind).startsWith("mod-"))
        .sort((a, b) => a.order - b.order),
    };
    if (missing.length > 0) {
      stuck.push(...missing);
      stuckRounds += 1;
      const prompt = tag(`late-${round}-prompt`);
      const typed = model.requests.length;
      await host.prompt(prompt);
      await until("the turn of the next prompt", () =>
        model.requests.slice(typed).some((each) => reads(each, prompt)) ? true : undefined
      );
      await Bun.sleep(QUIET_MS);
      seen.cameWithTheNextPrompt = missing.filter(isRead).length;
      cameLate += missing.filter(isRead).length;
    }
    record(join(own, "rounds.jsonl"), seen);
  }
  record(join(own, "end.json"), { rounds: ROUNDS, stuckRounds, came, stuck: stuck.length });
  if (came + cameLate === 0) throw new Refusal("No message reached the agent, so the row drove no agent");
  assert.deepEqual(
    stuck,
    [],
    `In ${stuckRounds} of ${ROUNDS} rounds a message of ${lastFrom === "agent" ? "an agent" : "an agent or a person"} waited ${COMES_MS} ms in an idle session, and nothing woke the agent`
  );
}

export async function claudeLateCards(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "This row drives a terminal");
  await sideBySide(
    LAST_FROM.map((lastFrom) => () => lateCards(scenarios, dir, lastFrom)),
    1
  );
}
