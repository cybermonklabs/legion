import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { Kvm } from "@nats-io/kv";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "../../../packages/envoy-client/src/host/follows";
import { PiHttpGate } from "./host-records-pi-doors";
import type { PiHost, PiStart } from "./host-records-pi-host";
import { piEntries, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { ListenerGate } from "./host-records-listener-gate";
import { type Json, record, Refusal, until } from "./host-records-runtime";

const STAYS_MS = 12_000;

export interface PiAccessPhase {
  readonly listener: string;
  readonly environment: Readonly<Record<string, string>>;
  readonly projects: readonly string[];
}
interface PiAccessFixture {
  readonly before: PiAccessPhase;
  readonly after: PiAccessPhase;
  readonly ownTopic: string;
  readonly roleTopic: string;
  recordedProjects(session: string): Promise<readonly string[]>;
}
export type PiAccess = (session: string) => Promise<PiAccessFixture>;

type Roles = {
  role: string;
  own: string;
  roleOnly: string;
  environment: Readonly<Record<string, string>>;
};
type Post = { words: string; topic: string };

function rolesFor(own: string, roleOnly: string, project?: string): Roles {
  const role = `${project === undefined ? "" : `${project}.`}host-records-${randomUUID().slice(0, 8)}`;
  return {
    role,
    own,
    roleOnly,
    environment: { ENVOY_ROLE_TOPICS: JSON.stringify({ [role]: [roleOnly, own] }) },
  };
}
async function post(
  scenarios: PiScenarios,
  host: PiHost,
  topic: string,
  name: string
): Promise<Post> {
  const words = piTag(name);
  const subject = topic.replace(/\.>$/, ".host-records").replaceAll("*", "host-records");
  await scenarios.relay.publish(host.id, words, {}, subject);
  return { words, topic };
}
async function shownOnce(
  scenarios: PiScenarios,
  host: PiHost,
  posts: readonly Post[]
): Promise<void> {
  for (const { words } of posts) await scenarios.shown(host, words);
}
async function startWithRole(
  scenarios: PiScenarios,
  dir: string,
  roles: Roles,
  start: PiStart = {},
  id?: string
): Promise<PiHost> {
  const host = scenarios.pi(
    dir,
    { ...start, environment: { ...start.environment, ...roles.environment } },
    id
  );
  await host.start();
  await scenarios.follow(host, roles.own);
  await scenarios.takeRole(host, roles.role);
  await scenarios.awaitFollow(host.id, roles.roleOnly, true);
  return host;
}
async function rival(scenarios: PiScenarios, dir: string, roles: Roles): Promise<PiHost> {
  const other = scenarios.pi(join(dir, "other"), { environment: roles.environment });
  await other.start();
  return other;
}
async function roleEnded(scenarios: PiScenarios, host: PiHost, roles: Roles): Promise<void> {
  const endedAt = await until(
    `the recorded end of ${roles.roleOnly}`,
    async () =>
      (await scenarios.records(host, "relay-position")).find(
        (row) => row.payload.ended?.[roles.roleOnly] !== undefined
      )?.payload.ended[roles.roleOnly] as number | undefined,
    120_000
  );
  await Bun.sleep(Math.max(0, endedAt + FOLLOW_CLOCK_ALLOWANCE_MS - Date.now()) + 1_000);
  const late = await post(scenarios, host, roles.roleOnly, "after-role-end");
  const own = await post(scenarios, host, roles.own, "own-after-role-end");
  await shownOnce(scenarios, host, [own]);
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, late.words));
  for (const end = Date.now() + STAYS_MS; Date.now() < end; await Bun.sleep(1_000))
    assert(
      (await scenarios.topics(host.id)).includes(roles.roleOnly),
      "The topic of a role that ended left the listener's row"
    );
  assert.equal(
    (await scenarios.rows(host, late.words)).length,
    0,
    "A post on the topic of a role the session lost was shown"
  );
  await scenarios.awaitFollow(host.id, roles.own, true);
}
async function roleStands(scenarios: PiScenarios, host: PiHost, roles: Roles): Promise<void> {
  await until(
    "the session to hold its role again",
    async () => ((await scenarios.holder(roles.role)) === host.id ? true : undefined),
    120_000
  );
  await shownOnce(scenarios, host, [
    await post(scenarios, host, roles.roleOnly, "role-goes-on"),
    await post(scenarios, host, roles.own, "own-goes-on"),
  ]);
  await scenarios.awaitFollow(host.id, roles.roleOnly, true);
  await scenarios.awaitFollow(host.id, roles.own, true);
}
const owedPosts = async (scenarios: PiScenarios, host: PiHost, roles: Roles): Promise<Post[]> => [
  await post(scenarios, host, roles.roleOnly, "owed-role"),
  await post(scenarios, host, roles.own, "owed-own"),
];

