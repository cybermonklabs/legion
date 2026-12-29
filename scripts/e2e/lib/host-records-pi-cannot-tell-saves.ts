import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type AgedMessage, age, HOUR_MS } from "./host-records-pi-handled";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, Refusal } from "./host-records-runtime";

const OLDER_BUILD = "scripts/e2e/lib/host-records-pi-older-build.ts";
const SAYS_SO = "cannot say when a line is saved";
const KINDS = ["session", "person", "topic"] as const;

interface Handled {
  /** The person's message, or the event of another one. */
  readonly id: string;
  readonly words: string;
  readonly delivery: Json;
}

interface FollowingSession {
  readonly host: PiHost;
  readonly topic: string;
  /** Each message that the session has shown, in order. */
  readonly handled: Handled[];
}

const eventOf = ({ data }: Json): string => (JSON.parse(data) as Json).event_id;

async function following(scenarios: PiScenarios, host: PiHost): Promise<FollowingSession> {
  const topic = teamTopic("older-build");
  await scenarios.follow(host, topic);
  return { host, topic, handled: [] };
}

/** Sends a message to the running session, and returns it once it shows and Envoy has its answer. */
async function handle(
  scenarios: PiScenarios,
  { host, topic, handled }: FollowingSession,
  kind: (typeof KINDS)[number],
  build: string
): Promise<Handled> {
  const { relay } = scenarios;
  const words = piTag(`${build}-${kind}`);
  const floor = relay.deliveries.length;
  let person: string | undefined;
  if (kind === "person") person = (await relay.person(host.id, words)).id;
  else if (kind === "topic") await relay.publish(host.id, words, {}, topic);
  else await relay.agent(host.id, words);
  const delivery = await relay.delivery(host.id, words, floor);
  await scenarios.shown(host, words);
  await relay.done(delivery);
  const sent = { id: person ?? eventOf(delivery), words, delivery };
  handled.push(sent);
  return sent;
}

/** Stops the session, stores a post on its topic, and starts it with these extensions before the plugin. The post must show. */
async function startedWithMail(
  scenarios: PiScenarios,
  { host, topic, handled }: FollowingSession,
  extensions: readonly string[],
  whileStopped: () => Promise<void> = async () => {}
): Promise<void> {
  const { relay } = scenarios;
  const words = piTag("stored-before-the-start");
  const floor = relay.deliveries.length;
  await scenarios.restart(host, async () => {
    host.extensionsBefore = extensions;
    await whileStopped();
    await relay.publish(host.id, words, {}, topic);
  });
  await scenarios.shown(host, words);
  const delivery = await relay.settled(host.id, words, floor);
  await scenarios.awaitFollow(host.id, topic, true);
  handled.push({ id: eventOf(delivery), words, delivery });
}

async function showNothingAgain(
  scenarios: PiScenarios,
  { host, handled }: FollowingSession
): Promise<void> {
  for (const { words, delivery } of handled) await scenarios.again(host, delivery, words);
}

/** Requires that the function was taken away at so many starts, and that the plugin said so once at each of them. */
function requireSaid(host: PiHost, starts: number): void {
  const taken = jsonl(readFileSync(join(host.root, "proof", "older-build.jsonl"), "utf8"));
  assert.deepEqual(
    taken.map(({ had, has }) => [had, has]),
    Array.from({ length: starts }, () => [true, false]),
    "The driver did not take the function from Oh My Pi at each of these starts"
  );
  assert.equal(
    host.programLog().split(SAYS_SO).length - 1,
    starts,
    "The plugin did not say once at each of these starts that Oh My Pi cannot tell a save"
  );
}

/** A session begins on an Oh My Pi without the function that tells when a line is saved, and starts there again. */
export async function cannotTellSaves(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  host.extensionsBefore = [join(scenarios.rig.root, OLDER_BUILD)];
  await host.start();
  const session = await following(scenarios, host);
  for (const kind of KINDS)
    await scenarios.committed(host, (await handle(scenarios, session, kind, "older")).delivery);
  requireSaid(host, 1);
  await startedWithMail(scenarios, session, host.extensionsBefore);
  requireSaid(host, 2);
  await showNothingAgain(scenarios, session);
}

/** A session of the base release starts on an Oh My Pi without that function, and then on the pinned one, 73 hours after its first messages. */
async function overAnOlderBuild(
  scenarios: PiScenarios,
  dir: string,
  storage: "file" | "sql"
): Promise<void> {
  const { relay, rig } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal(
      "upgrade/over-an-older-build needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const host = scenarios.pi(dir, { storage });
  await host.start(false, rig.basePlugin);
  const session = await following(scenarios, host);
  for (const kind of KINDS) await handle(scenarios, session, kind, "released");
  const first = [...session.handled];
  const recent = await handle(scenarios, session, "person", "released-later");

  await startedWithMail(scenarios, session, [join(rig.root, OLDER_BUILD)]);
  requireSaid(host, 1);
  await showNothingAgain(scenarios, session);
  const between = await handle(scenarios, session, "person", "older");

  await startedWithMail(scenarios, session, [], () =>
    age(
      host,
      session.handled.map(
        (each): AgedMessage => ({ ...each, ms: (first.includes(each) ? 73 : 71) * HOUR_MS })
      )
    )
  );
  requireSaid(host, 1);
  await showNothingAgain(scenarios, session);
  for (const { id, words, delivery } of [recent, between]) {
    await relay.done((await relay.retryDirectly(host.id, id, delivery)).delivery);
    assert.equal(
      (await scenarios.rows(host, words)).length,
      1,
      "A later attempt showed again within 72 hours after the agent saw the message"
    );
  }
  const old = first[KINDS.indexOf("person")]!;
  await relay.done((await relay.retryDirectly(host.id, old.id, old.delivery)).delivery);
  await scenarios.shown(host, old.words, 2);
  await host.capture("on-the-pinned-build");
}

export function overAnOlderBuildInFiles(scenarios: PiScenarios, dir: string): Promise<void> {
  return overAnOlderBuild(scenarios, dir, "file");
}

export function overAnOlderBuildOnTheDatabase(scenarios: PiScenarios, dir: string): Promise<void> {
  return overAnOlderBuild(scenarios, dir, "sql");
}
