import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { StringCodec } from "nats";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "../../../packages/envoy-client/src/consumer-delivery";
import { PiListenerGate } from "./host-records-pi-doors";
import type { PiHost, PiStart } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, Refusal, until } from "./host-records-runtime";

export interface PiAccessPhase {
  /** Where this start registers. */
  readonly listener: string;
  /** The session's credential variables, which name token files. */
  readonly environment: Readonly<Record<string, string>>;
  /** What the listener must record for the session afterwards. */
  readonly projects: readonly string[];
}
export interface PiAccessFixture {
  readonly before: PiAccessPhase;
  readonly after: PiAccessPhase;
  readonly ownTopic: string;
  readonly roleTopic: string;
  /** Reads the listener, not the fixture. */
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
const codec = StringCodec();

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
  assert.equal(
    (await scenarios.rows(host, late.words)).length,
    0,
    "A post on the topic of a role the session lost was shown"
  );
  await scenarios.awaitFollow(host.id, roles.roleOnly, false);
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

/** A topic that only the listener's row names is kept beside the session's own, with the posts it was owed. */
export async function listenerOnlyTopic(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const own = teamTopic("own"),
    listed = teamTopic("listener-only");
  await scenarios.follow(host, own);
  const owed: Post[] = [];
  await scenarios.restart(host, async () => {
    const rows = await scenarios.relay.connection
      .jetstream()
      .views.kv("envoy_interests", { bindOnly: true });
    const entry = await rows.get(host.id);
    assert(entry, "The listener holds no row of the stopped session");
    const row = JSON.parse(codec.decode(entry.value)) as Json;
    assert(Array.isArray(row.topics), "The listener's row is not one plain record");
    await rows.update(
      host.id,
      codec.encode(JSON.stringify({ ...row, topics: [...row.topics, listed] })),
      entry.revision
    );
    await scenarios.awaitFollow(host.id, listed, true);
    owed.push(
      await post(scenarios, host, listed, "owed-listener-only"),
      await post(scenarios, host, own, "owed-own")
    );
  });
  await shownOnce(scenarios, host, owed);
  await scenarios.restart(host);
  for (const topic of [own, listed]) await scenarios.awaitFollow(host.id, topic, true);
  await shownOnce(scenarios, host, [
    await post(scenarios, host, listed, "listener-only-goes-on"),
    ...owed,
  ]);
}

/** `/new` in one process follows nothing of the session before it, which gets its own follows and mail back on its resume. */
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
  assert.notEqual(await scenarios.holder(roles.role), host.id);
  for (const { words } of owed)
    assert.equal((await scenarios.rows(host, words)).length, 0, "A cut session was shown a post");
  await host.capture("released-before-kill");
  await scenarios.restart(host);
  await shownOnce(scenarios, host, owed);
  await roleEnded(scenarios, host, roles);
}

const heldStart = (scenarios: PiScenarios): Record<string, string> =>
  scenarios.rig.confirms ? {} : { ENVOY_HEARTBEAT_MS: "10000" };
async function startUnheld(
  scenarios: PiScenarios,
  host: PiHost,
  gate: PiListenerGate,
  roles: Roles,
  during: () => Promise<void>
): Promise<Post[]> {
  let owed: Post[] = [];
  let watching: Promise<void> | undefined;
  await scenarios.restart(host, async () => {
    owed = await owedPosts(scenarios, host, roles);
    const claims = await scenarios.relay.connection
      .jetstream()
      .views.kv("envoy_roles", { bindOnly: true });
    const claim = await claims.get(roles.role);
    assert(
      claim?.operation === "PUT" &&
        (JSON.parse(codec.decode(claim.value)) as Json).holder_session_id === host.id,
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
  const gate = new PiListenerGate(
    scenarios.rig.listener,
    join(scenarios.rig.work, "pi-listener-gate-no-holder.jsonl")
  );
  const host = await startWithRole(scenarios, dir, roles, {
    listener: gate.url,
    environment: heldStart(scenarios),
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
  const gate = new PiListenerGate(
    scenarios.rig.listener,
    join(scenarios.rig.work, "pi-listener-gate-refused.jsonl")
  );
  const host = await startWithRole(scenarios, dir, roles, {
    listener: gate.url,
    environment: heldStart(scenarios),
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
