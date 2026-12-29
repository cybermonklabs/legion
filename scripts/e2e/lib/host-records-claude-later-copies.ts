import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { handled, restart, tag } from "./host-records-claude-handled";
import { freeze, owned } from "./host-records-codex-process";
import { openDispatchGate } from "./host-records-dispatch-gate";
import type { Host } from "./host-records-host";
import {
  AWAY,
  type CopySession,
  correctedWords,
  killedAtTheTake,
  lateWhileDispatchIsAway,
  otherModeAfterTheUpgrade,
  retryWithItsOwnKey,
} from "./host-records-later-copies";
import { hostRecords, matching, Refusal, rowText } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const HANDED_OVER_MS = 3_000;
const COMMAND = "hr-later";

/** A host with a command of its own for each of two marks, before its first start, and the session that the schedules drive. */
function opened(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): { readonly host: Host; readonly session: CopySession } {
  const { model, relay } = scenarios;
  const host = scenarios.host(dir, isAtTerminal);
  const marks = [randomUUID(), randomUUID()] as const;
  for (const mark of marks)
    host.files[`config/commands/${COMMAND}-${mark}.md`] =
      `---\ndescription: A command of the later-copies proof.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
  const session: CopySession = {
    relay,
    id: host.id,
    dir,
    tag,
    rows: async (words) => matching(await host.stored("transcript"), host.id, words).map(rowText),
    restart: async () => {
      await restart(host);
      await handled(scenarios, host, "after-the-restart");
    },
    sql: (statement) => host.dispatchSql(statement),
    capture: (label) => host.capture(label),
    command: { marks, text: (mark) => `/${COMMAND}-${mark}`, ran: (mark) => model.ran(mark) },
  };
  return { host, session };
}

export async function claudeOtherModeAfterTheUpgrade(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { model, relay, rig } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal("upgrade/other-mode-after-the-upgrade requires --base <40-hex commit>");
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? "base" : "head";
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start(false, rig.basePlugin);
  await otherModeAfterTheUpgrade({
    ...session,
    works: async () => {
      const busy = await startBusyTurn(scenarios, host);
      const turn = await relay.heldTurn(host);
      return { turnId: turn.frame.turnId, release: () => model.release(busy) };
    },
    holdCommand: (mark) => model.hold(mark),
    releaseCommand: (mark) => model.release(mark),
    upgrade: (between) => scenarios.changeBuild(host, next, async () => between()),
    restart: () => scenarios.changeBuild(host, next),
  });
}

export async function claudeCorrectedWords(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start();
  await correctedWords({
    ...session,
    stopAtTheRow: async (words, send) => {
      const busy = await startBusyTurn(scenarios, host);
      const delivery = await send();
      await Bun.sleep(HANDED_OVER_MS);
      const plugins = owned((environment) =>
        environment.includes(`HOST_RECORDS_RUN=${host.run}`)
      ).filter(({ argv }) => argv[1]?.endsWith("envoy-channel.js"));
      assert.equal(plugins.length, 1, "The session has not one plugin process");
      await freeze(plugins[0]!.pid);
      scenarios.model.release(busy);
      await scenarios.shown(host, words);
      return delivery;
    },
    isRecorded: async ({ data }) => {
      const { event_id: eventId } = JSON.parse(data);
      return hostRecords(await host.stored("records")).some(
        ({ kind, payload }) => kind === "completion" && payload.identity.eventId === eventId
      );
    },
  });
}

export async function claudeLateWhileDispatchIsAway(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { rig, selection } = scenarios;
  for (const state of AWAY) {
    const own = join(dir, state);
    const gate = await openDispatchGate(rig, selection.placement, own);
    const { host, session } = opened(scenarios, own, isAtTerminal);
    host.reachDispatchBy(gate);
    await host.start();
    await handled(scenarios, host, "before-the-late-one");
    await lateWhileDispatchIsAway(
      {
        ...session,
        gate,
        works: async () => {
          const busy = await startBusyTurn(scenarios, host);
          return () => scenarios.model.release(busy);
        },
        records: () => host.stored("records"),
        revive: (between) => restart(host, between),
      },
      state
    );
  }
}

export async function claudeRetryWithItsOwnKey(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { host, session } = opened(scenarios, dir, isAtTerminal);
  await host.start();
  await retryWithItsOwnKey(session);
}

export async function claudeKilledAtTheTake(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  const { rig, selection } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal("upgrade/killed-at-the-take requires --base <40-hex commit>");
  await killedAtTheTake(async (name) => {
    const own = join(dir, name);
    const gate = await openDispatchGate(rig, selection.placement, own);
    const { host, session } = opened(scenarios, own, isAtTerminal);
    host.reachDispatchBy(gate);
    await host.start(false, rig.basePlugin);
    return {
      ...session,
      gate,
      restart: () => scenarios.changeBuild(host, "head"),
      upgrade: (between) => scenarios.changeBuild(host, "head", between),
    };
  }, dir);
}
