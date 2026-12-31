import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PiHttpGate } from "./host-records-pi-doors";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, Refusal, record, sideBySide } from "./host-records-runtime";

const CLAIMED_MS = 30_000;
const ROUTED_MS = 20_000;
const SHOWS_MS = 60_000;
const QUIET_MS = 5_000;
const HELD_BEFORE = [undefined, "another role"] as const;

const roleName = (): string => `host-records-${randomUUID().slice(0, 8)}`;

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(100))
    if (await read()) return true;
  return read();
}

async function posted(scenarios: PiScenarios, host: PiHost, topic: string, name: string): Promise<string> {
  const words = piTag(name);
  await scenarios.relay.publish(host.id, words, {}, topic.replace(/\.>$/, ".host-records"));
  return words;
}

interface Fate {
  readonly rows: number;
  /** Whether Envoy was told that the message is dealt with. */
  readonly isDone: boolean;
}

async function fateOf(scenarios: PiScenarios, host: PiHost, words: string): Promise<Fate> {
  const { relay } = scenarios;
  const isDone = (): boolean =>
    relay.deliveries
      .filter(({ data }) => data.includes(words))
      .some((frame) => relay.answers(frame).some(({ data }) => data === "done"));
  await soon(isDone, SHOWS_MS);
  await Bun.sleep(QUIET_MS);
  return { rows: (await scenarios.rows(host, words)).length, isDone: isDone() };
}

/** Judges a message only once Envoy was told of it, since one that is still to come is neither lost nor shown. */
function judgeShownOnce(fate: Fate, what: string, seen: Json): void {
  if (fate.rows === 0 && !fate.isDone)
    throw new Refusal(`Envoy still keeps the post, so nothing tells its fate: ${JSON.stringify(seen)}`);
  assert.equal(fate.rows, 1, `${what}: ${JSON.stringify(seen)}`);
}

const asksOf = (gate: PiHttpGate, from: number): Json[] =>
  gate.calls.slice(from).filter(({ path }) => String(path).startsWith("/v1/roles/set"));

async function holdsWithItsTopic(
  scenarios: PiScenarios,
  host: PiHost,
  role: string,
  topic: string
): Promise<boolean> {
  return (
    (await scenarios.holder(role)) === host.id && (await scenarios.topics(host.id)).includes(topic)
  );
}

/**
 * The process dies while a save is held that the claim of a role needs, or right after that save. If the listener already
 * sends the role's posts to the session, a post of that time shows once at the next start. A build that asks only after its
 * save has asked for nothing at the first cut, and its next start asks after the second one.
 */
async function killedAtTheSave(
  scenarios: PiScenarios,
  dir: string,
  at: "append" | "after-append"
): Promise<void> {
  const own = join(dir, at === "append" ? "before-the-save" : "after-the-save");
  const role = roleName();
  const topic = teamTopic("role");
  const gate = new PiHttpGate(scenarios.rig.listener, join(own, "listener-gate.jsonl"));
  const host = scenarios.pi(own, {
    listener: gate.url,
    environment: { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [topic] }) },
  });
  await host.start();
  const events = async (): Promise<Json[]> => jsonl(await host.file("events"));
  const from = { calls: gate.calls.length, events: (await events()).length };
  await host.control(at);
  const asking = scenarios.tool(host, "envoy_role_set", { role });
  asking.catch(() => undefined);
  const isSaving = await soon(
    async () => (await events()).slice(from.events).some(({ operation }) => operation === at),
    CLAIMED_MS
  );
  const isRouted = await soon(() => holdsWithItsTopic(scenarios, host, role, topic), ROUTED_MS);
  const asked = asksOf(gate, from.calls).length;
  const words = isRouted ? await posted(scenarios, host, topic, "owed-role") : undefined;
  if (words !== undefined) await scenarios.relay.delivery(host.id, words);
  await scenarios.restart(host);
  const isHeld = await soon(() => holdsWithItsTopic(scenarios, host, role, topic), SHOWS_MS);
  const later = isHeld ? await posted(scenarios, host, topic, "after-the-start") : undefined;
  const seen: Json = {
    at: Date.now(),
    cut: at,
    isSaving,
    asked,
    isRouted,
    owed: words === undefined ? null : await fateOf(scenarios, host, words),
    isHeld,
    later: later === undefined ? null : await fateOf(scenarios, host, later),
  };
  record(join(own, "role-claim-cut.jsonl"), seen);
  if (!isSaving) throw new Refusal(`No save stood at the hold: ${JSON.stringify(seen)}`);
  if (asked > 0 && !isRouted)
    throw new Refusal(`The role was asked for and its posts did not come: ${JSON.stringify(seen)}`);
  if (seen.owed !== null)
    judgeShownOnce(
      seen.owed,
      "A post on the role's topic, stored after the listener gave the role to the session, did not show once after a kill",
      seen
    );
  if (at === "append" && asked === 0) return;
  assert(isHeld, `The session does not hold the role again after the kill: ${JSON.stringify(seen)}`);
  judgeShownOnce(seen.later, "A post on the topic of the role that the session holds again did not show once", seen);
}