/** Registers the stopped session as a process of an older release does, which keeps no records of what it follows. */
async function registeredByAnOlderRelease(
  scenarios: PiScenarios,
  host: PiHost,
  topics: readonly string[]
): Promise<void> {
  const instance = randomUUID();
  await scenarios.relay.post(scenarios.rig.listener, "/v1/interests/subscribe", {
    session_id: host.id,
    dir: host.root,
    topics: [`notifications.agent.${host.id}`, ...topics],
    port: 0,
    title: "",
    driving: true,
    self_subscribed: true,
    delivery: { consumer: true, epoch: instance },
    client_instance_id: instance,
    plugin: "@sjawhar/pi-envoy",
    plugin_version: "16.12.1",
  });
}

export async function listenerOnlyTopic(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const own = teamTopic("own"),
    listed = teamTopic("listener-only");
  await scenarios.follow(host, own);
  const owed: Post[] = [];
  await scenarios.restart(host, async () => {
    await registeredByAnOlderRelease(scenarios, host, [own, listed]);
    await scenarios.awaitFollow(host.id, listed, true);
    owed.push(
      await post(scenarios, host, listed, "owed-listener-only"),
      await post(scenarios, host, own, "owed-own")
    );
  });
  const [, owedOwn] = owed as [Post, Post];
  await shownOnce(scenarios, host, [owedOwn]);
  await scenarios.awaitFollow(host.id, listed, false);
  await scenarios.restart(host);
  await scenarios.awaitFollow(host.id, own, true);
  await shownOnce(scenarios, host, [await post(scenarios, host, own, "own-goes-on"), owedOwn]);
  assert(
    !(await scenarios.topics(host.id)).includes(listed),
    "A topic that only an older release had registered came back after a start"
  );
}

/**
 * The listener is unavailable when the agent subscribes to a topic. The person opens a new session and comes back once the listener answers again.
 * The topic is still followed.
 */
export async function switchedAfterAnUnavailableFollow(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  const gate = await ListenerGate.open(scenarios.rig.listener, dir);
  try {
    host.listener = gate.url;
    await host.start();
    const [kept, topic] = [teamTopic("kept"), teamTopic("unavailable")];
    await scenarios.follow(host, kept);
    gate.unavailableFor = topic;
    await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
    await until(
      "the end of the turn with the refused follow",
      async () => {
        const isAnswered = piEntries(await host.journal()).some((entry) => entry.type === "message" && [topic, "added"].every((part) => JSON.stringify(entry).includes(part)));
        const { streaming, queued } = await host.state();
        return isAnswered && !streaming && queued === 0 ? true : undefined;
      },
      120_000
    );
    const unavailable = gate.unavailable;
    if (unavailable === 0) throw new Refusal("The subscribe sent the listener no registration to refuse");
    const followsBefore = await scenarios.topics(host.id);
    const file = (await host.state()).transcript as string;
    assert.notEqual((await host.omp({ type: "new_session" })).cancelled, true);
    const fresh = (await host.state()).session as string;
    await until("the new session's registration", async () => ((await scenarios.topics(fresh)).length > 0 ? true : undefined), 120_000);
    gate.unavailableFor = undefined;
    assert.notEqual((await host.omp({ type: "switch_session", sessionPath: file })).cancelled, true);
    assert.equal((await host.state()).session, host.id);
    let followedAfterMs: number | null = null;
    for (const from = Date.now(); Date.now() - from < 120_000; await Bun.sleep(500))
      if ((await scenarios.topics(host.id)).includes(topic)) {
        followedAfterMs = Date.now() - from;
        break;
      }
    const follows = await scenarios.topics(host.id);
    const posts = { kept: await post(scenarios, host, kept, "kept-after-the-switch"), topic: await post(scenarios, host, topic, "unavailable-after-the-switch") };
    await scenarios.shown(host, posts.kept.words);
    await Bun.sleep(STAYS_MS);
    const rows = (await scenarios.rows(host, posts.topic.words)).length;
    const journal = await host.journal();
    const answers = journal.split("\n").filter((line) => line.includes(topic) && line.includes("added")).map((line) => line.slice(0, 1_500));
    const seen = { topic, unavailable, followsBefore, followedAfterMs, follows, rows, answers };
    record(join(dir, "switched-after-an-unavailable-follow.jsonl"), { at: Date.now(), ...seen });
    assert(followsBefore.includes(kept) && !followsBefore.includes(topic), `The listener took the follow that it should refuse: ${JSON.stringify(seen)}`);
    assert(followedAfterMs !== null && rows > 0, `A follow that the listener could not take is lost after the person left the session and came back: ${JSON.stringify(seen)}`);
  } finally {
    gate.close();
  }
}

