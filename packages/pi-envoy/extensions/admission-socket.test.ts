import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { lstat } from "node:fs/promises";
import { join } from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { joinActorWork, type SessionWork } from "../src/actor-work";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import {
  admissionAnswer as answer,
  admissionRequest as request,
} from "../test/admission-socket-client";
import {
  ConfirmedJournal,
  personMail,
  RECORDED_SESSION,
  sessionMail,
} from "../test/confirmed-host";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  ledgerSeam,
  rowProbe,
  sessionContext,
  settle,
  useExtensionHarness,
} from "../test/extension-harness";
import {
  inRow,
  response as jsonResponse,
  natsState,
  pushNatsStatus,
} from "../test/listener-stand-in";
import { start, useNativePath } from "../test/native-rows";
import { holdRequest, settlement } from "../test/recorded-rows";
import { StandInEnvoy } from "../test/stand-in-envoy";

useExtensionHarness();
const socketScratch = temporaryDirectories("admit", {
  root: socketRoot("admission test", (root) => socketPathRefusal(join(root, "admit-XXXXXX", "s"))),
});
const fanoutScratch = temporaryDirectories("fanout");

const ended: (() => void)[] = [];
afterEach(() => {
  for (const end of ended.splice(0).reverse()) end();
});

const idleWork = () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null });

const idleChild: SessionWork = { ...idleWork(), inputAt: null };

// A subagent session's Envoy instance, as the real one reports over the actor's channel.
function child(agent: string, read: () => SessionWork | null = () => idleChild): void {
  ended.push(joinActorWork(agent, read));
}

function withAdmissionSocket(run: (socket: string) => Promise<void>) {
  return inRow(async () => {
    const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
    const socket = join(socketScratch(), "s");
    process.env.AGENT_ADMISSION_SOCKET = socket;
    try {
      await run(socket);
    } finally {
      restore();
    }
  });
}

const unavailable = '{"error":"status_unavailable"}\n';

test(
  "close holds a relayed card with no reply at all, and open lets it through once",
  withAdmissionSocket(async (socket) => {
    let work: { turnRunning: boolean; backgroundJobs: number; earliestWakeup: string | null } = {
      turnRunning: true,
      backgroundJobs: 2,
      earliestWakeup: "2027-01-15T08:00:00.000Z",
    };
    const session = await bootConsumer("admission-socket", { pendingWork: () => work });
    expect(await answer(socket, "status")).toBe(
      '{"turn_running":true,"background_jobs":2,"earliest_wakeup":1800000000000,"mailbox_attached":true,"input_since_close":false}\n'
    );
    expect(await answer(socket, "close")).toBe(
      '{"turn_running":true,"background_jobs":2,"earliest_wakeup":1800000000000,"mailbox_attached":true,"input_since_close":false}\n'
    );
    work = { turnRunning: false, backgroundJobs: 0, earliestWakeup: null };

    const inbox = session.relay(9, peer("wait-for-open"));
    await until("the held card to count as input", async () =>
      (await request(socket, "status")).input_since_close ? true : undefined
    );
    await settle();
    expect(session.replies(inbox)).toEqual([]);
    expect(session.cards("peer message wait-for-open")).toHaveLength(0);
    expect(await answer(socket, "status")).toBe(
      '{"turn_running":false,"background_jobs":0,"earliest_wakeup":null,"mailbox_attached":true,"input_since_close":true}\n'
    );
    expect((await request(socket, "close")).input_since_close).toBe(false);

    await request(socket, "open");
    await until("the host to write the held card", () => session.replies(inbox).includes("done"));
    expect(session.replies(inbox)).toEqual(["received", "done"]);
    await request(socket, "open");
    const cards = session.cards("peer message wait-for-open");
    expect(cards).toHaveLength(1);
    expect(cards[0]?.options).toMatchObject({ triggerTurn: true });

    pushNatsStatus("disconnect");
    expect(await request(socket, "status")).toMatchObject({ mailbox_attached: false });
    session.hold();
    const reconnecting = session.reconnect();
    try {
      await settled("the mailbox to request reattachment", reconnecting);
      expect(await request(socket, "status")).toMatchObject({ mailbox_attached: false });
    } finally {
      session.release();
    }
    await until(
      "the mailbox's new registration to be accepted",
      async () => (await request(socket, "status")).mailbox_attached
    );
    await session.stop();
    await expect(request(socket, "status")).rejects.toThrow();
  })
);

test(
  "a card withdrawn from its turn keeps a closed actor busy and waits for open to be retried",
  withAdmissionSocket(async (socket) => {
    const session = await bootConsumer("admission-withdrawn", {
      turn: "streaming",
      pendingWork: idleWork,
    });
    const inbox = session.relay(9, peer("withdrawn"));
    await until("the host to queue the card", () => session.cards("peer message withdrawn").length);
    await request(socket, "close");
    await session.interrupt();
    await session.tick();
    expect(session.cards("peer message withdrawn")).toHaveLength(1);
    expect(session.replies(inbox)).not.toContain("done");
    expect((await request(socket, "status")).turn_running).toBe(true);

    await request(socket, "open");
    await until("the retried card to be written", () => session.replies(inbox).includes("done"));
    expect(session.cards("peer message withdrawn")).toHaveLength(2);
    expect((await request(socket, "status")).turn_running).toBe(false);
  })
);

