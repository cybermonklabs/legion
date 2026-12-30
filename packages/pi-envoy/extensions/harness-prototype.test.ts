import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  type Scheduler,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler";
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { hasUpdateAnswered, markUpdateAnswered } from "@legion/pi-shared/update-answered";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { recordEnvoySession, resolveEnvoySession } from "../src/envoy-session";
import { newestReplayState } from "../src/missed-messages";
import { useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import { standInFetch } from "../test/listener-stand-in";
import { type PiHost, type ProcessEntry, useSimProcesses } from "../test/process-scope";

mockScheduledFileSystem();

useExtensionHarness();

const scratch = temporaryDirectories("scheduler-pi-session");

const loadEntry = async (label: string): Promise<ProcessEntry> =>
  (await import(`./envoy.ts?harness-prototype-${label}`)) as ProcessEntry;

const order = (clockMs: number): number => (VIRTUAL_EPOCH + clockMs) * 1_000;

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

const refusal = (act: () => unknown): string => {
  try {
    act();
    return "accepted";
  } catch (error) {
    return String(error);
  }
};

async function takeDueTimers(scheduler: Scheduler, process: string): Promise<string[]> {
  const fired: string[] = [];
  for (;;) {
    const due = scheduler
      .choices()
      .find((choice) => choice.kind === "timer" && choice.process === process);
    if (due === undefined) return fired;
    fired.push(due.what);
    await scheduler.take(due.id);
  }
}

describe("the process seam", () => {
  test("each simulated process keeps its own plugin interface, session records, stale asks and answered updates, apart from the others and from code outside every process", async () => {
    const processes = useSimProcesses(createListenerModel(), await loadEntry("stores"), {
      seed: 1,
    });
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
    const { scheduler } = processes;

    expect({
      one: await scheduler.settled("one's reads", one.run(read)),
      two: await scheduler.settled("two's reads", two.run(read)),
      outside: await read(),
    }).toEqual({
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
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("kill"), { seed: 2 });
    const { scheduler } = processes;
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
      const connection = await scheduler.settled(
        `${process.name}'s dial`,
        process.run(() => process.nats.connect({}))
      );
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
    scheduler.hold(({ process }) => process === "doomed", "before-apply");
    void doomed
      .run(() =>
        fetch("http://envoy.test/v1/interests/subscribe", {
          method: "POST",
          body: JSON.stringify({ session_id: "ses_kill", topics: [], interest_order: 1 }),
        })
      )
      .then(() => ran.push("doomed answer"));
    await scheduler.settle();

    processes.kill(doomed);
    await scheduler.take("call:doomed:0:release");
    for (const process of [doomed, living]) process.nats.subscription(subject)?.push("frame");
    for (const host of hosts) host.pi.appendEntry("written", host.process.name);
    await scheduler.advance(100);
    for (;;) {
      const next = scheduler.choices().find(({ kind }) => kind === "frame" || kind === "timer");
      if (next === undefined) break;
      await scheduler.take(next.id);
    }

    expect({ ran: ran.toSorted(), entries, alive: [doomed.alive(), living.alive()] }).toEqual({
      ran: ["living frame", "living timeout", "living timer"],
      entries: [{ type: "custom", customType: "written", data: "living" }],
      alive: [false, true],
    });
  });

  test("a kill while the process still waits on a call the listener does not hold is refused, and is taken once the call has answered and the scheduler has settled", async () => {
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
      await loadEntry("quiet"),
      { seed: 3 }
    );
    const busy = processes.start("busy");
    const ran: string[] = [];
    void busy
      .run(() => fetch("http://envoy.test/v1/interests/ses_quiet"))
      .then(() => ran.push("answer"));
    const whileWaiting = refusal(() => processes.kill(busy));
    slow.resolve();
    await processes.scheduler.settle();
    processes.kill(busy);

    expect({ whileWaiting, ran, alive: busy.alive() }).toEqual({
      whileWaiting:
        "Error: the scheduler refuses to kill busy: it is not quiescent, since busy ran after the last settle",
      ran: ["answer"],
      alive: false,
    });
  });
});

describe("a Pi instance in a simulated process", () => {
  useListenerRetryDelay(0);

  test("draws the jitter of its listener retries from that process, and waits out the retry on virtual time", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("draw"), { seed: 4 });
    const { scheduler } = processes;
    let draws = 0;
    const process = processes.start("drawing", {
      draw: () => {
        draws += 1;
        return 0.5;
      },
    });
    scheduler.hold(({ op }) => op === "subscribe", "before-apply");
    const pi = await processes.boot(process, { sessionID: "ses_draw", entries: [] });
    try {
      const { outcome: starting } = await scheduler.inject("drawing:session_start", () =>
        pi.handle("session_start")
      );
      const failed = scheduler.choices().find(({ id }) => id.endsWith(":fail"));
      await scheduler.take(failed?.id ?? "no held subscribe");
      const retried = scheduler.choices().map(({ id }) => id);
      await scheduler.drive(
        "the session start",
        starting,
        ({ id, kind }) => kind === "timer" || kind === "advance" || id.endsWith(":release")
      );

      expect({
        draws,
        retried: retried.filter((id) => !id.startsWith("kill:")),
        taken: scheduler
          .schedule()
          .taken.map((id) => id.replace(/^(call|timer):([^:]+):\d+/, "$1:$2:n")),
        subscribes: listener
          .log()
          .filter(({ op }) => op === "subscribe")
          .map(({ status }) => status),
      }).toEqual({
        draws: 1,
        retried: ["advance:1"],
        taken: [
          "drawing:session_start",
          "call:drawing:n:fail",
          "advance:1",
          "timer:drawing:n",
          "call:drawing:n:release",
        ],
        subscribes: [503, 200],
      });
    } finally {
      await scheduler.settled("the shutdown", pi.shutdown());
    }
  });

  test("a heartbeat fires once virtual time passes the heartbeat interval, and not before", async () => {
    const sessionID = "ses_beat";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("beat"), { seed: 6 });
    const { scheduler } = processes;
    const process = processes.start("beat", { offset: 1_000 });
    const pi = await processes.boot(process, { sessionID, entries: [] });
    try {
      const { outcome } = await scheduler.inject("beat:session_start", () =>
        pi.handle("session_start")
      );
      await scheduler.settled("the session start", outcome);
      const registered = listener.log().length;
      await scheduler.advance(DEFAULT_HEARTBEAT_MS - 1);
      const beforeTheInterval = await takeDueTimers(scheduler, "beat");
      const callsBefore = listener.log().slice(registered);
      await scheduler.advance(1);
      const atTheInterval = await takeDueTimers(scheduler, "beat");
      const callsAfter = listener.log().slice(registered);

      expect({
        registration: numbered(listener.log().slice(0, registered)),
        beforeTheInterval: beforeTheInterval.filter((what) =>
          what.startsWith("context.setInterval")
        ),
        callsBefore,
        atTheInterval: atTheInterval.filter((what) => what.startsWith("context.setInterval")),
        callsAfter: numbered(callsAfter),
      }).toEqual({
        registration: [["beat", "subscribe", order(1_000), 200, undefined]],
        beforeTheInterval: [],
        callsBefore: [],
        atTheInterval: [`context.setInterval due at ${DEFAULT_HEARTBEAT_MS}`],
        callsAfter: [["beat", "subscribe", order(1_000), 200, undefined]],
      });
    } finally {
      await scheduler.settled("the shutdown", pi.shutdown());
    }
  });

  test("Dispatch removal frames and reconnect statuses wait for their scheduler choices, a clock lag reaches the process clock, and a visit from A to B and back reaches the listener for B and then A", async () => {
    const sessionID = "ses_events_a";
    const topic = "notifications.dispatch.issue.INFRA-10.>";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("events"), { seed: 9 });
    const { scheduler } = processes;
    const process = processes.start("events", { offset: 1_000 });
    const entries: unknown[] = [];
    const host = await processes.boot(process, { sessionID, entries });
    try {
      await scheduler.settled("the session start", host.handle("session_start"));
      await scheduler.settled("the follow", host.tool("envoy_subscribe", { topics: [topic] }));
      const followed = await scheduler.settled("the followed topics", host.followed());
      const beforeFrame = listener.log().length;
      await scheduler.inject("events:dispatch-removal", () =>
        host.dispatchRemoval("INFRA-10", topic)
      );
      const queued = listener.log().length === beforeFrame;
      const frame = scheduler.choices().find(({ kind }) => kind === "frame");
      await scheduler.take(frame?.id ?? "no queued removal frame");
      const removed = await scheduler.settled("the followed topics after removal", host.followed());
      const beforeReconnect = listener.log().length;
      await scheduler.inject("events:reconnect", host.reconnect);
      const status = scheduler.choices().find(({ kind }) => kind === "frame");
      await scheduler.take(status?.id ?? "no queued reconnect");
      const reconnectWrites = interestWrites(listener.log().slice(beforeReconnect));
      await scheduler.lag(process, 60_000);
      const clock = process.run(() => Date.now());
      const away = await scheduler.inject("events:visit-b", () =>
        host.visit("ses_events_b", "new")
      );
      await scheduler.settled("the visit to B", away.outcome);
      const back = await scheduler.inject("events:visit-a", () => host.visit(sessionID, "resume"));
      await scheduler.settled("the return to A", back.outcome);

      expect({
        followed: followed.includes(topic),
        queued,
        removed: removed.includes(topic),
        rowRemoved: listener.row(sessionID)?.topics.includes(topic),
        reconnect: reconnectWrites.map(({ op, process }) => [process, op]),
        clock,
        visitedB: listener.log().some(({ session }) => session === "ses_events_b"),
        returnedA: listener.log().at(-1)?.session,
      }).toEqual({
        followed: true,
        queued: true,
        removed: false,
        rowRemoved: false,
        reconnect: [["events", "subscribe"]],
        clock: VIRTUAL_EPOCH + 60_000,
        visitedB: true,
        returnedA: sessionID,
      });
    } finally {
      await scheduler.settled("the shutdown", host.shutdown());
    }
  });

  test("a task subagent follows and unsubscribes through the parent's process scope, without registering its own session", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("subagent"), { seed: 10 });
    const { scheduler } = processes;
    const process = processes.start("parent");
    const directory = scratch();
    const parentFile = join(directory, "2026-09-23T00-00-00-000Z_ses_parent.jsonl");
    const childDirectory = parentFile.slice(0, -".jsonl".length);
    mkdirSync(childDirectory);
    writeFileSync(parentFile, "");
    const childFile = join(childDirectory, "Scout.jsonl");
    writeFileSync(childFile, "");
    const parent = await processes.boot(process, {
      sessionID: "ses_parent",
      sessionFile: parentFile,
      entries: [],
    });
    const child = await processes.boot(process, {
      sessionID: "ses_child",
      sessionFile: childFile,
      entries: [],
    });
    const topic = "notifications.team.scheduler-child";
    try {
      const onTheClock = ({ kind }: { readonly kind: string }) =>
        kind === "timer" || kind === "advance";
      await scheduler.drive("the parent start", parent.handle("session_start"), onTheClock);
      const started = await scheduler.inject("parent:child-start", () =>
        child.handle("session_start")
      );
      await scheduler.drive("the child start", started.outcome, onTheClock);
      const following = await scheduler.inject("parent:child-follow", () =>
        child.tool("envoy_subscribe", { topics: [topic] })
      );
      await scheduler.drive("the child's follow", following.outcome, onTheClock);
      const registered = listener.row("ses_parent")?.topics.includes(topic);
      const removing = await scheduler.inject("parent:child-unfollow", () =>
        child.tool("envoy_unsubscribe", { topics: [topic] })
      );
      await scheduler.drive("the child's removal", removing.outcome, onTheClock);

      expect({
        registered,
        removed: listener.row("ses_parent")?.topics.includes(topic),
        childRegistered: listener.row("ses_child"),
        sessions: [...new Set(interestWrites(listener.log()).map(({ session }) => session))],
        numbered: interestWrites(listener.log()).every(
          ({ process: name, order: number }) => name === "parent" && number >= order(0)
        ),
      }).toEqual({
        registered: true,
        removed: false,
        childRegistered: undefined,
        sessions: ["ses_parent"],
        numbered: true,
      });
    } finally {
      await scheduler.settled("the child shutdown", child.shutdown());
      await scheduler.settled("the parent shutdown", parent.shutdown());
    }
  });
});