export async function sessionSwitch(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const topic = teamTopic("switch");
  await scenarios.follow(host, topic);
  const file = (await host.state()).transcript as string;
  assert.notEqual((await host.omp({ type: "new_session" })).cancelled, true);
  const fresh = (await host.state()).session as string;
  assert.notEqual(fresh, host.id);
  await until(
    "the new session's registration",
    async () => ((await scenarios.topics(fresh)).length > 0 ? true : undefined),
    120_000
  );
  assert(
    !(await scenarios.topics(fresh)).includes(topic),
    "A new session follows a topic of the one it replaced"
  );
  const owed = await post(scenarios, host, topic, "owed-while-away");
  assert.notEqual((await host.omp({ type: "switch_session", sessionPath: file })).cancelled, true);
  assert.equal((await host.state()).session, host.id);
  await shownOnce(scenarios, host, [owed]);
  await scenarios.awaitFollow(host.id, topic, true);
  assert(
    !(await scenarios.topics(fresh)).includes(topic),
    "The replaced session's topic reached the new one"
  );
}

export async function roleKept(scenarios: PiScenarios, dir: string): Promise<void> {
  const roles = rolesFor(teamTopic("own"), teamTopic("role"));
  const host = await startWithRole(scenarios, dir, roles);
  let owed: Post[] = [];
  await scenarios.restart(host, async () => {
    owed = await owedPosts(scenarios, host, roles);
  });
  await shownOnce(scenarios, host, owed);
  await roleStands(scenarios, host, roles);
}

export async function roleMoved(scenarios: PiScenarios, dir: string): Promise<void> {
  const roles = rolesFor(teamTopic("own"), teamTopic("role"));
  const host = await startWithRole(scenarios, dir, roles);
  const other = await rival(scenarios, dir, roles);
  let owed: Post[] = [];
  await scenarios.restart(host, async () => {
    owed = await owedPosts(scenarios, host, roles);
    await scenarios.takeRole(other, roles.role);
  });
  await shownOnce(scenarios, host, owed);
  await roleEnded(scenarios, host, roles);
  assert.equal(await scenarios.holder(roles.role), other.id);
}

export async function roleReleased(scenarios: PiScenarios, dir: string): Promise<void> {
  const roles = rolesFor(teamTopic("own"), teamTopic("role"));
  const host = await startWithRole(scenarios, dir, roles);
  await host.nats(false);
  const owed = await owedPosts(scenarios, host, roles);
  await scenarios.takeRole(host, `host-records-${randomUUID().slice(0, 8)}`);
  await until("the listener to end the hold of the role that the session left", async () =>
    (await scenarios.holder(roles.role)) === host.id ? undefined : true
  );
  for (const { words } of owed)
    assert.equal((await scenarios.rows(host, words)).length, 0, "A cut session was shown a post");
  await host.capture("released-before-kill");
  await scenarios.restart(host);
  await shownOnce(scenarios, host, owed);
  await roleEnded(scenarios, host, roles);
}

const HELD_START = { ENVOY_HEARTBEAT_MS: "10000" };
async function startUnheld(
  scenarios: PiScenarios,
  host: PiHost,
  gate: PiHttpGate,
  roles: Roles,
  during: () => Promise<void>
): Promise<Post[]> {
  let owed: Post[] = [];
  let watching: Promise<void> | undefined;
  await scenarios.restart(host, async () => {
    owed = await owedPosts(scenarios, host, roles);
    const claims = await new Kvm(scenarios.relay.connection).open("envoy_roles");
    const claim = await claims.get(roles.role);
    assert(
      claim?.operation === "PUT" && claim.json<Json>().holder_session_id === host.id,
      "The listener holds no claim of the stopped session"
    );
    await claims.purge(roles.role);
    await until("the role to have no holder", async () =>
      (await scenarios.holder(roles.role)) === undefined ? true : undefined
    );
    const from = gate.calls.length;
    gate.hold("/v1/roles/set");
    watching = (async () => {
      try {
        await until(
          "the session's held claim of its role",
          () => (gate.calls.slice(from).some((call) => call.held === true) ? true : undefined),
          180_000
        );
        assert.equal(
          await scenarios.holder(roles.role),
          undefined,
          "Another session holds the role while the claim waits"
        );
        await during();
      } finally {
        gate.release();
      }
    })();
    watching.catch(() => undefined);
  });
  await watching;
  return owed;
}