test(
  "a subagent that finishes starting while admission is closed waits for open",
  withAdmissionSocket(async (socket) => {
    const directory = socketScratch();
    const parentFile = join(directory, "parent.jsonl");
    const childID = "fixture_child";
    const childFile = join(directory, "parent", "child.jsonl");
    const resuming = Promise.withResolvers<void>();
    const release = Promise.withResolvers<(() => void) | undefined>();
    const cards: string[] = [];
    let childRunning = false;
    const target: SubagentTopicTarget = {
      topics: new Map(),
      open: () => true,
      deliver: (frame) => {
        cards.push(frame.data);
        childRunning = true;
      },
    };
    try {
      const session = await bootConsumer("admission-subagent", {
        pendingWork: idleWork,
        directReplies: {
          sessionFile: parentFile,
          agents: {
            list: () => [{ id: childID, kind: "sub", status: childRunning ? "running" : "idle" }],
            get: () => undefined,
            ensureLive: async (id, options) => {
              expect(id).toBe(childID);
              expect(options?.parentSessionFile).toBe(parentFile);
              resuming.resolve();
              const attach = await release.promise;
              attach?.();
              return { id, kind: "sub", status: "idle" };
            },
            prompt: async () => {
              throw new Error("the host should not prompt the subagent to attach its relay");
            },
          },
        },
      });
      child(childID);
      const roster = testAgentRoster();
      const ref = {
        id: childID,
        kind: "sub" as const,
        history: { rootSessionId: SESSION },
        session: { sessionManager: { getSessionId: () => childID } },
        sessionFile: childFile,
      };
      const index = roster.push(ref) - 1;
      const relay = resolveSubagentTopicRelay(childFile, childID);
      if (relay === undefined) throw new Error("the child has no parent relay");
      const address = await relay.directAddress(target, childID);
      if (address === undefined || address === SESSION) {
        throw new Error("the child has no direct address");
      }
      const parked = { ...ref, session: null, status: "parked" };
      roster.splice(index, 1, parked);
      await relay.detachDirect(target, childID);

      const message = peer("parked-child");
      const inbox = session.relay(9, message, { subject: legacyAgentSubject(address) });
      await settled("the child to start resuming", resuming.promise);
      expect((await request(socket, "close")).turn_running).toBe(true);
      release.resolve(() => {
        roster.splice(index, 1, ref);
        relay.attachDirect(target, childID);
      });
      await settle();
      expect(cards).toEqual([]);
      expect(session.replies(inbox)).not.toContain("done");

      await request(socket, "open");
      await until("the child's delivery acknowledgement", () =>
        session.replies(inbox).includes("done")
      );
      expect(cards).toEqual([message]);
      expect((await request(socket, "close")).turn_running).toBe(true);
      childRunning = false;
      expect((await request(socket, "status")).turn_running).toBe(false);
    } finally {
      release.resolve(undefined);
    }
  })
);

test(
  "mailbox attachment follows the attempt that the listener accepts",
  withAdmissionSocket(async (socket) => {
    const denied = "notifications.team.admission-denied";
    const requests: {
      readonly epoch: string;
      readonly topics: readonly string[];
      readonly reply: (response: Response | undefined) => void;
    }[] = [];
    let hold = false;
    try {
      const session = await bootConsumer("admission-retry-epoch", {
        pendingWork: idleWork,
        registrationReply: ({ delivery, topics }) => {
          if (!hold) return undefined;
          if (delivery === undefined) throw new Error("registration did not ask for a consumer");
          const { promise, resolve } = Promise.withResolvers<Response | undefined>();
          requests.push({ epoch: delivery.epoch, topics, reply: resolve });
          return promise;
        },
      });
      expect((await request(socket, "status")).mailbox_attached).toBe(true);
      hold = true;
      const following = session.follow(denied);
      if (following === undefined) throw new Error("the host did not register a subscribe tool");
      const first = await until("the first subscription attempt", () => requests[0]);
      expect(first.topics).toContain(denied);
      // The session registers one request at a time, so the reconnect's renewal waits behind the
      // attempt in flight, whose answer is now for an older epoch.
      pushNatsStatus("reconnect");
      await settle();
      expect(requests).toHaveLength(1);
      expect((await request(socket, "status")).mailbox_attached).toBe(false);

      first.reply(
        Response.json(
          { error: "topic not in project", reason: "topic_not_in_project", refused: [denied] },
          { status: 403 }
        )
      );
      const retry = await until(
        "the subscription attempt without the refused topic",
        () => requests[1]
      );
      expect(retry.topics).not.toContain(denied);
      expect(retry.epoch).not.toBe(first.epoch);
      expect((await request(socket, "status")).mailbox_attached).toBe(false);
      retry.reply(undefined);
      await settled("the subscription tool to take the retry's answer", following);
      expect((await request(socket, "status")).mailbox_attached).toBe(true);

      // The renewal the reconnect asked for follows the retry, at the same epoch.
      const late = await until("the reconnect's own registration", () => requests[2]);
      expect(late.epoch).toBe(retry.epoch);
      pushNatsStatus("reconnect");
      await settle();
      expect(requests).toHaveLength(3);
      expect((await request(socket, "status")).mailbox_attached).toBe(false);
      late.reply(undefined);
      const newest = await until("the newest epoch's registration", () => requests[3]);
      expect(newest.epoch).not.toBe(late.epoch);
      expect((await request(socket, "status")).mailbox_attached).toBe(false);
      newest.reply(undefined);
      await until(
        "the current registration to attach the mailbox",
        async () => (await request(socket, "status")).mailbox_attached
      );
    } finally {
      hold = false;
      for (const { reply } of requests) reply(undefined);
    }
  })
);

