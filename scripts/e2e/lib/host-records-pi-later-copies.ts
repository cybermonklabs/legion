import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { watchForRow } from "./host-records-kill-at-the-row";
import {
  AWAY,
  type CopySession,
  correctedWords,
  killedAtTheTake,
  lateWhileDispatchIsAway,
  otherModeAfterTheUpgrade,
  retriedThenStopped,
  retryWithItsOwnKey,
  stoppedWhileAsking,
  type StoppableSession,
} from "./host-records-later-copies";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { jsonl, Refusal, record, rowText, until } from "./host-records-runtime";

function sessionOf(scenarios: PiScenarios, host: PiHost, dir: string): CopySession {
  return {
    relay: scenarios.relay,
    id: host.id,
    dir,
    tag: piTag,
    rows: async (words) => (await scenarios.rows(host, words)).map(rowText),
    restart: () => scenarios.restart(host),
    sql: (statement) => host.dispatchSql(statement),
    capture: (label) => host.capture(label),
    command: {
      marks: [randomUUID(), randomUUID()],
      text: (mark) => scenarios.door.command(mark),
      ran: (mark) => scenarios.door.ran(mark),
    },
  };
}

function piCompaction(host: PiHost): NonNullable<CopySession["compact"]> {
  const text = (mark: string): string => `/compact ${mark}`;
  const starts = new Map<number, number>();
  return {
    text,
    count: async () => {
      starts.set(
        host.placement === "pod" ? host.generation : 0,
        jsonl(await host.file("output")).filter(({ type }) => type === "manual_compaction_start")
          .length
      );
      return [
        [...starts.values()].reduce((sum, count) => sum + count, 0),
        piEntries(await host.journal()).filter(({ type }) => type === "compaction").length,
      ] as const;
    },
    control: async (mark, send) => {
      const from = jsonl(await host.file("output")).length;
      const known = new Set(piEntries(await host.journal()).map(({ id }) => id));
      const requestFrom = host.model.requests.length;
      for (const suffix of ["first", "second"]) {
        const history = piTag(`compact-control-history-${suffix}`);
        await host.prompt(history);
        await until("Pi's control history to finish on the scripted model", async () =>
          host.model.requests.slice(requestFrom).some(
            ({ input }) => JSON.stringify(input.messages).includes(history)
          ) && (await host.state()).settled === true ? true : undefined
        );
      }
      await send();
      const result = await until(
        "Pi's Dispatch /compact control to finish with a real saved compaction",
        async () => {
          const events = jsonl(await host.file("output")).slice(from);
          const ended = events.find(({ type }) => type === "manual_compaction_end");
          if (ended === undefined) return undefined;
          assert.equal(ended.aborted, false, "The Dispatch Pi compaction was aborted");
          assert(ended.result, `The Dispatch Pi compaction did not run: ${JSON.stringify(ended)}`);
          const entry = piEntries(await host.journal()).find(
            ({ type, id }) => type === "compaction" && !known.has(id)
          );
          return entry === undefined ? undefined : { events, entry };
        },
        120_000
      );
      const requests = host.model.requests.slice(requestFrom);
      assert(
        requests.some(({ input }) => JSON.stringify(input.messages).includes(mark)),
        "Pi's Dispatch /compact control sent no marked compaction request to the scripted model"
      );
      record(join(host.dir, "compact-control.jsonl"), { mark, requestFrom, requests, ...result });
    },
  };
}

/** Starts a turn that the model holds, for a Stop. */
function busyTurns(scenarios: PiScenarios, host: PiHost): StoppableSession["works"] {
  return async () => {
    const { busy, turnId } = await scenarios.busyTurn(host);
    const queued = (await host.state()).queued as number;
    return {
      turnId,
      release: () => scenarios.model.release(busy),
      holds: async () => {
        await until("the harness to queue the person's message", async () =>
          (await host.state()).queued > queued ? true : undefined
        );
      },
    };
  };
}

/** With `HOST_RECORDS_STAYS_ON_BASE=1` it runs the released plugin. */
export async function piRetriedThenStopped(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  const stopWatch = scenarios.relay.watchTurns(host.id);
  try {
    await host.start(
      false,
      process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? scenarios.rig.basePlugin : undefined
    );
    await retriedThenStopped({
      ...sessionOf(scenarios, host, dir),
      works: busyTurns(scenarios, host),
    });
  } finally {
    stopWatch();
  }
}

/** With `HOST_RECORDS_STAYS_ON_BASE=1` it runs the released plugin. */
export async function piStoppedWhileAsking(scenarios: PiScenarios, dir: string): Promise<void> {
  const { rig, selection } = scenarios;
  const plugin = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? rig.basePlugin : undefined;
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const host = scenarios.pi(dir);
  host.reachDispatchBy(gate);
  const stopWatch = scenarios.relay.watchTurns(host.id);
  try {
    await host.start(false, plugin);
    await stoppedWhileAsking({
      ...sessionOf(scenarios, host, dir),
      ...(plugin === undefined ? {} : { restart: () => scenarios.changeBuild(host, "base") }),
      gate,
      works: busyTurns(scenarios, host),
    });
  } finally {
    stopWatch();
    gate.close();
  }
}