describe("prototype rows on Pi", () => {
  test("P4: a resumed controller in a new process whose clock is behind an earlier life's stored order has its first numbered call refused 409, and its next call lands above that order", async () => {
    const sessionID = "ses_p4";
    const stale = "notifications.slack.T00000000.C00000000.mention";
    const listener = createListenerModel();
    listener.seedRow(sessionID, {
      order: order(2_000),
      topics: [`notifications.agent.${sessionID}`, stale],
    });
    const processes = useSimProcesses(listener, await loadEntry("p4"), { seed: 7 });
    const { scheduler } = processes;
    const process = processes.start("p4", { offset: 1_000 });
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
      const { outcome } = await scheduler.inject("p4:session_start", () =>
        pi.handle("session_start")
      );
      await scheduler.settled("p4's session start", outcome);

      expect({ calls: numbered(listener.log()), row: listener.row(sessionID) }).toEqual({
        calls: [
          ["p4", "unsubscribe", order(1_000), 409, order(2_000)],
          ["p4", "subscribe", order(2_000) + 1, 200, undefined],
        ],
        row: {
          order: order(2_000) + 1,
          topics: [`notifications.agent.${sessionID}`, stale],
          shortKeys: [],
          writes: 2,
        },
      });
    } finally {
      await scheduler.settled("p4's shutdown", pi.shutdown());
    }
  });

  test("P1: a removal held at the listener while a second process of the session writes under a newer order is refused 409 by that write, and a restart after its process is killed reads the shared transcript", async () => {
    const sessionID = "ses_p1";
    const topic = "notifications.team.p1-held-removal";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("p1"), { seed: 8 });
    const { scheduler } = processes;
    const first = processes.start("p1", { offset: 1_000 });
    const second = processes.start("p2", { offset: 2_000 });
    const third = processes.start("p3", { offset: 3_000 });
    scheduler.hold(
      ({ process, op, topics }) =>
        process === "p1" && op === "unsubscribe" && topics.includes(topic),
      "before-apply"
    );
    const entries: unknown[] = [];
    const one = await processes.boot(first, { sessionID, entries });
    let two: PiHost | undefined;
    let three: PiHost | undefined;
    try {
      const started = await scheduler.inject("p1:session_start", () => one.handle("session_start"));
      await scheduler.settled("p1's session start", started.outcome);
      const followed = await scheduler.inject("p1:follow", () =>
        one.tool("envoy_subscribe", { topics: [topic] })
      );
      await scheduler.settled("p1's follow", followed.outcome);
      const { outcome: removing } = await scheduler.inject("p1:unfollow", () =>
        one.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const owedAtTheHold = newestReplayState(entries)?.unfollowed?.includes(topic) === true;
      const heldAt = listener.log().length;
      two = await processes.boot(second, { sessionID, entries });
      const host = two;
      const secondStart = await scheduler.inject("p2:session_start", () =>
        host.handle("session_start")
      );
      await scheduler.settled("p2's session start", secondStart.outcome);
      const releasedAt = listener.log().length;
      const held = scheduler.choices().find(({ id }) => /^call:p1:\d+:release$/.test(id));
      await scheduler.take(held?.id ?? "no held removal");
      const removed = await scheduler.settled("p1's removal", removing);
      processes.kill(first);
      const killedAt = listener.log().length;
      const listenerHeldTopicAtKill = listener.row(sessionID)?.topics.includes(topic) ?? false;
      three = await processes.boot(third, { sessionID, entries });
      const restarted = three;
      const thirdStart = await scheduler.inject("p3:session_start", () =>
        restarted.handle("session_start")
      );
      await scheduler.settled("p3's session start", thirdStart.outcome);
      const log = listener.log();

      expect({
        owedAtTheHold,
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
        owedAtTheHold: true,
        calls: [
          ["p1", "subscribe", order(1_000), 200, undefined, false],
          ["p1", "subscribe", order(1_000) + 1, 200, undefined, true],
          ["p1", "unsubscribe", order(1_000) + 2, 409, order(2_000) + 1, true],
          ["p2", "unsubscribe", order(2_000), 200, undefined, true],
          ["p2", "subscribe", order(2_000) + 1, 200, undefined, false],
          ["p3", "subscribe", order(3_000), 200, undefined, true],
        ],
        held: [["p1", order(1_000) + 2, "before-apply", "released"]],
        whileHeld: ["p2"],
        afterKill: ["p3"],
        refused: [topic],
        listenerHeldTopicAtKill: false,
      });
    } finally {
      if (three !== undefined) await scheduler.settled("p3's shutdown", three.shutdown());
      if (two !== undefined) await scheduler.settled("p2's shutdown", two.shutdown());
    }
  });
});