for (const resume of ["open", "switch"] as const) {
  test(
    `a failure notice waits for admission (${resume})`,
    withAdmissionSocket(async (socket) => {
      const beforeNotice = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const label = `failure-${resume}`;
      const eventID = `evt-${label}`;
      const session = await bootConsumer(label, {
        pendingWork: idleWork,
        refuseCard: (message) =>
          message.details?.event_id === eventID && !message.content.includes("message not shown"),
      });
      ledgerSeam.beforeFailureNotice = async () => {
        beforeNotice.resolve();
        await release.promise;
      };
      try {
        for (const delivered of [1, 2]) {
          const inbox = session.relay(9, peer(label), { delivered });
          await until("the rejected delivery's nak", () => session.replies(inbox).includes("nak"));
        }
        const inbox = session.relay(9, peer(label), { delivered: 3 });
        await settled("the third failure to reach the notice", beforeNotice.promise);
        await request(socket, "close");
        release.resolve();
        await settle();
        expect(session.cards(eventID)).toHaveLength(0);
        expect(session.replies(inbox)).not.toContain("done");
        expect((await request(socket, "status")).turn_running).toBe(true);

        if (resume === "open") {
          await request(socket, "open");
          await until("the failure notice's done", () => session.replies(inbox).includes("done"));
          expect(session.cards(eventID)).toHaveLength(1);
          expect(session.cards(eventID)[0]?.options).toMatchObject({ triggerTurn: true });
        } else {
          await session.fixture.handlers.get("session_switch")?.(
            { reason: "new" },
            {
              ...session.context,
              sessionManager: {
                ...session.context.sessionManager,
                getSessionId: () => "ses_after_failure",
              },
            }
          );
          await request(socket, "open");
          await until("the former session's nak", () => session.replies(inbox).includes("nak"));
          expect(session.replies(inbox)).not.toContain("done");
          expect(session.cards(eventID)).toHaveLength(0);
        }
      } finally {
        release.resolve();
        ledgerSeam.beforeFailureNotice = undefined;
      }
    })
  );
}

test(
  "a startup card's pending wake keeps a closed session busy",
  withAdmissionSocket(async (socket) => {
    const timers: (() => void | Promise<void>)[] = [];
    const session = await bootConsumer("admission-card-wake", {
      mode: "rpc",
      pendingWork: idleWork,
      setTimeout: (callback) => {
        timers.push(callback);
      },
    });
    const inbox = session.relay(9, peer("startup-wake"));
    await until("the startup card to be written", () => session.replies(inbox).includes("done"));
    expect(session.cards("peer message startup-wake")[0]?.options).toMatchObject({
      triggerTurn: false,
    });
    const timer = timers.shift();
    if (timer === undefined) throw new Error("the startup card did not schedule its wake");
    await request(socket, "close");
    await timer();

    expect((await request(socket, "status")).turn_running).toBe(true);
    expect(session.cards("Envoy message above")).toHaveLength(0);
    await request(socket, "open");
    await until("the startup card's wake", () => session.cards("Envoy message above").length);
    expect(session.cards("Envoy message above")).toHaveLength(1);
    expect(session.cards("Envoy message above")[0]?.options).toMatchObject({ triggerTurn: true });
    expect((await request(socket, "status")).turn_running).toBe(false);
  })
);

