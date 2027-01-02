import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
  VIRTUAL_EPOCH,
} from "@legion/envoy-client/test/harness-scheduler";
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { hasUpdateAnswered, markUpdateAnswered } from "@legion/pi-shared/update-answered";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  recordEnvoySession,
  resetEnvoySessionsForTests,
  resolveEnvoySession,
} from "../src/envoy-session";
import type { EnvoyModule } from "../test/envoy-module";
import { rowShutdown, useExtensionHarness, useListenerRetryDelay } from "../test/extension-harness";
import { standInFetch } from "../test/listener-stand-in";
import {
  act,
  acted,
  booted,
  dispatchRemoval,
  opened,
  type PiHost,
  takeDueTimers,
  takeEveryFrame,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?harness-prototype");

useExtensionHarness();

const scratch = temporaryDirectories("scheduler-pi-session");

const interestWrites = (log: readonly Arrival[]) =>
  log
    .filter(({ op }) => op === "subscribe" || op === "unsubscribe")
    .map(({ process, op, status }) => [process, op, status]);

const refusal = (attempt: () => unknown): string => {
  try {
    attempt();
    return "accepted";
  } catch (error) {
    return String(error);
  }
};

describe("the process seam", () => {
  test("each simulated process keeps its own plugin interface, session records, stale asks and answered updates, apart from the others and from code outside every process", async () => {
    const processes = useSimProcesses(createListenerModel(), entry, { seed: 1 });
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
    const untouched = {
      controller: false,
      child: "",
      owners: 0,
      resolver: false,
      answered: false,
      staleAsks: false,
    };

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
      two: untouched,
      outside: untouched,
    });
  });

  test("a session recorded outside every process between the ends of two process scopes stays recorded, with the one resolver it opened, once the row has ended both", () => {
    const globals = globalThis as unknown as Record<symbol, unknown>;
    const resolverKey = Symbol.for("legion.pi-envoy.envoy-session.main-thread");
    let resolver: unknown;
    useSimProcesses(createListenerModel(), entry, { seed: 14 }).scheduler.uninstall();
    rowShutdown(() => {
      recordEnvoySession({
        previousKey: undefined,
        sessionFile: "/sessions/outside.jsonl",
        sessionID: "ses_outside",
        hostRoster: () => [],
        owner: {},
      });
      resolver = globals[resolverKey];
    });
    useSimProcesses(createListenerModel(), entry, { seed: 15 }).scheduler.uninstall();
    rowShutdown(async () => {
      try {
        expect({
          child: await resolveEnvoySession("/sessions/outside/child.jsonl", "ses_child"),
          opened: resolver !== undefined,
          kept: globals[resolverKey] === resolver,
          routed: Object.getOwnPropertyDescriptor(globalThis, resolverKey)?.get !== undefined,
        }).toEqual({ child: "ses_outside", opened: true, kept: true, routed: false });
      } finally {
        resetEnvoySessionsForTests();
      }
    });
  });

  test("a killed process runs no timer, timeout, frame, entry write or listener answer it was waiting for, while another process runs on", async () => {
    const processes = useSimProcesses(createListenerModel(), entry, { seed: 2 });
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
          body: JSON.stringify({ session_id: "ses_kill", topics: [] }),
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
      entries: [
        {
          id: "line-ses_kill-0",
          timestamp: expect.any(String),
          type: "custom",
          customType: "written",
          data: "living",
        },
      ],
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
      entry,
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

describe("the transcript of a simulated process", () => {
  test("a live process reads what was saved before it started and what it wrote itself, and a later process reads what each of them wrote", async () => {
    const processes = useSimProcesses(createListenerModel(), entry, { seed: 4 });
    const sessionID = "ses_transcript";
    const entries: unknown[] = [];
    const booting = (name: string) => processes.boot(processes.start(name), { sessionID, entries });
    const written = ({ context }: PiHost) =>
      context.sessionManager.getEntries().map((line) => (line as { readonly data: unknown }).data);
    const first = await booting("first");
    first.pi.appendEntry("written", "before the second started");
    const second = await booting("second");
    first.pi.appendEntry("written", "by the first");
    second.pi.appendEntry("written", "by the second");
    const third = await booting("third");

    expect({
      first: written(first),
      second: written(second),
      third: written(third),
      ids: new Set(entries.map((line) => (line as { readonly id: string }).id)).size,
    }).toEqual({
      first: ["before the second started", "by the first"],
      second: ["before the second started", "by the second"],
      third: ["before the second started", "by the first", "by the second"],
      ids: 3,
    });
  });
});

describe("a Pi instance in a simulated process", () => {
  useListenerRetryDelay(1_000);

  test("a failed registration is sent again after a delay that the seed decides, in virtual time", async () => {
    const retriedAfter = async (seed: number) => {
      const listener = createListenerModel();
      const processes = useSimProcesses(listener, entry, { seed });
      const { scheduler } = processes;
      const failing = listener.holdNext(({ op }) => op === "subscribe", "before-apply");
      const { host, started } = await booted(processes, processes.start("p"), {
        sessionID: "ses_draw",
        entries: [],
      });
      const failedAt = scheduler.now();
      await failing.reached;
      failing.fail(503);
      await scheduler.drive(
        "the session start",
        started,
        ({ kind }) => kind === "timer" || kind === "advance"
      );
      const waited = scheduler.now() - failedAt;
      await scheduler.settled("the shutdown", host.shutdown());
      scheduler.uninstall();
      return { waited, calls: interestWrites(listener.log()).slice(0, 2) };
    };

    const [first, again, other] = [
      await retriedAfter(4),
      await retriedAfter(4),
      await retriedAfter(5),
    ];
    expect(again).toEqual(first);
    expect(first.calls).toEqual([
      ["p", "subscribe", 503],
      ["p", "subscribe", 200],
    ]);
    expect(first.waited).toBeWithin(500, 1_001);
    expect(other.waited).toBeWithin(500, 1_001);
    expect(other.waited).not.toBe(first.waited);
  });

  test("a heartbeat fires once virtual time passes the heartbeat interval, and not before", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 6 });
    const { scheduler } = processes;
    const pi = await opened(processes, processes.start("beat", { offset: 1_000 }), {
      sessionID: "ses_beat",
      entries: [],
    });
    try {
      const isBeat = (what: string) => what.startsWith("setInterval");
      const registered = listener.log().length;
      await scheduler.advance(DEFAULT_HEARTBEAT_MS - 1);
      const beforeTheInterval = await takeDueTimers(scheduler, "beat");
      const callsBefore = listener.log().slice(registered);
      await scheduler.advance(1);
      const atTheInterval = await takeDueTimers(scheduler, "beat");

      expect({
        registration: interestWrites(listener.log().slice(0, registered)),
        beforeTheInterval: beforeTheInterval.filter(isBeat),
        callsBefore,
        atTheInterval: atTheInterval.filter(isBeat),
        callsAfter: interestWrites(listener.log().slice(registered)),
      }).toEqual({
        registration: [["beat", "subscribe", 200]],
        beforeTheInterval: [],
        callsBefore: [],
        atTheInterval: [`setInterval due at ${DEFAULT_HEARTBEAT_MS}`],
        callsAfter: [["beat", "subscribe", 200]],
      });
    } finally {
      await scheduler.settled("the shutdown", pi.shutdown());
    }
  });

  test("Dispatch removal frames and reconnect statuses wait for their scheduler choices, a clock lag reaches the process clock, and a visit from A to B and back announces each move to the session it leaves and reaches the listener for B and then A", async () => {
    const sessionID = "ses_events_a";
    const topic = "notifications.dispatch.issue.INFRA-10.>";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 9 });
    const { scheduler } = processes;
    const process = processes.start("events", { offset: 1_000 });
    const host = await opened(processes, process, { sessionID, entries: [] });
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      const followed = await scheduler.settled("the followed topics", host.followed());
      const beforeFrame = listener.log().length;
      await scheduler.inject("events:dispatch-removal", () =>
        dispatchRemoval(host, "events-removal", 1, process.now(), [topic])
      );
      const queued = listener.log().length === beforeFrame;
      await takeFrame(scheduler, host);
      const removed = await scheduler.settled("the followed topics after removal", host.followed());
      const beforeReconnect = listener.log().length;
      await scheduler.inject("events:reconnect", process.nats.reconnect);
      await takeFrame(scheduler, host);
      const reconnect = interestWrites(listener.log().slice(beforeReconnect));
      await scheduler.lag(process, 60_000);
      const clock = process.run(() => Date.now());
      const switches: unknown[] = [];
      for (const event of ["session_before_switch", "session_switch"]) {
        const handler = host.fixture.handlers.get(event);
        host.fixture.handlers.set(event, (payload, context) => {
          switches.push([event, context?.sessionManager.getSessionId(), payload]);
          return handler?.(payload, context);
        });
      }
      await acted(scheduler, host, "visit-b", () => host.visit("ses_events_b", "new"));
      await acted(scheduler, host, "visit-a", () => host.visit(sessionID, "resume"));

      expect({
        followed: followed.includes(topic),
        queued,
        removed: removed.includes(topic),
        rowRemoved: listener.row(sessionID)?.topics.includes(topic),
        reconnect,
        clock,
        switches,
        visitedB: listener.log().some(({ session }) => session === "ses_events_b"),
        returnedA: listener.log().at(-1)?.session,
      }).toEqual({
        followed: true,
        queued: true,
        removed: false,
        rowRemoved: false,
        reconnect: [["events", "subscribe", 200]],
        clock: VIRTUAL_EPOCH + 60_000,
        switches: [
          ["session_before_switch", sessionID, { reason: "new" }],
          ["session_switch", "ses_events_b", { reason: "new" }],
          ["session_before_switch", "ses_events_b", { reason: "resume" }],
          ["session_switch", sessionID, { reason: "resume" }],
        ],
        visitedB: true,
        returnedA: sessionID,
      });
    } finally {
      await scheduler.settled("the shutdown", host.shutdown());
    }
  });

  test("a removal that a session had not taken when it was left comes again on the return, and ends the follow", async () => {
    const sessionID = "ses_relayed_again";
    const topic = "notifications.dispatch.issue.INFRA-14.>";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 12 });
    const { scheduler } = processes;
    const process = processes.start("p", { offset: 1_000 });
    const host = await opened(processes, process, { sessionID, entries: [] });
    const answers = () =>
      process.nats.published.filter(({ subject }) => subject === "_INBOX.again");
    try {
      await acted(scheduler, host, "follow", () =>
        host.tool("envoy_subscribe", { topics: [topic] })
      );
      await scheduler.inject("p:dispatch-removal", () =>
        dispatchRemoval(host, "again", 1, process.now(), [topic])
      );
      await acted(scheduler, host, "visit-b", () => host.visit(`${sessionID}_b`, "new"));
      await acted(scheduler, host, "visit-a", () => host.visit(sessionID, "resume"));
      const beforeTheReturn = answers().length;
      await takeEveryFrame(scheduler, host);
      const followed = await scheduler.settled("the followed topics", host.followed());

      expect({
        beforeTheReturn,
        afterTheReturn: answers().map(({ data }) => data),
        followed: followed.includes(topic),
        registered: listener.row(sessionID)?.topics.includes(topic),
      }).toEqual({
        beforeTheReturn: 0,
        afterTheReturn: ["received"],
        followed: false,
        registered: false,
      });
    } finally {
      await scheduler.settled("the shutdown", host.shutdown());
    }
  });

  test("a task subagent follows and unsubscribes through the parent's process, without registering its own session", async () => {
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 10 });
    const { scheduler } = processes;
    const process = processes.start("parent");
    const parentFile = join(scratch(), "2026-09-23T00-00-00-000Z_ses_parent.jsonl");
    const childDirectory = parentFile.slice(0, -".jsonl".length);
    const childFile = join(childDirectory, "Scout.jsonl");
    mkdirSync(childDirectory);
    writeFileSync(parentFile, "");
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
    const onTheClock = async (what: string, body: () => Promise<unknown>) => {
      const { pending } = await act(scheduler, child, what, body);
      await scheduler.drive(what, pending, ({ kind }) => kind === "timer" || kind === "advance");
    };
    try {
      await onTheClock("the parent's start", () => parent.handle("session_start"));
      await onTheClock("the child's start", () => child.handle("session_start"));
      await onTheClock("the child's follow", () =>
        child.tool("envoy_subscribe", { topics: [topic] })
      );
      const registered = listener.row("ses_parent")?.topics.includes(topic);
      await onTheClock("the child's removal", () =>
        child.tool("envoy_unsubscribe", { topics: [topic] })
      );

      expect({
        registered,
        removed: listener.row("ses_parent")?.topics.includes(topic),
        childRegistered: listener.row("ses_child"),
        sessions: [...new Set(listener.log().map(({ session }) => session))],
      }).toEqual({
        registered: true,
        removed: false,
        childRegistered: undefined,
        sessions: ["ses_parent"],
      });
    } finally {
      await scheduler.settled("the child shutdown", child.shutdown());
      await scheduler.settled("the parent shutdown", parent.shutdown());
    }
  });
});
