import assert from "node:assert/strict";
import { join } from "node:path";
import { asSetup, premise } from "./host-records-codex-code-mode";
import { type CodexHost, marker } from "./host-records-codex-host";
import { threadsThatShow } from "./host-records-codex-pod";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { claimedRole } from "./host-records-role";
import { endHost, type Json, record, Refusal, until } from "./host-records-runtime";

/** The plugin waits 310 s before it tells the agent. */
const TOLD_BY_MS = 420_000;
const TOLD_FROM_MS = 240_000;
const QUIET_MS = 45_000;
const HEARTBEATS_MS = 20_000;
const ARRIVAL_MS = 120_000;
/** One slow or failed answer of the listener says nothing about a role. */
async function answerOf(url: string): Promise<{ status: number; body: Json }> {
  let last: unknown;
  for (let count = 0; count < 6; count += 1) {
    try {
      const answer = await fetch(url, { signal: AbortSignal.timeout(10_000) });
      if (answer.ok || answer.status === 404)
        return { status: answer.status, body: answer.ok ? ((await answer.json()) as Json) : {} };
      last = answer.status;
    } catch (error) {
      last = error;
    }
    await Bun.sleep(2_000);
  }
  throw new Refusal(`The listener gave no answer: ${last}`);
}
/** A session that ended without a word is gone 300 s after its last registration. */
const GONE_BY_MS = 360_000;

/**
 * A session with a role is open in two terminals. In the first one a person types /new. The older session runs on in the second
 * terminal, so it keeps the role, and the agent of the new session is told so once. Then the second terminal ends, and the role comes along.
 */
