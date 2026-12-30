import { describe, expect, jest, test } from "bun:test";
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { hasUpdateAnswered, markUpdateAnswered } from "@legion/pi-shared/update-answered";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { recordEnvoySession, resolveEnvoySession } from "../src/envoy-session";
import { newestReplayState } from "../src/missed-messages";
import { useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import { standInFetch } from "../test/listener-stand-in";
import { type PiProcess, type ProcessEntry, useSimProcesses } from "../test/process-scope";

useExtensionHarness();

const loadEntry = async (label: string): Promise<ProcessEntry> =>
  (await import(`./envoy.ts?harness-prototype-${label}`)) as ProcessEntry;

const storedOrderOf = (body: unknown): unknown =>
  typeof body === "object" && body !== null && "stored_order" in body
    ? body.stored_order
    : undefined;

const interestWrites = (log: readonly Arrival[]) =>
  log.filter(({ op }) => op === "subscribe" || op === "unsubscribe");

const numbered = (log: readonly Arrival[]) =>
  interestWrites(log).map(({ process, op, order, status, body }) => [
    process,
    op,
    order,
    status,
    storedOrderOf(body),
  ]);

describe("the process seam", () => {
  test("each simulated process keeps its own plugin interface, session records, stale asks and answered updates, apart from the others and from code outside every process", async () => {
    const processes = useSimProcesses(createListenerModel(), await loadEntry("stores"));
    const one = processes.start("one");
    const two = processes.start("two");
    const globals = globalThis as unknown as Record<symbol, unknown>;
    const staleAsks = Symbol.for("legion.pi-envoy.stale-asks-stop.v1");
    const marker = { claimed: new WeakSet(), pending: new Map(), fallback: new Map() };
    one.run(() => {
      envoyPluginInterface().roleClaim.controllerProcess = true;
      recordEnvoySession({
        previousKey: undefined,
        sessionFile: "/sessions/one.jsonl",
        sessionID: "ses_one",
        hostRoster: () => [],
        owner: {},
      });
      markUpdateAnswered("ses_one");
      globals[staleAsks] = marker;
    });
    const read = async () => ({
      controller: envoyPluginInterface().roleClaim.controllerProcess,
      child: await resolveEnvoySession("/sessions/one/child.jsonl", "ses_child"),
      owners:
        (
          globals[Symbol.for("legion.pi-envoy.envoy-session.record-owners")] as
            | { readonly owners: ReadonlyMap<string, object> }
            | undefined
        )?.owners.size ?? 0,
      resolver: globals[Symbol.for("legion.pi-envoy.envoy-session.main-thread")] !== undefined,
      answered: hasUpdateAnswered("ses_one"),
      staleAsks: globals[staleAsks] === marker,
    });

    expect({ one: await one.run(read), two: await two.run(read), outside: await read() }).toEqual({
      one: {
        controller: true,
        child: "ses_one",
        owners: 1,
        resolver: true,
        answered: true,
        staleAsks: true,
      },
      two: {
        controller: false,
        child: "",
        owners: 0,
        resolver: false,
        answered: false,
        staleAsks: false,
      },
      outside: {
        controller: false,
        child: "",
        owners: 0,
        resolver: false,
        answered: false,
        staleAsks: false,
      },
    });
  });

  test("a killed process runs no timer, timeout, frame, entry write or listener answer it was waiting for, while another process runs on", async () => {
    jest.useFakeTimers();
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("kill"));
    const doomed = processes.start("doomed");
    const living = processes.start("living");
    const subject = "notifications.envoy.deliver.ses_kill";
    const ran: string[] = [];
    const entries: unknown[] = [];
    const hosts = [
      await processes.boot(doomed, { sessionID: "ses_kill", entries }),
      await processes.boot(living, { sessionID: "ses_kill", entries }),
    ];
    for (const process of [doomed, living]) {
      const connection = await process.run(() => process.nats.connect({}));
      process.run(() => {
        setTimeout(() => ran.push(`${process.name} timer`), 100);
        AbortSignal.timeout(100).addEventListener("abort", () =>
          ran.push(`${process.name} timeout`)
        );
        void connection
          .subscribe(subject)
          [Symbol.asyncIterator]()
          .next()
          .then(() => ran.push(`${process.name} frame`));
      });
    }
    const held = listener.holdNext(({ process }) => process === "doomed", "before-apply");
    void doomed
      .run(() =>
        fetch("http://envoy.test/v1/interests/subscribe", {
          method: "POST",
          body: JSON.stringify({ session_id: "ses_kill", topics: [], interest_order: 1 }),
        })
      )
      .then(() => ran.push("doomed answer"));
    await turnsUntil("the doomed process's call held", () => processes.held(doomed) === 1);

    await processes.kill(doomed);
    held.release();
    for (const process of [doomed, living]) process.nats.subscription(subject)?.push("frame");
    for (const host of hosts) host.pi.appendEntry("written", host.process.name);
    jest.advanceTimersByTime(100);
    await turnsUntil("the living process's frame", () => ran.includes("living frame"));

    expect({ ran: ran.toSorted(), entries, alive: [doomed.alive(), living.alive()] }).toEqual({
      ran: ["living frame", "living timeout", "living timer"],
      entries: [{ type: "custom", customType: "written", data: "living" }],
      alive: [false, true],
    });
  });

  test("a kill waits until the process runs nothing but the calls the listener holds", async () => {
    const listener = createListenerModel();
    const slow = Promise.withResolvers<void>();
    const processes = useSimProcesses(
      {
        ...listener,
        fetchFor: (process) =>
          standInFetch(async (input, init) => {
            await slow.promise;
            return listener.fetchFor(process)(input, init);
          }),
      },
      await loadEntry("quiet")
    );
    const busy = processes.start("busy");
    const ran: string[] = [];
    void busy
      .run(() => fetch("http://envoy.test/v1/interests/ses_quiet"))
      .then(() => ran.push("answer"));
    let killedYet = false;
    const killing = processes.kill(busy).then(() => {
      killedYet = true;
    });
    for (let step = 0; step < 5; step += 1) await turn();
    const beforeTheAnswer = killedYet;
    slow.resolve();
    await settled("the kill", killing);

    expect({ beforeTheAnswer, ran, alive: busy.alive() }).toEqual({
      beforeTheAnswer: false,
      ran: ["answer"],
      alive: false,
    });
  });
});