export async function roleWithoutHolder(scenarios: PiScenarios, dir: string): Promise<void> {
  const roles = rolesFor(teamTopic("own"), teamTopic("role"));
  const gate = new PiHttpGate(
    scenarios.rig.listener,
    join(scenarios.rig.work, "pi-listener-gate-no-holder.jsonl")
  );
  const host = await startWithRole(scenarios, dir, roles, {
    listener: gate.url,
    environment: HELD_START,
  });
  const owed = await startUnheld(scenarios, host, gate, roles, async () => {
    for (const end = Date.now() + 5_000; Date.now() < end; await Bun.sleep(250)) {
      assert.equal(await scenarios.holder(roles.role), undefined);
      assert(
        (await scenarios.topics(host.id)).includes(roles.roleOnly),
        "A start that found nobody in the role ended its topic"
      );
    }
  });
  await shownOnce(scenarios, host, owed);
  await roleStands(scenarios, host, roles);
}

export async function roleClaimRefused(scenarios: PiScenarios, dir: string): Promise<void> {
  const roles = rolesFor(teamTopic("own"), teamTopic("role"));
  const gate = new PiHttpGate(
    scenarios.rig.listener,
    join(scenarios.rig.work, "pi-listener-gate-refused.jsonl")
  );
  const host = await startWithRole(scenarios, dir, roles, {
    listener: gate.url,
    environment: HELD_START,
  });
  const other = await rival(scenarios, dir, roles);
  const from = gate.calls.length;
  const owed = await startUnheld(scenarios, host, gate, roles, () =>
    scenarios.takeRole(other, roles.role)
  );
  await until("the listener to refuse the session's claim", () =>
    gate.calls
      .slice(from)
      .some((call) => call.path.startsWith("/v1/roles/set") && call.status === 409)
      ? true
      : undefined
  );
  await shownOnce(scenarios, host, owed);
  await roleEnded(scenarios, host, roles);
  assert.equal(await scenarios.holder(roles.role), other.id);
}

async function accessChange(scenarios: PiScenarios, dir: string, moved: boolean): Promise<void> {
  if (!scenarios.access)
    throw new Refusal(
      "An access change needs the scoped listener that openPiScenarios takes as `access`"
    );
  const id = randomUUID();
  const fixture = await scenarios.access(id);
  const { before, after } = fixture;
  const recorded = async (): Promise<string[]> => [...(await fixture.recordedProjects(id))].sort();
  assert.notDeepEqual(
    [...before.projects].sort(),
    [...after.projects].sort(),
    "The fixture changes no access"
  );
  const project = before.projects.find((name) => after.projects.includes(name));
  assert(project, "No project stays with the session, so neither topic could");
  const roles = rolesFor(fixture.ownTopic, fixture.roleTopic, project);
  const host = await startWithRole(
    scenarios,
    dir,
    roles,
    { listener: before.listener, environment: before.environment },
    id
  );
  assert.deepEqual(
    await recorded(),
    [...before.projects].sort(),
    "The listener did not record the first access"
  );
  const other = moved ? await rival(scenarios, dir, roles) : undefined;
  let owed: Post[] = [];
  await scenarios.restart(host, async () => {
    owed = await owedPosts(scenarios, host, roles);
    if (other) await scenarios.takeRole(other, roles.role);
    host.listener = after.listener;
    host.environment = { ...after.environment, ...roles.environment };
  });
  assert.deepEqual(
    await recorded(),
    [...after.projects].sort(),
    "The start did not change the session's access"
  );
  await shownOnce(scenarios, host, owed);
  if (moved) await roleEnded(scenarios, host, roles);
  else await roleStands(scenarios, host, roles);
}
export const accessChanged = (scenarios: PiScenarios, dir: string): Promise<void> =>
  accessChange(scenarios, dir, false);
export const accessChangedRoleMoved = (scenarios: PiScenarios, dir: string): Promise<void> =>
  accessChange(scenarios, dir, true);