describe("the stop's hand-back on Pi", () => {
  test("a held role's hand-back at the stop skips the session's queue: it draws the next order from the process's scope while a queued removal is held at the listener, lands first, frees the claim, and the held removal is refused 409 by its order", async () => {
    const sessionID = "ses_hand_back";
    const topic = "notifications.team.hand-back-overtaken";
    const role = "reviewer";
    const roleTopic = `notifications.role.${role}`;
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, await loadEntry("hand-back"), { seed: 11 });
    const { scheduler } = processes;
    const process = processes.start("p", { offset: 1_000 });
    scheduler.hold(
      ({ process: name, op, topics }) =>
        name === "p" && op === "unsubscribe" && topics.includes(topic),
      "before-apply"
    );
    const pi = await processes.boot(process, { sessionID, entries: [] });
    let stopping: Promise<unknown> | undefined;
    try {
      await scheduler.settled("the session start", pi.handle("session_start"));
      await scheduler.settled("the follow", pi.tool("envoy_subscribe", { topics: [topic] }));
      const claimed = await scheduler.inject("p:claim", () => pi.tool("envoy_role_set", { role }));
      const claimText = (await scheduler.settled("the claim", claimed.outcome)).content[0]?.text;
      const claimBeforeStop = listener.roleClaim(role);
      const { outcome: removing } = await scheduler.inject("p:unfollow", () =>
        pi.tool("envoy_unsubscribe", { topics: [topic] })
      );
      const heldAt = listener.log().length;
      stopping = (await scheduler.inject("p:stop", () => pi.shutdown())).outcome;
      const releasedAt = listener.log().length;
      const held = scheduler.choices().find(({ id }) => /^call:p:\d+:release$/.test(id));
      await scheduler.take(held?.id ?? "no held removal");
      const removed = await scheduler.settled("the removal", removing);
      await scheduler.settled("the stop", stopping);
      const log = listener.log();

      expect({
        claimText,
        claimBeforeStop,
        calls: interestWrites(log).map(({ process, op, order, status, body, topics }) => [
          process,
          op,
          order,
          status,
          storedOrderOf(body),
          topics.includes(topic),
          topics.includes(roleTopic),
        ]),
        whileHeld: log
          .slice(heldAt, releasedAt)
          .map(({ op, order, status, topics }) => [op, order, status, topics]),
        held: log
          .filter((call) => call.held !== undefined)
          .map(({ process, order, held, holdEnd }) => [process, order, held, holdEnd]),
        refused: removed.details.refused,
        row: listener.row(sessionID)?.topics,
        claimAfterStop: listener.roleClaim(role),
      }).toEqual({
        claimText: expect.stringContaining(`Now holding role: ${role}`),
        claimBeforeStop: {
          holder: sessionID,
          clientInstanceID: expect.any(String),
          handedBack: false,
          revision: 1,
        },
        calls: [
          ["p", "subscribe", order(1_000), 200, undefined, false, false],
          ["p", "subscribe", order(1_000) + 1, 200, undefined, true, false],
          ["p", "unsubscribe", order(1_000) + 2, 409, order(1_000) + 3, true, false],
          ["p", "unsubscribe", order(1_000) + 3, 200, undefined, false, true],
        ],
        whileHeld: [["unsubscribe", order(1_000) + 3, 200, [roleTopic]]],
        held: [["p", order(1_000) + 2, "before-apply", "released"]],
        refused: [topic],
        row: [`notifications.agent.${sessionID}`, topic],
        claimAfterStop: undefined,
      });
    } finally {
      if (stopping === undefined) await scheduler.settled("the stop", pi.shutdown());
    }
  });
});
