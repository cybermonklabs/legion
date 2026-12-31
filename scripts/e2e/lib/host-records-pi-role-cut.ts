import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PiHttpGate } from "./host-records-pi-doors";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, Refusal, record, sideBySide } from "./host-records-runtime";

const CLAIMED_MS = 30_000;
const SHOWS_MS = 60_000;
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

async function shows(scenarios: PiScenarios, host: PiHost, words: string): Promise<number> {
  await soon(async () => (await scenarios.rows(host, words)).length > 0, SHOWS_MS);
  return (await scenarios.rows(host, words)).length;
}

/**
 * The process dies while the save of what follows from a claim is held. If the listener already sends the role's posts to the
 * session, a post of that time shows at the next start. A build that asks only after its save has asked for nothing.
 */
async function killedBeforeTheSave(scenarios: PiScenarios, dir: string): Promise<void> {
  const own = join(dir, "before-the-save");
  const role = roleName();
  const topic = teamTopic("role");
  const host = scenarios.pi(own, {
    environment: { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [topic] }) },
  });
  await host.start();
  await host.control("append");
  const asking = scenarios.tool(host, "envoy_role_set", { role });
  asking.catch(() => undefined);
  const isRouted = await soon(
    async () =>
      (await scenarios.holder(role)) === host.id &&
      (await scenarios.topics(host.id)).includes(topic),
    CLAIMED_MS
  );
  const saved = (await scenarios.records(host, "relay-position")).some(
    ({ payload }) => payload.follows?.[topic] !== undefined
  );
  const words = isRouted ? await posted(scenarios, host, topic, "owed-role") : undefined;
  if (words !== undefined) await scenarios.relay.delivery(host.id, words);
  await scenarios.restart(host);
  const seen: Json = {
    at: Date.now(),
    isRouted,
    saved,
    shown: words === undefined ? null : await shows(scenarios, host, words),
    holder: (await scenarios.holder(role)) === host.id,
  };
  record(join(own, "role-claim-cut.jsonl"), seen);
  if (saved) throw new Refusal(`The start time was saved before the kill: ${JSON.stringify(seen)}`);
  if (words === undefined) return;
  assert.equal(
    seen.shown,
    1,
    "A post on the role's topic, stored after the listener gave the role to the session, did not show once after a kill"
  );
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
  if (heldBefore !== undefined) await scenarios.takeRole(host, older);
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
  const isHeld = await soon(async () => (await scenarios.holder(role)) === host.id, SHOWS_MS);
  const words = await posted(scenarios, host, topic, "after-the-start");
  const seen: Json = {
    at: Date.now(),
    isAsked,
    heldAtTheKill: heldAtTheKill ?? null,
    isHeld,
    holdsTheOlder: (await scenarios.holder(older)) === host.id,
    shown: isHeld ? await shows(scenarios, host, words) : 0,
  };
  record(join(own, "role-claim-cut.jsonl"), seen);
  if (!isAsked || heldAtTheKill !== undefined)
    throw new Refusal(`The kill did not come before the listener had the claim: ${JSON.stringify(seen)}`);
  assert(isHeld, `After a kill during its request, the session did not ask for the role again: ${JSON.stringify(seen)}`);
  assert.equal(seen.shown, 1, "The session holds the role again, and a post on its topic did not show once");
  assert.equal(seen.holdsTheOlder, false, "The session holds the role that it left, too");
}

export async function piRoleClaimCut(scenarios: PiScenarios, dir: string): Promise<void> {
  await sideBySide(
    [
      () => killedBeforeTheSave(scenarios, dir),
      ...HELD_BEFORE.map((heldBefore) => () => killedBeforeTheClaim(scenarios, dir, heldBefore)),
    ],
    1
  );
}