test(
  "an ask self-check waiting to start or send its reminder keeps a closed session busy",
  withAdmissionSocket(async (socket) => {
    const timers: (() => void | Promise<void>)[] = [];
    const query = Promise.withResolvers<void>();
    const releaseQuery = Promise.withResolvers<void>();
    const model = Promise.withResolvers<void>();
    const releaseModel = Promise.withResolvers<{ replyText: string }>();
    const session = await bootConsumer("admission-ask-reminder", {
      pendingWork: idleWork,
      setTimeout: (callback) => {
        timers.push(callback);
      },
      dispatch: async (url) => {
        if (url.pathname !== "/api/v1/asks/open") return undefined;
        if (url.searchParams.has("since")) {
          query.resolve();
          await releaseQuery.promise;
        }
        return jsonResponse({
          session_id: SESSION,
          as_of: "2027-01-15T08:00:00.000Z",
          opened_since: false,
          count: 0,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: [],
        });
      },
      runEphemeralTurn: () => {
        model.resolve();
        return releaseModel.promise;
      },
    });
    const reminders = () =>
      session.fixture.deliveries.filter(
        (delivery) => delivery.customType === "dispatch-ask-reminder"
      );
    try {
      const handlers = session.fixture.handlers;
      await handlers.get("before_agent_start")?.(
        { prompt: "Check the deployment." },
        session.context
      );
      await handlers.get("agent_start")?.({}, session.context);
      await handlers.get("agent_end")?.(
        { messages: [{ role: "assistant", stopReason: "stop", content: [] }] },
        session.context
      );
      const timer = timers.shift();
      if (timer === undefined) throw new Error("the host did not schedule the self-check");
      const checking = timer();
      await settled("the self-check's open asks query", query.promise);
      expect((await request(socket, "close")).turn_running).toBe(true);
      releaseQuery.resolve();
      expect(reminders()).toHaveLength(0);

      await request(socket, "open");
      await settled("the self-check to reach the model", model.promise);
      await request(socket, "close");
      releaseModel.resolve({ replyText: "WAITING" });
      await settle();
      expect((await request(socket, "status")).turn_running).toBe(true);
      expect(reminders()).toHaveLength(0);
      await request(socket, "open");
      await checking;
      expect(reminders()).toHaveLength(1);
      expect(reminders()[0]?.options).toMatchObject({ triggerTurn: true });
    } finally {
      releaseQuery.resolve();
      releaseModel.resolve({ replyText: "WAITING" });
    }
  })
);

for (const kind of ["card", "wake"] as const) {
  test(
    `a host refusal of an Envoy ${kind} does not create an unhandled rejection`,
    withAdmissionSocket(async (socket) => {
      const timers: (() => void | Promise<void>)[] = [];
      const sent = Promise.withResolvers<void>();
      const rejected = new Error(`host refused ${kind}`);
      const unhandled: unknown[] = [];
      const onUnhandled = (reason: unknown) => unhandled.push(reason);
      process.on("unhandledRejection", onUnhandled);
      try {
        const session = await bootConsumer(`admission-rejected-${kind}`, {
          ...(kind === "wake" && { mode: "rpc" }),
          pendingWork: idleWork,
          setTimeout: (callback) => {
            timers.push(callback);
          },
          sendResult: (message) => {
            if (
              !message.content.includes(
                kind === "card" ? "peer message rejected" : "Envoy message above"
              )
            ) {
              return undefined;
            }
            sent.resolve();
            return Promise.reject(rejected);
          },
        });
        const inbox = session.relay(9, peer("rejected"));
        await until("the card acknowledgement", () => session.replies(inbox).includes("done"));
        if (kind === "wake") {
          const timer = timers.shift();
          if (timer === undefined) throw new Error("the startup card did not schedule its wake");
          await request(socket, "close");
          await timer();
          await request(socket, "open");
        }
        await settled(`the host to reject the ${kind}`, sent.promise);
        await settle();
        expect(unhandled).toEqual([]);
        expect((await request(socket, "status")).turn_running).toBe(false);
      } finally {
        process.removeListener("unhandledRejection", onUnhandled);
      }
    })
  );
}

test(
  "a child revived by Oh My Pi keeps its idle parent busy",
  withAdmissionSocket(async (socket) => {
    let status: "parked" | "running" | "idle" = "parked";
    await bootConsumer("admission-irc-child", {
      pendingWork: idleWork,
      listAgents: () => [
        { id: "main", kind: "main", status: "idle" },
        { id: "revived-child", kind: "sub", status },
      ],
    });
    expect((await request(socket, "status")).turn_running).toBe(false);
    // Oh My Pi, not Envoy, revives the child while the parent stays idle.
    status = "running";
    expect((await request(socket, "close")).turn_running).toBe(true);
    status = "idle";
    child("revived-child");
    expect((await request(socket, "status")).turn_running).toBe(false);
  })
);

test(
  "an idle subagent that is the only timer owner sets earliest_wakeup",
  withAdmissionSocket(async (socket) => {
    await bootConsumer("admission-idle-child-timer", {
      pendingWork: idleWork,
      listAgents: () => [{ id: "timer-child", kind: "sub", status: "idle" }],
    });
    child("timer-child", () => ({ ...idleChild, earliestWakeup: "2027-01-15T08:00:00.000Z" }));
    expect(await request(socket, "close")).toEqual({
      turn_running: false,
      background_jobs: 0,
      earliest_wakeup: 1_800_000_000_000,
      mailbox_attached: true,
      input_since_close: false,
    });
  })
);

test(
  "a subagent's background job counts once the top-level session does not count it",
  withAdmissionSocket(async (socket) => {
    await bootConsumer("admission-child-jobs", {
      pendingWork: idleWork,
      listAgents: () => [{ id: "worker-child", kind: "sub", status: "idle" }],
    });
    child("worker-child", () => ({ ...idleChild, backgroundJobs: 1 }));
    expect(await request(socket, "status")).toMatchObject({ background_jobs: 1 });
  })
);

