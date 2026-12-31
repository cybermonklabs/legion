import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import type { Host } from "./host-records-host";
import { ListenerGate } from "./host-records-listener-gate";
import { type MovingSession, Roles, soon } from "./host-records-role-moves";
import { heartbeatsOf, noticesOfALostRole, type OpenSession, roleTaken } from "./host-records-role-taken";
import { matching, record, Refusal } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const MOVES_MS = 120_000;

const rowsOf = async (host: Host, words: string): Promise<number> =>
  matching(await host.stored("transcript"), host.id, words).length;

const openSession = (scenarios: Scenarios, host: Host): OpenSession => ({
  session: host.id,
  takes: async (role) => (await host.promptStarted(`HOST-RECORDS-ROLE:${role}`))(),
  shown: (words) => scenarios.shown(host, words),
  rows: (words) => rowsOf(host, words),
  leave: () => host.kill(),
  comeBack: () => host.start(true),
});

/** Two sessions of Claude Code, and the second one takes the first one's role. */
export async function claudeRoleTaken(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  const { rig, relay, model } = scenarios;
  const first = scenarios.host(join(dir, "first"), isTerminal);
  const second = scenarios.host(join(dir, "second"), isTerminal);
  const gate = await ListenerGate.open(rig.listener, dir);
  try {
    first.listener = gate.url;
    await first.start();
    await second.start();
    await roleTaken({
      relay,
      gate,
      dir,
      first: openSession(scenarios, first),
      second: openSession(scenarios, second),
      requestsWith: (mark) => model.requests.filter((each) => JSON.stringify(each).includes(mark)),
    });
  } finally {
    gate.close();
  }
}

/** The person types `/clear` in a session that has a role. The session after it has the role, and nobody hears that it was lost. */
export async function claudeRoleAfterAClear(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  assert(isTerminal, "Only a terminal has a /clear");
  const { rig, relay, model } = scenarios;
  const host = scenarios.host(join(dir, "the-session"), true);
  host.pluginData = PLUGIN_DIR_DATA;
  const gate = await ListenerGate.open(rig.listener, dir);
  try {
    host.listener = gate.url;
    await host.start();
    const open = openSession(scenarios, host);
    const roles = new Roles<MovingSession>({
      ...open,
      relay,
      gate,
      dir,
      asksFor: open.takes,
      requests: () => model.requests,
    });
    const role = `a-role-before-a-clear-${randomUUID().slice(0, 8)}`;
    await roles.startsWith(role);
    await scenarios.shown(host, await roles.post(role, "before-the-clear"));
    const from = gate.roleCalls.length;
    const next = await sessionAfterClear(scenarios, host);
    const clearedAt = Date.now();
    const hasMoved = await soon(async () => (await roles.holder(role)) === next.id, MOVES_MS);
    const movedAfterMs = hasMoved ? Date.now() - clearedAt : null;
    const isTheOlderGone = async (): Promise<boolean> =>
      (await fetch(`${rig.listener}/v1/registry/${host.id}`, { signal: AbortSignal.timeout(10_000) })).status === 404;
    const wasTheOlderGone = await soon(isTheOlderGone, MOVES_MS);
    const post = async (name: string): Promise<{ before: number; next: number }> => {
      const words = await roles.post(role, name);
      await soon(async () => (await rowsOf(next, words)) > 0, MOVES_MS);
      await Bun.sleep(6_000);
      return { before: await rowsOf(host, words), next: await rowsOf(next, words) };
    };
    const posts = { afterTheClear: await post("after-the-clear") };
    const heartbeats = await heartbeatsOf(rig.listener, next.id, 2);
    const seen = {
      role,
      sessions: { before: host.id, next: next.id },
      movedAfterMs,
      wasTheOlderGone,
      heartbeatsAfterMs: heartbeats.map((at) => at - clearedAt),
      posts: { ...posts, afterTwoHeartbeats: await post("after-two-heartbeats") },
      holderAtTheEnd: (await roles.holder(role)) ?? null,
      isTheOlderGoneAtTheEnd: await isTheOlderGone(),
      notices: Math.max(0, ...model.requests.map((each) => noticesOfALostRole(each).length)),
      claims: gate.roleCalls.slice(from).map(({ at, session, path, role: of, topics, status }) => ({ afterMs: at - clearedAt, session, path, of, topics, status })),
    };
    record(join(dir, "role-after-a-clear.jsonl"), { at: Date.now(), ...seen });
    const said = JSON.stringify(seen);
    assert(hasMoved && seen.holderAtTheEnd === next.id, `The session after the /clear has not the role: ${said}`);
    assert(wasTheOlderGone && seen.isTheOlderGoneAtTheEnd, `The session from before the /clear stays registered: ${said}`);
    for (const [when, rows] of Object.entries(seen.posts))
      assert.deepEqual(rows, { before: 0, next: 1 }, `A post to the role did not come once to the session after the /clear (${when}): ${said}`);
    assert.equal(seen.notices, 0, `The agent hears that it lost the role that it still has: ${said}`);
    if (heartbeats.length < 2) throw new Refusal(`The listener heard no two heartbeats after the /clear: ${said}`);
  } finally {
    gate.close();
  }
}
