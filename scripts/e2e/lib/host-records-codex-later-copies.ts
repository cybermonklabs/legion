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

export async function codexKilledAtTheTake(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { base, head } = scenarios.install;
  if (base === undefined)
    throw new Refusal("upgrade/killed-at-the-take requires --base <40-hex commit>");
  await killedAtTheTake(async (name) => {
    const own = join(dir, name);
    const gate = await openDispatchGate(scenarios.rig, "local", own);
    const host = scenarios.host(own);
    host.reachDispatchBy(gate);
    await host.start(base);
    return {
      ...sessionOf(scenarios, host, own),
      gate,
      upgrade: async (between) => {
        await host.kill();
        await between();
        await host.installPlugin(head, "upgrade");
        await host.resume();
      },
    };
  }, dir);
}
