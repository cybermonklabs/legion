import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { PLUGIN_DIR_DATA, sessionAfterClear } from "./host-records-claude-sessions";
import type { Host } from "./host-records-host";
import { ListenerGate } from "./host-records-listener-gate";
import { type MovingSession, Roles, soon } from "./host-records-role-moves";
import { heartbeatsOf, noticesOfALostRole, type OpenSession, roleTaken } from "./host-records-role-taken";
import { type Json, matching, record, Refusal } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const MOVES_MS = 120_000;
/** How long a post may take to show in a terminal: a session looks for its link once a minute, and the listener sends a copy again every 30 s. */
const SHOWN_MS = 120_000;
/** Whether the packed plugin tells an agent that its session has lost a role. */
const tellsALoss = (plugin: string): boolean =>
  readdirSync(plugin, { recursive: true })
    .map(String)
    .filter((name) => /\.[cm]?js$/.test(name) && !name.includes("node_modules"))
    .some((name) => readFileSync(join(plugin, name), "utf8").includes("This session no longer has the role"));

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
    // The claim after the `/clear` waits here until the second terminal has registered the session. The plugin gives the listener five seconds to answer.
    gate.hold("takes");
    const meeting = (async (): Promise<boolean> => {
      const isAsked = await soon(() => gate.roleCalls.slice(from).some(({ path }) => path.startsWith("/v1/roles/set")), MOVES_MS);
      const isThere = isAsked && (await soon(isBesides, 4_000));
      gate.letGo();
      return isThere;
    })();
    void meeting.catch(() => undefined);
    const next = await sessionAfterClear(scenarios, host);
    const wasThere = await meeting;
    const clearedAt = Date.now();
    const holders: Json[] = [];
    const watch = async (): Promise<void> => {
      const { holder = null, client_instance_id: by = null } = (await answerOf(`/v1/roles/${role}`)) ?? {};
      const last = holders.at(-1);
      if (last?.holder !== holder || last?.by !== by) holders.push({ afterMs: Date.now() - clearedAt, holder, by });
    };
    const notices = (): Json[] => model.requests.slice(asked).flatMap((each) => noticesOfALostRole(each));
    const isToldHere = tellsALoss(rig.plugin);
    const isTold = await soon(async () => {
      await watch();
      return notices().length > 0;
    }, isToldHere ? MOVES_MS : 10_000);
    const toldAfterMs = isTold ? Date.now() - clearedAt : null;
    const sent: { when: string; words: string; floor: number }[] = [];
    const copiesOf = ({ words, floor }: { words: string; floor: number }): Json[] =>
      relay.deliveries.slice(floor).filter(({ data }) => String(data).includes(words));
    const shown = async (words: string): Promise<{ beside: number; next: number }> => ({
      beside: await rowsOf(host, words),
      next: await rowsOf(next, words),
    });
    const post = async (when: string, send: () => Promise<string>): Promise<{ shownAfterMs: number | null; sentTo: string[]; answers: string[]; beside: number; next: number }> => {
      const floor = relay.deliveries.length;
      const each = { when, words: await send(), floor };
      sent.push(each);
      const sentAt = Date.now();
      const isThere = await soon(async () => {
        const rows = await shown(each.words);
        return rows.beside + rows.next > 0;
      }, SHOWN_MS);
      const shownAfterMs = isThere ? Date.now() - sentAt : null;
      await Bun.sleep(6_000);
      const copies = copiesOf(each);
      return {
        shownAfterMs,
        sentTo: [...new Set(copies.map(({ session }) => String(session)))],
        answers: copies.flatMap((copy) => relay.answers(copy)).map(({ data }) => String(data).slice(0, 120)),
        ...(await shown(each.words)),
      };
    };
    // Other mail for the older session, which only the second terminal has now.
    const directly = await post("sent-directly", async () => {
      const words = `HOST-RECORDS-sent-directly-${randomUUID()}`;
      await relay.publish(host.id, words);
      return words;
    });
    const afterTheClear = await post("after-the-clear", () => roles.post(role, "after-the-clear"));
    const heartbeats = await heartbeatsOf(rig.listener, next.id, 2);
    await watch();
    const afterTwoHeartbeats = await post("after-two-heartbeats", () => roles.post(role, "after-two-heartbeats"));
    const seen = {
      role,
      sessions: { before: host.id, next: next.id },
      processes: { first, second },
      claimedBy: claimed?.client_instance_id ?? null,
      wasBesides,
      wasThere,
      holders,
      isToldHere,
      toldAfterMs,
      told: [...new Set(notices().map(({ role: of, holder }) => JSON.stringify({ of, holder })))],
      mostInOneRequest: Math.max(0, ...model.requests.slice(asked).map((each) => noticesOfALostRole(each).filter(({ isQuoted }) => !isQuoted).length)),
      posts: { directly, afterTheClear, afterTwoHeartbeats },
      heartbeatsAfterMs: heartbeats.map((at) => at - clearedAt),
      holderAtTheEnd: (await roles.holder(role)) ?? null,
      registeredBy: await processOf(host.id),
      claims: gate.roleCalls.slice(from).map(({ at, session, path, role: of, status }) => ({ afterMs: at - clearedAt, session, path, of, status })),
    };
    record(join(dir, "role-stays-beside.jsonl"), { at: Date.now(), ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    const isShown = Object.values(seen.posts).every(({ beside: rows }) => rows === 1);
    let later: Json | null = null;
    if (!isShown) {
      // The second terminal does not show each of them. They may still come once it starts again, or once the first one is closed.
      const now = async (): Promise<Json> => Object.fromEntries(await Promise.all(sent.map(async ({ when, words }) => [when, await shown(words)] as const)));
      const startsAgain = async (): Promise<Json> => {
        await beside.kill();
        await beside.start(true, rig.plugin, false);
        // The listener sends a copy again a minute after a process took it and gave no answer.
        await soon(async () => Object.values(await now()).every(({ beside: rows }) => rows > 0), MOVES_MS);
        await Bun.sleep(6_000);
        return now();
      };
      const onceItStartedAgain = await startsAgain();
      await beside.capture("started-again");
      await host.kill();
      const onceTheFirstIsClosed = await startsAgain();
      await beside.capture("alone");
      later = {
        onceItStartedAgain,
        onceTheFirstIsClosed,
        answers: sent.map((each) =>
          copiesOf(each).map((copy) => ({ afterMs: copy.at - clearedAt, said: relay.answers(copy).map(({ data }) => String(data).slice(0, 60)) }))
        ),
      };
      record(join(dir, "role-post-not-shown.jsonl"), { at: Date.now(), ...later });
    }
    if (seen.claimedBy !== first) throw new Refusal(`The first terminal did not make the claim: ${said}`);
    if (!wasBesides) throw new Refusal(`The listener never had the session from the second terminal: ${said}`);
    const claim = seen.claims.find(({ session, path }) => session === next.id && path.startsWith("/v1/roles/set"));
    if (claim?.status !== 409) throw new Refusal(`The listener did not refuse the first claim after the /clear, so the second terminal's session was not there: ${said}`);
    if (seen.registeredBy === null) throw new Refusal(`The second terminal does not keep the session registered: ${said}`);
    assert(seen.holderAtTheEnd === host.id, `The role does not stay with the session that the second terminal has: ${said}`);
    for (const [when, { sentTo, next: rows }] of Object.entries(seen.posts))
      assert.deepEqual({ sentTo, rows }, { sentTo: [host.id], rows: 0 }, `A post to the role does not go to the session that has it alone (${when}): ${said}`);
    assert(
      seen.told.length === (isToldHere ? 1 : 0) && notices().every(({ role: of, holder }) => String(of).endsWith(role) && holder === host.id),
      `The agent after the /clear does not hear once which session has the role: ${said}`
    );
    assert(seen.mostInOneRequest <= 1, `The agent after the /clear hears twice that it lost the role: ${said}`);
    if (heartbeats.length < 2) throw new Refusal(`The listener heard no two heartbeats after the /clear: ${said}`);
    assert(isShown, `A message does not show once in the terminal whose session has it: ${JSON.stringify(later)} ${said}`);
  } finally {
    gate.close();
  }
}