/** The process dies while its request for a role is on the way. The next start asks for that role again, and gets its posts. */
async function killedBeforeTheClaim(
  scenarios: PiScenarios,
  dir: string,
  heldBefore: (typeof HELD_BEFORE)[number]
): Promise<void> {
  const own = join(dir, `before-the-claim${heldBefore === undefined ? "" : "-of-a-second-role"}`);
  const role = roleName();
  const older = roleName();
  const topic = teamTopic("role");
  const gate = new PiHttpGate(scenarios.rig.listener, join(own, "listener-gate.jsonl"));
  const host = scenarios.pi(own, {
    listener: gate.url,
    environment: { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [topic] }) },
  });
  await host.start();
  if (heldBefore !== undefined) {
    await scenarios.takeRole(host, older);
    if (!(await soon(async () => (await host.journal()).includes(`Now holding role: ${older}`), CLAIMED_MS)))
      throw new Refusal("The claim of the older role did not end");
  }
  const from = gate.calls.length;
  gate.hold("/v1/roles/set");
  const asking = scenarios.tool(host, "envoy_role_set", { role });
  asking.catch(() => undefined);
  const isAsked = await soon(
    () => gate.calls.slice(from).some((call) => call.held === true),
    CLAIMED_MS
  );
  let heldAtTheKill: string | undefined;
  await scenarios.restart(host, async () => {
    gate.release();
    await Bun.sleep(1_000);
    heldAtTheKill = await scenarios.holder(role);
  });
  const isHeld = await soon(() => holdsWithItsTopic(scenarios, host, role, topic), SHOWS_MS);
  const words = isHeld ? await posted(scenarios, host, topic, "after-the-start") : undefined;
  const later = words === undefined ? null : await fateOf(scenarios, host, words);
  const seen: Json = {
    at: Date.now(),
    isAsked,
    heldAtTheKill: heldAtTheKill ?? null,
    isAbandoned: asksOf(gate, from).some(({ held, abandoned }) => held === true && abandoned === true),
    isHeld: isHeld && (await scenarios.holder(role)) === host.id,
    holdsTheOlder: (await scenarios.holder(older)) === host.id,
    later,
  };
  record(join(own, "role-claim-cut.jsonl"), seen);
  if (!isAsked || heldAtTheKill !== undefined || seen.isAbandoned !== true)
    throw new Refusal(`The kill did not come before the listener had the claim: ${JSON.stringify(seen)}`);
  assert(seen.isHeld, `After a kill during its request, the session did not ask for the role again: ${JSON.stringify(seen)}`);
  judgeShownOnce(seen.later, "The session holds the role again, and a post on its topic did not show once", seen);
  assert.equal(seen.holdsTheOlder, false, "The session holds the role that it left, too");
}

export async function piRoleClaimCut(scenarios: PiScenarios, dir: string): Promise<void> {
  await sideBySide(
    [
      ...(["append", "after-append"] as const).map((at) => () => killedAtTheSave(scenarios, dir, at)),
      ...HELD_BEFORE.map((heldBefore) => () => killedBeforeTheClaim(scenarios, dir, heldBefore)),
    ],
    1
  );
}