export async function codexOlderSessionRunsOnElsewhere(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, rig } = scenarios;
  const first = scenarios.host(join(dir, "first"));
  let second: CodexHost | undefined;
  let failed = true;
  const from = Date.now();
  const note = (step: string, value: Json): void =>
    record(join(first.dir, "older-session-runs-on.jsonl"), { at: Date.now(), afterMs: Date.now() - from, step, ...value });
  try {
    premise(first.mode === "no-daemon" && first.podSession === undefined, "This row needs a Codex of its own outside a pod");
    await asSetup(first.start());
    const older = first.id;
    const role = await asSetup(claimedRole(first, relay, rig.listener));
    await asSetup(scenarios.handled(first, marker("before-the-second-terminal")));
    const holder = async (): Promise<string | number | null> => {
      const { status, body } = await answerOf(`${rig.listener}/v1/roles/${role.name}`);
      return status === 200 ? (body.holder ?? null) : status;
    };
    const registered = async (session: string): Promise<Json> => {
      const { status, body } = await answerOf(`${rig.listener}/v1/registry/${session}?view=registration`);
      return { status, by: body.client_instance_id ?? null, lastSeen: body.last_seen ?? null };
    };
    const byTheFirst = (await registered(older)).by;
    premise(byTheFirst, "The listener does not name the process that registered the older session");
    second = scenarios.host(join(dir, "second"), "no-daemon", first);
    second.thread = older;
    await asSetup(second.resume(false));
    const beside = second;
    await asSetup(until("the second terminal's plugin server", () => beside.pluginProcesses().length > 0 ? true : undefined, 60_000));
    await Bun.sleep(HEARTBEATS_MS);
    const servers = (host: CodexHost): number[] => host.pluginProcesses().map(({ pid }) => pid);
    const standing = async (): Promise<Json> => ({
      holder: await holder(), older: await registered(older), servers: { first: servers(first), second: servers(beside) },
    });
    note("both-terminals-on-the-older-session", { older, role: role.name, ...(await asSetup(standing())) });
    premise((await holder()) === older, "The older session lost its role before the /new");
    premise(servers(beside).length > 0, "The second terminal has no plugin server before the /new");

    const newer = await asSetup(first.newSession());
    const leftAt = Date.now();
    note("after-the-new-session", { newer, ...(await standing()) });
    await Bun.sleep(HEARTBEATS_MS);
    const runsOn = await registered(older);
    note("the-older-session-a-while-after", { byTheFirst, runsOn });
    premise(servers(beside).length > 0 && runsOn.status === 200 && runsOn.by && runsOn.by !== byTheFirst,
      `The second terminal did not register the older session, so this row shows nothing: ${JSON.stringify({ byTheFirst, runsOn })}`);
    const inTheNewer = (words: string): string[] =>
      shownRows(first.allRollouts().filter(({ thread }) => thread === newer), words).map(({ text }) => text);
    const lost = (): string[] => inTheNewer(`no longer has the role ${role.name}`);
    const gained = (): string[] => inTheNewer(`Now holding role: ${role.name}`);

    const words = await asSetup(role.send("while-the-older-session-runs"));
    const holders: { afterMs: number; holder: string | number | null; older: unknown }[] = [];
    const look = async (): Promise<void> => {
      const now = { holder: await holder(), older: (await registered(older)).status };
      const last = holders.at(-1);
      if (last?.holder !== now.holder || last.older !== now.older) holders.push({ afterMs: Date.now() - leftAt, ...now });
    };
    let toldAfterMs: number | null = null;
    while (Date.now() - leftAt < TOLD_BY_MS) {
      await look();
      if (lost().length > 0) {
        toldAfterMs = Date.now() - leftAt;
        break;
      }
      await Bun.sleep(5_000);
    }
    await Bun.sleep(QUIET_MS);
    await look();
    const atTheWait = {
      older, newer, role: role.name, toldAfterMs, told: lost(), gained: gained(), holders,
      shownIn: threadsThatShow(first, words), ...(await standing()),
    };
    note("after-the-wait", atTheWait);
    await first.capture("after-the-wait");
    const faults: string[] = [];
    if (atTheWait.shownIn.length !== 1)
      faults.push(`${atTheWait.shownIn.length === 0 ? "LOST" : "DOUBLED"}: the role's message shows ${atTheWait.shownIn.length} times while both sessions run`);
    if (holders.some((each) => each.holder !== older)) faults.push("the older session did not keep the role while it ran on");
    if (atTheWait.told.length !== 1) faults.push(`the new session's agent was told ${atTheWait.told.length} times that the role stays`);
    if (toldAfterMs !== null && toldAfterMs < TOLD_FROM_MS) faults.push(`the new session's agent was told after ${toldAfterMs} ms already`);
    if (atTheWait.shownIn.some((thread) => thread !== older)) faults.push("the role's message shows in the new session");

    await beside.kill();
    const endedAt = Date.now();
    let cameAfterMs: number | null = null;
    while (Date.now() - endedAt < GONE_BY_MS) {
      if ((await holder()) === newer) {
        cameAfterMs = Date.now() - endedAt;
        break;
      }
      await Bun.sleep(5_000);
    }
    const later = await role.send("after-the-older-session-ended");
    await until("the role's later message", () => threadsThatShow(first, later).length > 0 ? true : undefined, ARRIVAL_MS).catch(() => undefined);
    await Bun.sleep(QUIET_MS);
    const atTheEnd = { cameAfterMs, gained: gained(), told: lost(), laterShownIn: threadsThatShow(first, later), firstShownIn: threadsThatShow(first, words), ...(await standing()) };
    note("at-the-end", atTheEnd);
    await first.capture("at-the-end");
    if (cameAfterMs === null) faults.push("the role did not come along after the older session had ended");
    if (atTheEnd.laterShownIn.length !== 1 || atTheEnd.laterShownIn[0] !== newer)
      faults.push(`${atTheEnd.laterShownIn.length === 0 ? "LOST: " : ""}the role's later message does not show once in the new session`);
    if (atTheEnd.firstShownIn.length > 1) faults.push("DOUBLED: the role's first message shows again after the older session had ended");
    if (cameAfterMs !== null && atTheEnd.gained.length !== 1) faults.push(`the agent was told ${atTheEnd.gained.length} times that the role came`);
    if (atTheEnd.told.length > 1) faults.push("the agent was told again that the role stays");
    assert.equal(faults.length, 0, `${faults.join("; ")}: ${JSON.stringify({ atTheWait, atTheEnd })}`);
    failed = false;
  } finally {
    if (second?.active) await second.kill();
    await endHost(first, failed);
  }
}