test(
  "input_since_close turns true on typed input, a turn start or a subagent's input, and false on a new close",
  withAdmissionSocket(async (socket) => {
    let childInput: string | null = null;
    const session = await bootConsumer("admission-input", {
      pendingWork: idleWork,
      listAgents: () => [{ id: "input-child", kind: "sub", status: "idle" }],
    });
    child("input-child", () => ({ ...idleChild, inputAt: childInput }));
    expect((await request(socket, "status")).input_since_close).toBe(false);
    expect((await request(socket, "close")).input_since_close).toBe(false);
    await session.input("Keep going.");
    expect((await request(socket, "status")).input_since_close).toBe(true);
    expect((await request(socket, "close")).input_since_close).toBe(false);
    await session.fixture.handlers.get("agent_start")?.({}, session.context);
    expect((await request(socket, "status")).input_since_close).toBe(true);
    childInput = String(process.hrtime.bigint());
    expect((await request(socket, "close")).input_since_close).toBe(false);
    childInput = String(process.hrtime.bigint());
    expect((await request(socket, "status")).input_since_close).toBe(true);
    await request(socket, "open");
  })
);

for (const [cause, options, setUp] of [
  ["the host has no pending-work method", {}, () => undefined],
  ["the host has no agent list", { pendingWork: idleWork, listAgents: false as const }, () => {}],
  [
    "the host's next timer deadline is not a time",
    { pendingWork: () => ({ ...idleWork(), earliestWakeup: "not a timestamp" }) },
    () => undefined,
  ],
  [
    "reading the host's pending work throws",
    {
      pendingWork: () => {
        throw new Error("the host cannot count its work");
      },
    },
    () => undefined,
  ],
  [
    "a subagent does not answer in time",
    { pendingWork: idleWork },
    () => {
      const silent = new BroadcastChannel("legion.pi-envoy.actor-work");
      ended.push(() => silent.close());
      silent.postMessage({ kind: "here", key: "silent-key", agent: "silent-child" });
    },
  ],
  [
    "a subagent's host cannot say what work it has",
    { pendingWork: idleWork },
    () => child("unsure-child", () => null),
  ],
  [
    "a subagent's next timer deadline is not a time",
    { pendingWork: idleWork },
    () => child("late-child", () => ({ ...idleChild, earliestWakeup: "not a timestamp" })),
  ],
  [
    "an idle subagent never reported",
    {
      pendingWork: idleWork,
      listAgents: () => [{ id: "quiet-child", kind: "sub", status: "idle" }],
    },
    () => undefined,
  ],
] as const) {
  test(
    `admission answers status_unavailable and stays open when ${cause}`,
    withAdmissionSocket(async (socket) => {
      const session = await bootConsumer("admission-unavailable", options);
      setUp();
      await settle();
      expect(await answer(socket, "status")).toBe(unavailable);
      expect(await answer(socket, "close")).toBe(unavailable);
      const inbox = session.relay(9, peer("still-admitted"));
      await until("the host to write the card", () => session.replies(inbox).includes("done"));
      const cards = session.cards("peer message still-admitted");
      expect(cards).toHaveLength(1);
      expect(cards[0]?.options).toMatchObject({ triggerTurn: true });
      expect(await answer(socket, "open")).toBe(unavailable);
    })
  );
}

test(
  "an unavailable close leaves a closed admission closed until open",
  withAdmissionSocket(async (socket) => {
    let earliestWakeup: string | null = null;
    const session = await bootConsumer("admission-closed-then-unavailable", {
      pendingWork: () => ({ ...idleWork(), earliestWakeup }),
    });
    expect((await request(socket, "close")).turn_running).toBe(false);
    earliestWakeup = "not a timestamp";
    expect(await answer(socket, "close")).toBe(unavailable);
    const inbox = session.relay(9, peer("held-while-unavailable"));
    await settle();
    expect(session.cards("peer message held-while-unavailable")).toHaveLength(0);
    expect(session.replies(inbox)).toEqual([]);

    expect(await answer(socket, "open")).toBe(unavailable);
    await until("the host to write the card", () => session.replies(inbox).includes("done"));
    expect(session.cards("peer message held-while-unavailable")).toHaveLength(1);
  })
);

test(
  "a socket a killed agent left at the path is replaced",
  withAdmissionSocket(async (socket) => {
    const stale = Bun.spawn(
      [
        process.execPath,
        "-e",
        `require("node:net").createServer().listen(${JSON.stringify(socket)}, () => console.log("up")); setInterval(() => {}, 1000);`,
      ],
      { stdout: "pipe" }
    );
    const reader = stale.stdout.getReader();
    await settled("the stale listener to start", reader.read());
    stale.kill("SIGKILL");
    await stale.exited;
    expect((await lstat(socket)).isSocket()).toBe(true);
    await bootConsumer("admission-stale-path", { pendingWork: idleWork });
    expect((await request(socket, "status")).turn_running).toBe(false);
  })
);