export async function piOtherModeAfterTheUpgrade(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  const { model, rig } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal(
      "upgrade/other-mode-after-the-upgrade needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const next = process.env.HOST_RECORDS_STAYS_ON_BASE === "1" ? "base" : "head";
  const host = scenarios.pi(dir);
  await host.start(false, rig.basePlugin);
  await otherModeAfterTheUpgrade({
    ...sessionOf(scenarios, host, dir),
    works: busyTurns(scenarios, host),
    holdCommand: (mark) => model.hold(mark),
    releaseCommand: (mark) => model.release(mark),
    upgrade: (between) => scenarios.changeBuild(host, next, async () => between()),
    restart: () => scenarios.changeBuild(host, next),
  });
}

export async function piCorrectedWords(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  await correctedWords({
    ...sessionOf(scenarios, host, dir),
    stopAtTheRow: async (words, send) => {
      const file = host.journalFile();
      assert(file !== undefined, "The session has no journal file");
      const { pid } = await host.state();
      const stopped = await watchForRow({
        file,
        words,
        pid,
        evidence: join(dir, `row-watch-${randomUUID()}`),
      });
      const delivery = await send();
      await stopped();
      return delivery;
    },
    isRecorded: async ({ data }) => {
      const { event_id: eventId } = JSON.parse(data);
      return (await scenarios.records(host, "completion")).some(
        ({ payload }) => payload.identity.eventId === eventId
      );
    },
  });
}

export async function piLateWhileDispatchIsAway(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  for (const state of AWAY) {
    const own = join(dir, state);
    const gate = await openDispatchGate(scenarios.rig, scenarios.selection.placement, own);
    const host = scenarios.pi(own);
    host.reachDispatchBy(gate);
    host.files["agent/config.yml"] =
      "compaction:\n  enabled: false\n  keepRecentTokens: 1\n  methodOrder: [soft]\n";
    await host.start();
    const compact = piCompaction(host);
    const stopWatch = scenarios.relay.watchTurns(host.id);
    await lateWhileDispatchIsAway(
      {
        ...sessionOf(scenarios, host, own),
        gate,
        compact,
        restart: async () => {
          await compact.count();
          await scenarios.restart(host);
        },
        works: async () => {
          const { busy } = await scenarios.busyTurn(host);
          return () => scenarios.model.release(busy);
        },
        records: () => host.stored("records"),
        revive: async (between) => {
          await compact.count();
          await scenarios.restart(host, between);
        },
      },
      state
    ).finally(stopWatch);
  }
}

/** A person asks a session a side question while the program has another session open. */
export async function piSideQuestionWhileAway(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  const { door, relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  await scenarios.take(host, piTag("before-the-switch"));
  const file = (await host.state()).transcript as string;
  assert.notEqual((await host.omp({ type: "new_session" })).cancelled, true);
  const other = (await host.state()).session as string;
  assert.notEqual(other, host.id);
  await until(
    "the other session's registration",
    async () => ((await scenarios.topics(other)).length > 0 ? true : undefined),
    120_000
  );
  const words = piTag("asked-while-away");
  const floor = relay.deliveries.length;
  const { id } = await relay.person(host.id, words, "btw");
  await Bun.sleep(5_000);
  assert(
    !(await host.journal(other)).includes(words),
    "The side question reached the session that it was not sent to"
  );
  assert.notEqual((await host.omp({ type: "switch_session", sessionPath: file })).cancelled, true);
  assert.equal((await host.state()).session, host.id);
  const [card] = await scenarios.shown(host, words);
  assert.equal(card!.card, true, "The side question that came while away is no card");
  const delivery = await relay.settled(host.id, words, floor);
  const asked = (): number =>
    door
      .requests(words)
      .filter(({ input }) => JSON.stringify(input.messages).includes("<btw>")).length;
  scenarios.note(host, "side-question-while-away", { asked: asked(), told: await scenarios.told(host, id) });
  assert.equal(asked(), 0, "The side question that came while away ran beside its card");
  await scenarios.again(host, delivery, words);
  await scenarios.restart(host);
  await relay.done(await relay.redeliver(delivery));
  assert.equal((await scenarios.rows(host, words)).length, 1, "The side question's card came again");
}

export async function piRetryWithItsOwnKey(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  await retryWithItsOwnKey(sessionOf(scenarios, host, dir));
}

export async function piKilledAtTheTake(scenarios: PiScenarios, dir: string): Promise<void> {
  const { rig, selection } = scenarios;
  if (!rig.basePlugin)
    throw new Refusal(
      "upgrade/killed-at-the-take needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  await killedAtTheTake(async (name) => {
    const own = join(dir, name);
    const gate = await openDispatchGate(rig, selection.placement, own);
    const host = scenarios.pi(own);
    host.reachDispatchBy(gate);
    await host.start(false, rig.basePlugin);
    await scenarios.take(host, piTag("before-the-take"));
    return {
      ...sessionOf(scenarios, host, own),
      gate,
      upgrade: (between) => scenarios.changeBuild(host, "head", between),
    };
  }, dir);
}