describe("a Pi instance in a simulated process", () => {
  useListenerRetryDelay(0);

  test("draws the jitter of its listener retries from that process", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("draw"));
    let draws = 0;
    const process = processes.start("drawing", {
      draw: () => {
        draws += 1;
        return 0.5;
      },
    });
    const failing = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
    const pi = await processes.boot(process, { sessionID: "ses_draw", entries: [] });
    try {
      const starting = pi.handle("session_start");
      await settled("the first registration held", failing.reached);
      failing.fail(503);
      await settled("the session start", starting);

      expect({
        draws,
        subscribes: listener
          .log()
          .filter(({ op }) => op === "subscribe")
          .map(({ status }) => status),
      }).toEqual({ draws: 1, subscribes: [503, 200] });
    } finally {
      await pi.shutdown();
    }
  });
});

describe("prototype rows on Pi", () => {
  test("P4: a resumed controller in a new process whose clock is behind an earlier life's stored order has its first numbered call refused 409, and its next call lands above that order", async () => {
    const sessionID = "ses_p4";
    const stale = "notifications.slack.T00000000.C00000000.mention";
    const listener = createListenerModel();
    listener.seedRow(sessionID, {
      order: 2_000_000,
      topics: [`notifications.agent.${sessionID}`, stale],
    });
    const processes = useSimProcesses(listener, await loadEntry("p4"));
    const process = processes.start("p4", { now: () => 1_000 });
    const entries: unknown[] = [
      { type: "custom", customType: "envoy-replay-state", data: { topics: [] } },
    ];
    const pi = await processes.boot(process, {
      sessionID,
      entries,
      controller: true,
      branch: [{}],
    });
    try {
      await pi.handle("session_start");

      expect({ calls: numbered(listener.log()), row: listener.row(sessionID) }).toEqual({
        calls: [
          ["p4", "unsubscribe", 1_000_000, 409, 2_000_000],
          ["p4", "subscribe", 2_000_001, 200, undefined],
        ],
        row: {
          order: 2_000_001,
          topics: [`notifications.agent.${sessionID}`, stale],
          shortKeys: [],
          writes: 2,
        },
      });
    } finally {
      await pi.shutdown();
    }
  });

  test("P1: a removal held at the listener while a second process of the session writes under a newer order is refused 409 by that write, and a restart after its process is killed reads the shared transcript", async () => {
    const sessionID = "ses_p1";
    const topic = "notifications.team.p1-held-removal";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("p1"));
    const first = processes.start("p1", { now: () => 1_000 });
    const second = processes.start("p2", { now: () => 2_000 });
    const third = processes.start("p3", { now: () => 3_000 });
    const entries: unknown[] = [];
    const one = await processes.boot(first, { sessionID, entries });
    let two: PiProcess | undefined;
    let three: PiProcess | undefined;
    try {
      await one.handle("session_start");
      await one.tool("envoy_subscribe", { topics: [topic] });
      const held = listener.holdNext(
        ({ process, op, topics }) =>
          process === "p1" && op === "unsubscribe" && topics.includes(topic),
        "before-apply"
      );
      const removing = one.tool("envoy_unsubscribe", { topics: [topic] });
      await settled("p1's removal held at the listener", held.reached);
      await until(
        "p1's owed removal saved in the shared transcript",
        () => newestReplayState(entries)?.unfollowed?.includes(topic) === true
      );
      const heldAt = listener.log().length;
      two = await processes.boot(second, { sessionID, entries });
      await two.handle("session_start");
      const releasedAt = listener.log().length;
      held.release();
      const removed = await settled("p1's removal", removing);
      await processes.kill(first);
      const killedAt = listener.log().length;
      const listenerHeldTopicAtKill = listener.row(sessionID)?.topics.includes(topic) ?? false;
      three = await processes.boot(third, { sessionID, entries });
      await three.handle("session_start");
      const log = listener.log();

      expect({
        calls: interestWrites(log).map(({ process, op, order, status, body, topics }) => [
          process,
          op,
          order,
          status,
          storedOrderOf(body),
          topics.includes(topic),
        ]),
        held: log
          .filter((call) => call.held !== undefined)
          .map(({ process, order, held, holdEnd }) => [process, order, held, holdEnd]),
        whileHeld: [...new Set(log.slice(heldAt, releasedAt).map(({ process }) => process))],
        afterKill: [...new Set(log.slice(killedAt).map(({ process }) => process))],
        refused: removed.details.refused,
        listenerHeldTopicAtKill,
      }).toEqual({
        calls: [
          ["p1", "subscribe", 1_000_000, 200, undefined, false],
          ["p1", "subscribe", 1_000_001, 200, undefined, true],
          ["p1", "unsubscribe", 1_000_002, 409, 2_000_001, true],
          ["p2", "unsubscribe", 2_000_000, 200, undefined, true],
          ["p2", "subscribe", 2_000_001, 200, undefined, false],
          ["p3", "subscribe", 3_000_000, 200, undefined, true],
        ],
        held: [["p1", 1_000_002, "before-apply", "released"]],
        whileHeld: ["p2"],
        afterKill: ["p3"],
        refused: [topic],
        listenerHeldTopicAtKill: false,
      });
    } finally {
      await three?.shutdown();
      await two?.shutdown();
    }
  });
});
