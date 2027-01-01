import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type CodexHost, dispatchDatabase, marker } from "./host-records-codex-host";
import { freeze, signal } from "./host-records-codex-process";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { openDispatchGate } from "./host-records-dispatch-gate";
import {
  AWAY,
  type CopySession,
  correctedWords,
  killedAtTheTake,
  lateWhileDispatchIsAway,
  otherModeAfterTheUpgrade,
  retryWithItsOwnKey,
  type Sent,
  type TakenSession,
} from "./host-records-later-copies";
import { command, jsonl, Refusal, until } from "./host-records-runtime";

function sessionOf(scenarios: CodexScenarios, host: CodexHost, dir: string): CopySession {
  return {
    relay: scenarios.relay,
    id: host.id,
    dir,
    tag: marker,
    rows: async (words) => {
      await host.idle();
      return host.shown(words).map(({ text }) => text);
    },
    restart: async () => {
      await host.kill();
      await host.resume();
    },
    sql: async (statement) =>
      jsonl(
        await command(
          ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", statement],
          undefined,
          dispatchDatabase(scenarios.rig)
        )
      ),
    capture: (label) => host.capture(label),
  };
}

export async function codexOtherModeAfterTheUpgrade(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { base, head } = scenarios.install;
  if (base === undefined)
    throw new Refusal("upgrade/other-mode-after-the-upgrade requires --base <40-hex commit>");
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? base : head;
  const host = scenarios.host(join(dir, "upgraded"));
  await host.start(base);
  await otherModeAfterTheUpgrade({
    ...sessionOf(scenarios, host, host.dir),
    upgrade: async (between) => {
      await host.kill();
      between();
      await host.installPlugin(next, "upgrade");
      await host.resume();
      await host.idle();
    },
  });
}

export async function codexCorrectedWords(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = await scenarios.started(dir);
  await correctedWords({
    ...sessionOf(scenarios, host, host.dir),
    stopAtTheRow: async (words, send) => {
      const codex = await host.freezeEngine();
      const delivery = await send();
      await host.queues.ended(await host.queues.next(words));
      for (const { pid } of host.pluginProcesses()) await freeze(pid);
      signal(codex, "SIGCONT");
      await scenarios.shown(host, words);
      return delivery;
    },
    isRecorded: async ({ data }) => {
      const { event_id: eventId } = JSON.parse(data);
      return host
        .records()
        .some(({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId);
    },
  });
}

export async function codexLateWhileDispatchIsAway(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  for (const state of AWAY) {
    const own = join(dir, state);
    const gate = await openDispatchGate(scenarios.rig, "local", own);
    const host = scenarios.host(own);
    host.reachDispatchBy(gate);
    await host.start();
    await lateWhileDispatchIsAway(
      {
        ...sessionOf(scenarios, host, own),
        rows: async (words) => host.shown(words).map(({ text }) => text),
        gate,
        works: async () => {
          const busy = marker("works");
          scenarios.model.hold(busy);
          await host.type(busy);
          await until("the held turn to reach the model", () =>
            scenarios.model.requests.some(({ latest }) => latest.includes(busy)) ? true : undefined
          );
          return () => scenarios.model.release(busy);
        },
        records: async () => JSON.stringify(host.records()),
        revive: async (between) => {
          await host.kill();
          await between();
          await host.resume();
        },
      },
      state
    );
  }
}

export async function codexRetryWithItsOwnKey(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const host = await scenarios.started(dir);
  await retryWithItsOwnKey(sessionOf(scenarios, host, host.dir));
}

/** Stops the hook that hands a tool's result to the plugin as it starts, and stops Codex once it has written the hook's input. */
export async function freezeAtTheHook(host: CodexHost): Promise<void> {
  const engine = host.engine();
  const hooks = (): number[] =>
    readdirSync("/proc")
      .filter((name) => /^\d+$/.test(name))
      .map(Number)
      .filter((pid) => {
        try {
          return (
            readFileSync(`/proc/${pid}/cmdline`, "utf8").includes("codex-tool-hook.js") &&
            readFileSync(`/proc/${pid}/environ`, "utf8").includes(host.stateDir)
          );
        } catch {
          return false;
        }
      });
  const end = Date.now() + 60_000;
  let found: number[] = [];
  while (found.length === 0) {
    assert(Date.now() < end, "The hook of the tool did not start");
    found = hooks();
    if (found.length === 0) await Bun.sleep(1);
  }
  for (const pid of found) signal(pid, "SIGSTOP");
  await Bun.sleep(300);
  for (const pid of hooks()) signal(pid, "SIGSTOP");
  await freeze(engine);
  for (const pid of hooks()) signal(pid, "SIGCONT");
}

/** A session on the released build for `killedAtTheTake`, with what that build notes of a person's message. */
async function takenSession(
  scenarios: CodexScenarios,
  dir: string,
  schedule: string,
  isByTheHook: boolean
): Promise<TakenSession> {
  const { base, head } = scenarios.install;
  if (base === undefined) throw new Refusal(`${schedule} requires --base <40-hex commit>`);
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? base : head;
  const gate = await openDispatchGate(scenarios.rig, "local", dir);
  const host = scenarios.host(dir);
  host.reachDispatchBy(gate);
  await host.start(base);
  const turns = join(host.stateDir, "turns", encodeURIComponent(host.id));
  const note = (messageId: string): string =>
    join(`${turns}.taken`, `${encodeURIComponent(messageId)}.taken`);
  const { relay } = scenarios;
  const take = async (words: string, mode: "steer" | "aside"): Promise<Sent> => {
    await scenarios.busyWithTool(host, 8);
    const floor = relay.deliveries.length;
    const { id } = await relay.person(host.id, words, mode);
    const delivery = await relay.delivery(host.id, words, floor);
    await freezeAtTheHook(host);
    await until("the hook to note the message that it printed", () =>
      existsSync(note(id)) ? true : undefined
    );
    assert.equal(host.shown(words).length, 0, "Codex wrote the line before the kill");
    return { id, delivery };
  };
  return {
    ...sessionOf(scenarios, host, dir),
    gate,
    ...(isByTheHook ? { take } : {}),
    notes: (messageId) => ({
      taken: existsSync(note(messageId)),
      handled:
        existsSync(`${turns}.json`) &&
        readFileSync(`${turns}.json`, "utf8").includes(`${messageId}#1`),
    }),
    upgrade: async (between) => {
      await host.kill();
      await between();
      await host.installPlugin(next, "upgrade");
      await host.resume();
    },
  };
}

export async function codexKilledAtTheTake(scenarios: CodexScenarios, dir: string): Promise<void> {
  await killedAtTheTake(
    (name) => takenSession(scenarios, join(dir, name), "upgrade/killed-at-the-take", false),
    dir
  );
}

/** The kill falls after the hook has printed the message and noted it, and before Codex writes its line. */
export async function codexKilledAfterTheHook(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  await killedAtTheTake(
    (name) => takenSession(scenarios, join(dir, name), "upgrade/killed-after-the-hook", true),
    dir
  );
}
