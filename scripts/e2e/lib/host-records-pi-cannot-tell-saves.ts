import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type AgedMessage, age, HOUR_MS } from "./host-records-pi-handled";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, Refusal, until } from "./host-records-runtime";

const OLDER_BUILD = "scripts/e2e/lib/host-records-pi-older-build.ts";
const SAYS_SO = "cannot say when a line is saved";
const LOG_BATCH_MS = 2_000;
const KINDS = ["session", "person", "topic"] as const;

interface Handled {
  readonly id: string;
  readonly words: string;
  readonly delivery: Json;
}

interface FollowingSession {
  readonly host: PiHost;
  readonly topic: string;
  readonly handled: Handled[];
}

const eventOf = ({ data }: Json): string => (JSON.parse(data) as Json).event_id;

async function following(scenarios: PiScenarios, host: PiHost): Promise<FollowingSession> {
  const topic = teamTopic("older-build");
  await scenarios.follow(host, topic);
  return { host, topic, handled: [] };
}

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

async function requireSaid(host: PiHost, starts: number): Promise<void> {
  const said = (): number => host.programLog().split(SAYS_SO).length - 1;
  await until("the plugin to say that Oh My Pi cannot tell a save", () =>
    said() >= starts ? true : undefined
  );
  await Bun.sleep(LOG_BATCH_MS);
  const taken = jsonl(readFileSync(join(host.root, "proof", "older-build.jsonl"), "utf8"));
  assert.deepEqual(
    taken.map(({ had, has }) => [had, has]),
    Array.from({ length: starts }, () => [true, false]),
    "The driver did not take the function from Oh My Pi at each of these starts"
  );
  assert.equal(
    said(),
    starts,
    "The plugin did not say once at each of these starts, and at no other, that Oh My Pi cannot tell a save"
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
  await requireSaid(host, 1);
  await startedWithMail(scenarios, session, host.extensionsBefore);
  await showNothingAgain(scenarios, session);
  await requireSaid(host, 2);
  await host.capture("started-again");
}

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
  await showNothingAgain(scenarios, session);
  const between = await handle(scenarios, session, "person", "older");
  await requireSaid(host, 1);
  await host.capture("on-the-older-build");

  await startedWithMail(scenarios, session, [], () =>
    age(
      host,
      session.handled.map(
        (each): AgedMessage => ({ ...each, ms: (first.includes(each) ? 73 : 71) * HOUR_MS })
      )
    )
  );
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
  await requireSaid(host, 1);
  await host.capture("on-the-pinned-build");
}

/** A session of the base release, with its journal in a file, starts on an Oh My Pi without that function, and 73 hours after its first messages on the pinned one. */
export function overAnOlderBuildInFiles(scenarios: PiScenarios, dir: string): Promise<void> {
  return overAnOlderBuild(scenarios, dir, "file");
}

/** The same with the journal in PostgreSQL. */
export function overAnOlderBuildOnTheDatabase(scenarios: PiScenarios, dir: string): Promise<void> {
  return overAnOlderBuild(scenarios, dir, "sql");
}
