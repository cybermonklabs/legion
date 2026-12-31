import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import type { Host } from "./host-records-host";
import { ListenerGate } from "./host-records-listener-gate";
import { type MovingSession, Roles, soon } from "./host-records-role-moves";
import { heartbeatsOf, noticesOfALostRole, type OpenSession, roleTaken } from "./host-records-role-taken";
import { type Json, matching, record, Refusal } from "./host-records-runtime";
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

/**
 * One session is open in two terminals, and the first one took its role. The person types `/clear` there, while the listener has the session
 * from the second terminal. The session lives on in that one, so it keeps the role. The session after the `/clear` hears once that it has it no longer.
 */
export async function claudeRoleStaysBeside(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  assert(isTerminal, "Only a terminal has a /clear");
  const { rig, relay, model } = scenarios;
  const host = scenarios.host(join(dir, "the-session"), true);
  host.pluginData = PLUGIN_DIR_DATA;
  const gate = await ListenerGate.open(rig.listener, dir);
  const answerOf = async (path: string): Promise<Json | null> => {
    const answer = await fetch(`${rig.listener}${path}`, { signal: AbortSignal.timeout(10_000) });
    return answer.ok ? ((await answer.json()) as Json) : null;
  };
  const processOf = async (session: string): Promise<string | null> => (await answerOf(`/v1/registry/${session}`))?.client_instance_id ?? null;
  try {
    host.listener = gate.url;
    await host.start();
    const first = await processOf(host.id);
    if (first === null) throw new Refusal("The listener names no process for the first terminal");
    const beside = scenarios.host(join(dir, "beside"), true, host.id, undefined, host.root);
    beside.isBeside = true;
    beside.pluginData = host.pluginData;
    beside.listener = gate.url;
    await beside.start(true, rig.plugin, false);
    // Each terminal registers the session at its own heartbeats, so the listener has it from the one that came last.
    const isBesides = async (): Promise<boolean> => {
      const now = await processOf(host.id);
      return now !== null && now !== first;
    };
    await soon(isBesides, MOVES_MS);
    const open = openSession(scenarios, host);
    const roles = new Roles<MovingSession>({ ...open, relay, gate, dir, asksFor: open.takes, requests: () => model.requests });
    const role = `a-role-beside-a-clear-${randomUUID().slice(0, 8)}`;
    await roles.startsWith(role);
    const claimed = await answerOf(`/v1/roles/${role}`);
    const wasBesides = await soon(isBesides, MOVES_MS);
    const second = await processOf(host.id);
    const from = gate.roleCalls.length;
    const asked = model.requests.length;
    const next = await sessionAfterClear(scenarios, host);
    const clearedAt = Date.now();
    const holders: Json[] = [];
    const watch = async (): Promise<void> => {
      const { holder = null, client_instance_id: by = null } = (await answerOf(`/v1/roles/${role}`)) ?? {};
      const last = holders.at(-1);
      if (last?.holder !== holder || last?.by !== by) holders.push({ afterMs: Date.now() - clearedAt, holder, by });
    };
    const notices = (): Json[] => model.requests.slice(asked).flatMap((each) => noticesOfALostRole(each));
    const isTold = await soon(async () => {
      await watch();
      return notices().length > 0;
    }, MOVES_MS);
    const toldAfterMs = isTold ? Date.now() - clearedAt : null;
    const post = async (name: string): Promise<{ beside: number; next: number }> => {
      const words = await roles.post(role, name);
      await soon(async () => (await rowsOf(next, words)) + (await rowsOf(host, words)) > 0, MOVES_MS);
      await Bun.sleep(6_000);
      return { beside: await rowsOf(host, words), next: await rowsOf(next, words) };
    };
    const afterTheClear = await post("after-the-clear");
    const heartbeats = await heartbeatsOf(rig.listener, next.id, 2);
    await watch();
    const afterTwoHeartbeats = await post("after-two-heartbeats");
    const seen = {
      role,
      sessions: { before: host.id, next: next.id },
      processes: { first, second },
      claimedBy: claimed?.client_instance_id ?? null,
      wasBesides,
      holders,
      toldAfterMs,
      told: [...new Set(notices().map(({ role: of, holder }) => JSON.stringify({ of, holder })))],
      mostInOneRequest: Math.max(0, ...model.requests.slice(asked).map((each) => noticesOfALostRole(each).filter(({ isQuoted }) => !isQuoted).length)),
      posts: { afterTheClear, afterTwoHeartbeats },
      heartbeatsAfterMs: heartbeats.map((at) => at - clearedAt),
      holderAtTheEnd: (await roles.holder(role)) ?? null,
      registeredBy: await processOf(host.id),
      claims: gate.roleCalls.slice(from).map(({ at, session, path, role: of, status }) => ({ afterMs: at - clearedAt, session, path, of, status })),
    };
    record(join(dir, "role-stays-beside.jsonl"), { at: Date.now(), ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    if (seen.claimedBy !== first) throw new Refusal(`The first terminal did not make the claim: ${said}`);
    if (!wasBesides) throw new Refusal(`The listener never had the session from the second terminal: ${said}`);
    const claim = seen.claims.find(({ session }) => session === next.id);
    if (claim?.status !== 409) throw new Refusal(`The listener did not refuse the first claim after the /clear, so the second terminal's session was not there: ${said}`);
    if (seen.registeredBy === null) throw new Refusal(`The second terminal does not keep the session registered: ${said}`);
    assert(seen.holderAtTheEnd === host.id, `The role does not stay with the session that the second terminal has: ${said}`);
    for (const [when, rows] of Object.entries(seen.posts))
      assert.deepEqual(rows, { beside: 1, next: 0 }, `A post to the role did not come once to the session that has it (${when}): ${said}`);
    assert(
      seen.told.length === 1 && notices().every(({ role: of, holder }) => String(of).endsWith(role) && holder === host.id),
      `The agent after the /clear does not hear once which session has the role: ${said}`
    );
    assert(seen.mostInOneRequest <= 1, `The agent after the /clear hears twice that it lost the role: ${said}`);
    if (heartbeats.length < 2) throw new Refusal(`The listener heard no two heartbeats after the /clear: ${said}`);
  } finally {
    gate.close();
  }
}