describe("on Envoy's native path", () => {
  useNativePath();

  const startAdmitted = (label: string) =>
    start(`admission-${label}`, new StandInEnvoy(), { pendingWork: idleWork });
  const isAttached = async (socket: string): Promise<boolean> =>
    (await request(socket, "status")).mailbox_attached;

  test(
    "close holds each message with no word to Envoy or Dispatch, and open lets it through once",
    withAdmissionSocket(async (socket) => {
      const { host, envoy } = await startAdmitted("held");
      await until(
        "the session to connect",
        rowProbe(() => natsState.connections.length > 0)
      );
      await settle();
      expect(await isAttached(socket)).toBe(false);
      envoy.library.listStored();
      await until("the mailbox to be attached", () => isAttached(socket));
      const closed = { turn_running: false, mailbox_attached: true, input_since_close: false };
      expect(await request(socket, "close")).toMatchObject(closed);

      const raw = personMail();
      host.dispatch.stores(raw);
      const card = envoy.library.give("m-1", sessionMail("held"));
      const turn = envoy.library.give("m-2", raw);
      await settle();
      expect(await request(socket, "status")).toMatchObject({ ...closed, input_since_close: true });
      expect(await Promise.race([card, turn, undefined])).toBeUndefined();
      expect(host.shown("words held")).toEqual([]);
      expect(host.typed).toEqual([]);
      expect(host.dispatch.accepts).toEqual([]);

      await request(socket, "open");
      const words = await settled("the word on each held message", Promise.all([card, turn]));
      expect(words).toEqual(["handled", "handled"]);
      expect(host.shown("words held")).toHaveLength(1);
      expect(host.typed).toHaveLength(1);

      pushNatsStatus("disconnect");
      await until("the mailbox to be detached", async () => !(await isAttached(socket)));
      pushNatsStatus("reconnect");
      await until("the mailbox to be attached again", () => isAttached(socket));
    })
  );

  test(
    "the mailbox is attached only while the last sign-in gives the session rights",
    withAdmissionSocket(async (socket) => {
      const { envoy } = await startAdmitted("rights");
      envoy.library.listStored();
      await until("the mailbox to be attached", () => isAttached(socket));
      await envoy.signInAgain("a_later_scope");
      expect(await isAttached(socket)).toBe(false);
      await envoy.signInAgain();
      expect(await isAttached(socket)).toBe(true);

      const answer = Promise.withResolvers<void>();
      const again = envoy.signInAgain("named", answer.promise);
      expect(await isAttached(socket)).toBe(false);
      answer.resolve();
      await settled("the session to sign in again", again);
      expect(await isAttached(socket)).toBe(true);
    })
  );

  test(
    "a message taken before the close goes on, and the actor is busy until it has its word",
    withAdmissionSocket(async (socket) => {
      const { host, envoy } = await startAdmitted("taken");
      const raw = personMail();
      host.dispatch.stores(raw);
      const accept = holdRequest(host.dispatch, "/accept");
      const word = envoy.library.give("m-1", raw);
      await until("Dispatch to be asked for the message", rowProbe(accept.isAsked));
      expect((await request(socket, "close")).turn_running).toBe(true);
      accept.letGo();
      expect(await settled("the word on the message", word)).toBe("handled");
      expect(host.typed).toHaveLength(1);
      expect((await request(socket, "status")).turn_running).toBe(false);
    })
  );

  test.each(["/new", "/clear"])(
    "a wake that waits for the open stays out of the conversation that a %s began in that time",
    (how) =>
      withAdmissionSocket(async (socket) => {
        const { host, envoy } = await startAdmitted("wake-left");
        const wakes = () => host.shown("arrived with no turn to read");
        expect(await envoy.library.give("m-1", sessionMail("card-left"))).toBe("handled");
        const left = host.journal();
        await host.switchTo(new ConfirmedJournal([], "ses_between"), "new");
        const before = wakes().length;
        await request(socket, "close");
        await host.switchTo(left.reopened("all"), "resume");
        await until("the wake to wait", async () => (await request(socket, "status")).turn_running);
        if (how === "/clear") host.journal().append("reset_boundary", {});
        else await host.switchTo(new ConfirmedJournal([], "ses_after"), "new");
        await request(socket, "open");
        await settle();
        expect(wakes()).toHaveLength(before);
      })()
  );

  test(
    "a wake that waits for the open comes, also where the conversation cannot be read then",
    withAdmissionSocket(async (socket) => {
      const { host, envoy } = await startAdmitted("wake-unread");
      const wakes = () => host.shown("arrived with no turn to read");
      host.journal().append("reset_boundary", {});
      expect(await envoy.library.give("m-1", sessionMail("card-left"))).toBe("handled");
      const left = host.journal();
      await host.switchTo(new ConfirmedJournal([], "ses_between"), "new");
      const before = wakes().length;
      await request(socket, "close");
      await host.switchTo(left.reopened("all"), "resume");
      await until("the wake to wait", async () => (await request(socket, "status")).turn_running);
      spyOn(host.journal(), "readBranch").mockImplementationOnce(() => {
        throw new Error("the session store is closed");
      });
      await request(socket, "open");
      await until("the wake to come", async () => wakes().length > before);
      expect(wakes()).toHaveLength(before + 1);
    })
  );

  test(
    "a message held at a move to the relay waits there, and comes once at open",
    withAdmissionSocket(async (socket) => {
      const { host, envoy } = await startAdmitted("moved");
      await request(socket, "close");
      const raw = sessionMail("moved");
      const word = envoy.library.give("m-1", raw);
      await envoy.moveToRelay();
      expect(await settled("the word at the move", word)).toBe("not-now");
      await until("the relay's mailbox to be attached", () => isAttached(socket));
      const inbox = host.relay(1, raw);
      await settle();
      expect(host.replies(inbox)).toEqual([]);
      expect((await request(socket, "status")).turn_running).toBe(false);

      await request(socket, "open");
      await settlement(host, inbox);
      expect(host.settled(inbox)).toEqual(["done"]);
      expect(host.shown("words moved")).toHaveLength(1);
    })
  );

  test(
    "inert cards that wait for a model request keep no idle session busy, and only a sent request frees room for more",
    withAdmissionSocket(async (socket) => {
      const { host, envoy } = await startAdmitted("inert-room");
      expect((await request(socket, "status")).turn_running).toBe(false);
      const names = Array.from(
        { length: 82 },
        (_, n) => `inert-room-${String(n).padStart(3, "0")}`
      );
      const payload = JSON.stringify("x".repeat(64_000));
      for (const name of names) {
        const raw = sessionMail(name, { source: "github", source_session: undefined, payload });
        void envoy.library.give(name, raw, { mail: { handled_elsewhere: "yes" } });
        await until(
          `the hand-over of ${name}`,
          rowProbe(() =>
            host
              .journal()
              .rows.some(
                (row) =>
                  row.type === "custom" &&
                  JSON.stringify(row).includes('"kind":"hand-over"') &&
                  JSON.stringify(row).includes(`evt-${name}"`)
              )
          )
        );
      }
      await settle();
      const shownBytes = () =>
        names.flatMap((name) =>
          host.shown(`evt-${name}`).map(({ content }) => Buffer.byteLength(content))
        );
      const sum = (bytes: readonly number[]) => bytes.reduce((total, size) => total + size, 0);
      const first = shownBytes();
      expect(sum(first)).toBeLessThanOrEqual(131_072);
      expect(first.length).toBeGreaterThan(1);
      expect(first.length).toBeLessThan(names.length);

      const running: boolean[] = [];
      for (let beat = 0; beat < 4; beat++) {
        await host.beat();
        running.push((await request(socket, "status")).turn_running);
      }
      expect(running).toEqual([false, false, false, false]);
      expect((await request(socket, "close")).turn_running).toBe(false);
      await request(socket, "open");
      expect(shownBytes()).toEqual(first);

      for (let run = 0; run < 2; run++) {
        await host.startTurn("not sent");
        await host.abortTurn();
        await host.beat();
      }
      expect(shownBytes()).toEqual(first);

      await host.startTurn();
      await host.endTurn();
      await host.beat();
      const second = shownBytes().slice(first.length);
      expect(second.length).toBeGreaterThan(0);
      expect(sum(second)).toBeLessThanOrEqual(131_072);
      expect((await request(socket, "status")).turn_running).toBe(false);
    })
  );

  for (const backlog of [0, 65]) {
    test(
      `a message waiting for its save keeps an idle session busy beside ${backlog} inert cards`,
      withAdmissionSocket(async (socket) => {
        const { host, envoy } = await startAdmitted(`inert-beside-${backlog}`);
        const payload = JSON.stringify("x".repeat(64_000));
        const handOver = (name: string) => (row: { readonly type?: unknown }) =>
          row.type === "custom" &&
          JSON.stringify(row).includes('"kind":"hand-over"') &&
          JSON.stringify(row).includes(`evt-${name}"`);
        for (let n = 0; n < backlog; n++) {
          const name = `inert-beside-${String(n).padStart(3, "0")}`;
          const raw = sessionMail(name, { source: "github", source_session: undefined, payload });
          void envoy.library.give(name, raw, { mail: { handled_elsewhere: "yes" } });
          await until(
            `the hand-over of ${name}`,
            rowProbe(() => host.journal().rows.some(handOver(name)))
          );
        }
        await settle();
        expect((await request(socket, "status")).turn_running).toBe(false);

        const label = "normal-unsaved-card";
        const isLabel = handOver(label);
        host.journal().hold(isLabel);
        try {
          const raw = sessionMail(label, { source: "github", source_session: undefined, payload });
          const word = envoy.library.give(label, raw);
          await until(
            "the card's hand-over to wait for its save",
            rowProbe(() => host.journal().waiting().some(isLabel))
          );
          expect(host.shown(`evt-${label}`)).toHaveLength(0);
          expect((await request(socket, "status")).turn_running).toBe(true);
          host.journal().release();
          await settled("the word on the card", word);
        } finally {
          host.journal().release();
        }
      })
    );
  }

  for (const [budgetFull, childStep] of [
    [false, "handed"],
    [true, "handed"],
    [true, "saving"],
    [true, "cleared"],
  ] as const) {
    const step = {
      handed: "has the card unwritten",
      saving: "saves its line",
      cleared: "drops the card at a clear, until the clear",
    }[childStep];
    test(
      `a shared frame whose child ${step} keeps an idle session busy${budgetFull ? " when the parent's inert room is full" : ""}`,
      withAdmissionSocket(async (socket) => {
        const folder = fanoutScratch();
        writeFileSync(join(folder, `${RECORDED_SESSION}.jsonl`), "");
        mkdirSync(join(folder, RECORDED_SESSION));
        const childFile = join(folder, RECORDED_SESSION, "Child.jsonl");
        writeFileSync(childFile, "");
        const { host, envoy } = await start(
          `shared-${childStep}-${budgetFull}`,
          new StandInEnvoy(),
          {
            sessionDirectory: folder,
            pendingWork: idleWork,
          }
        );
        const subject = "notifications.github.acme.widgets.pr.42.checks";
        const pending: {
          readonly details?: { readonly subagentIdentity?: { eventId?: string } };
        }[] = [];
        const rows: unknown[] = [];
        const gate = Promise.withResolvers<void>();
        let isSaving = false;
        const child = createPi();
        const base = sessionContext("ses_fanout_child");
        const context = Object.assign(base, {
          pendingWork: idleWork,
          sessionManager: {
            ...base.sessionManager,
            getSessionFile: () => childFile,
            getEntries: () => [...child.entries, ...rows],
            getBranch: () => [...child.entries, ...rows],
            flushSyncThenConfirm: async () => {
              if (rows.length === 0) return;
              isSaving = true;
              await gate.promise;
            },
          },
        });
        const { default: envoyExtension }: EnvoyModule = await import("./envoy.ts?fanout-child");
        await envoyExtension({
          ...child.pi,
          sendMessage: (message) => {
            const shown = message as (typeof pending)[number];
            if (shown.details?.subagentIdentity !== undefined) pending.push(shown);
          },
        });
        await child.handlers.get("session_start")?.({}, context);
        const handOver = (name: string) => (row: { readonly type?: unknown }) =>
          row.type === "custom" &&
          JSON.stringify(row).includes('"kind":"hand-over"') &&
          JSON.stringify(row).includes(`evt-${name}"`);
        const payload = JSON.stringify("x".repeat(64_000));
        try {
          expect((await host.follow(subject)).isError).toBeFalsy();
          const follow = child.tools.find(({ name }) => name === "envoy_subscribe");
          const followed = await follow?.execute(
            "",
            { topics: [subject] },
            undefined,
            undefined,
            context
          );
          expect(followed?.isError).toBeFalsy();
          let passive = 0;
          for (let n = 0; budgetFull && passive === 0 && n < 65; n++) {
            const name = `inert-fill-${String(n).padStart(3, "0")}`;
            const raw = sessionMail(name, { source: "github", source_session: undefined, payload });
            void envoy.library.give(name, raw, { mail: { handled_elsewhere: "yes" } });
            await until(
              `the hand-over of ${name}`,
              rowProbe(() => host.journal().rows.some(handOver(name)))
            );
            await settle();
            if (host.shown(`evt-${name}`).length === 0) passive += 1;
          }
          expect(passive).toBe(budgetFull ? 1 : 0);
          expect((await request(socket, "status")).turn_running).toBe(false);

          const label = `shared-${childStep}`;
          const raw = sessionMail(label, {
            source: "github",
            source_session: undefined,
            payload,
            topic: subject,
          });
          let wire = "pending";
          void envoy.library
            .give(label, raw, { mail: { handled_elsewhere: "yes" } })
            .then((answer) => {
              wire = answer;
            });
          await until(
            "the child to be handed the card",
            rowProbe(() =>
              pending.some(({ details }) => details?.subagentIdentity?.eventId === `evt-${label}`)
            )
          );
          await until(
            `the hand-over of ${label}`,
            rowProbe(() => host.journal().rows.some(handOver(label)))
          );
          if (childStep === "saving") {
            for (const message of pending) {
              rows.push({ type: "custom_message", ...message });
              await child.handlers.get("message_end")?.(
                { message: { role: "custom", ...message } },
                context
              );
            }
            await until(
              "the child's save to start",
              rowProbe(() => isSaving)
            );
          }
          const status = await request(socket, "status");
          const closed = await request(socket, "close");
          await request(socket, "open");
          expect(wire).toBe("pending");
          expect(status.turn_running).toBe(true);
          expect(closed.turn_running).toBe(true);
          if (childStep === "cleared") {
            pending.splice(0);
            rows.push({
              type: "reset_boundary",
              id: "child-reset-1",
              parentId: null,
              timestamp: new Date().toISOString(),
            });
            await child.handlers.get("session_clear")?.({}, context);
            const answer = {
              role: "assistant",
              content: [{ type: "text", text: "A later answer in the same child." }],
              stopReason: "stop",
            };
            rows.push({ type: "message", message: answer });
            await child.handlers.get("message_end")?.({ message: answer }, context);
            for (let n = 0; n < 30; n++) await settle();
            expect((await request(socket, "status")).turn_running).toBe(false);
            expect(wire).toBe("not-now");
            expect((await request(socket, "close")).turn_running).toBe(false);
            await request(socket, "open");
          }
        } finally {
          gate.resolve();
          await child.handlers.get("session_shutdown")?.({}, context);
        }
      })
    );
  }
});
