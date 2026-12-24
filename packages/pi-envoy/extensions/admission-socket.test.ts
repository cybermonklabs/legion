import { expect, test } from "bun:test";
import { createConnection } from "node:net";
import { join } from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { AdmissionGate, serveAdmissionSocket, UNAVAILABLE } from "@legion/envoy-client/admission-socket";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import { ledgerSeam, settle, useExtensionHarness } from "../test/extension-harness";
import { inRow, response as jsonResponse, pushNatsStatus } from "../test/listener-stand-in";

useExtensionHarness();
const socketScratch = temporaryDirectories("admit", {
  root: socketRoot("admission test", (root) => socketPathRefusal(join(root, "admit-XXXXXX", "s"))),
});

const response = z.object({
  turn_running: z.boolean(),
  background_jobs: z.number().int().nonnegative(),
  earliest_wakeup: z.number().int().nullable(),
  mailbox_attached: z.boolean(),
});

async function answer(path: string, command: string): Promise<string> {
  const socket = createConnection(path, () => socket.write(`${command}\n`));
  socket.setEncoding("utf8");
  try {
    const { promise, resolve, reject } = Promise.withResolvers<string>();
    let body = "";
    socket.on("data", (chunk) => {
      body += chunk;
    });
    socket.once("end", () => resolve(body));
    socket.once("error", reject);
    return await settled(`the admission socket's ${command} response`, promise);
  } finally {
    socket.destroy();
  }
}

async function request(path: string, command: string) {
  return response.parse(JSON.parse(await answer(path, command)));
}

test("actor park refuses an open or busy host, and open waits for mailbox reattachment", async () => {
  const socket = join(socketScratch(), "s");
  const gate = new AdmissionGate(() => {});
  let busy = false;
  let attached = true;
  const stop = await serveAdmissionSocket(
    socket,
    gate,
    () => ({
      turn_running: busy,
      background_jobs: 0,
      earliest_wakeup: null,
      mailbox_attached: attached,
    }),
    () => {},
    {
      park: async () => {
        attached = false;
      },
      beforeOpen: async () => {
        if (!attached) throw new Error("mailbox is still detached");
      },
    }
  );
  try {
    await expect(request(socket, "park")).rejects.toThrow();
    await request(socket, "close");
    busy = true;
    await expect(request(socket, "park")).rejects.toThrow();
    expect(attached).toBe(true);
    busy = false;
    expect(await request(socket, "park")).toMatchObject({ mailbox_attached: false });
    await expect(request(socket, "open")).rejects.toThrow();
    expect(gate.closed).toBe(true);
    attached = true;
    await request(socket, "open");
    expect(gate.closed).toBe(false);
  } finally {
    stop();
  }
});

test(
  "PID 1 can hold a relayed card without starting a turn and then let it through once",
  inRow(async () => {
    const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
    const socket = join(socketScratch(), "s");
    process.env.AGENT_ADMISSION_SOCKET = socket;
    try {
      let work: { turnRunning: boolean; backgroundJobs: number; earliestWakeup: string | null } = {
        turnRunning: true,
        backgroundJobs: 2,
        earliestWakeup: "2027-01-15T08:00:00.000Z",
      };
      const session = await bootConsumer("admission-socket", { pendingWork: () => work });
      const busy = {
        turn_running: true,
        background_jobs: 2,
        earliest_wakeup: 1_800_000_000_000,
        mailbox_attached: true,
      };
      expect(await request(socket, "status")).toEqual(busy);
      expect(await request(socket, "close")).toEqual(busy);
      work = { turnRunning: false, backgroundJobs: 0, earliestWakeup: null };

      const inbox = session.relay(9, peer("wait-for-open"));
      await until("receipt of the held card", () => session.replies(inbox).includes("received"));
      await settle();
      expect(session.cards("peer message wait-for-open")).toHaveLength(0);
      expect(session.replies(inbox)).not.toContain("done");
      expect(await request(socket, "status")).toEqual({
        turn_running: false,
        background_jobs: 0,
        earliest_wakeup: null,
        mailbox_attached: true,
      });

      await request(socket, "open");
      await until("the host to write the held card", () => session.replies(inbox).includes("done"));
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
    } finally {
      restore();
    }
  })
);

test(
  "a heartbeat cannot retry a withdrawn card while admission is closed",
  inRow(async () => {
    const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
    const socket = join(socketScratch(), "s");
    process.env.AGENT_ADMISSION_SOCKET = socket;
    try {
      const session = await bootConsumer("admission-withdrawn", {
        turn: "streaming",
        pendingWork: () => ({ turnRunning: true, backgroundJobs: 0, earliestWakeup: null }),
      });
      const inbox = session.relay(9, peer("withdrawn"));
      await until(
        "the host to queue the card",
        () => session.cards("peer message withdrawn").length
      );
      await request(socket, "close");
      await session.interrupt();
      await session.tick();
      expect(session.cards("peer message withdrawn")).toHaveLength(1);
      expect(session.replies(inbox)).not.toContain("done");

      await request(socket, "open");
      await until("the retried card to be written", () => session.replies(inbox).includes("done"));
      expect(session.cards("peer message withdrawn")).toHaveLength(2);
    } finally {
      restore();
    }
  })
);

test(
  "a subagent that finishes starting while admission is closed waits for open",
  inRow(async () => {
    const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
    const directory = socketScratch();
    const socket = join(directory, "s");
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
    process.env.AGENT_ADMISSION_SOCKET = socket;
    try {
      const session = await bootConsumer("admission-subagent", {
        pendingWork: () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null }),
        directReplies: {
          sessionFile: parentFile,
          agents: {
            list: () => [{ id: childID, kind: "sub", status: childRunning ? "running" : "idle" }],
            get: () => undefined,
            ensureLive: async (id, options) => {
              expect(id).toBe(childID);
              expect(options.parentSessionFile).toBe(parentFile);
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
      restore();
    }
  })
);

test(
  "mailbox attachment follows the attempt that the listener accepts",
  inRow(async () => {
    const restore = captureEnvironment(["AGENT_ADMISSION_SOCKET"]);
    const socket = join(socketScratch(), "s");
    process.env.AGENT_ADMISSION_SOCKET = socket;
    const denied = "notifications.team.admission-denied";
    const requests: {
      readonly epoch: string;
      readonly topics: readonly string[];
      readonly reply: (response: Response | undefined) => void;
    }[] = [];
    let hold = false;
    try {
      const session = await bootConsumer("admission-retry-epoch", {
        pendingWork: () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null }),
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
      restore();
    }
  })
);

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

const idleWork = () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null });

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
            const rejection = Promise.reject(rejected);
            // The host observes its original send promise before it returns it.
            void rejection.catch(() => undefined);
            sent.resolve();
            return rejection;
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
  "the registration heartbeat does not schedule an actor wake",
  withAdmissionSocket(async (socket) => {
    const origin = Date.parse("2027-01-15T08:00:00.000Z");
    const deadlines: number[] = [];
    const session = await bootConsumer("admission-housekeeping", {
      hostManagedInterval: (delayMs) => deadlines.push(origin + delayMs),
      setTimeout: (_callback, delayMs) => deadlines.push(origin + delayMs),
      pendingWork: () => ({
        ...idleWork(),
        earliestWakeup:
          deadlines.length === 0 ? null : new Date(Math.min(...deadlines)).toISOString(),
      }),
    });
    const quiet = await request(socket, "close");
    expect(quiet.turn_running).toBe(false);
    expect(quiet.earliest_wakeup).toBeNull();
    await request(socket, "open");
    await session.tick();

    session.context.setTimeout(() => undefined, 15 * 60_000);
    expect((await request(socket, "close")).earliest_wakeup).toBe(1_800_000_900_000);
  })
);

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
    expect((await request(socket, "status")).turn_running).toBe(false);
  })
);

// A host without the pending-work method or the agent list cannot say whether the actor is busy,
// so every command gets the unavailable answer and admission stays open: the card still reaches
// the host with its turn.
for (const [missing, options] of [
  ["pending-work method", {}],
  ["agent list", { pendingWork: idleWork, listAgents: false as const }],
] as const) {
  test(
    `admission refuses to report idle without the host's ${missing}`,
    withAdmissionSocket(async (socket) => {
      const session = await bootConsumer("admission-unavailable", options);
      expect(await answer(socket, "status")).toBe(UNAVAILABLE);
      expect(await answer(socket, "close")).toBe(UNAVAILABLE);
      const inbox = session.relay(9, peer("still-admitted"));
      await until("the host to write the card", () => session.replies(inbox).includes("done"));
      const cards = session.cards("peer message still-admitted");
      expect(cards).toHaveLength(1);
      expect(cards[0]?.options).toMatchObject({ triggerTurn: true });
      expect(await answer(socket, "open")).toBe(UNAVAILABLE);
    })
  );
}

test(
  "admission does not turn an unreadable timer into no wake deadline",
  withAdmissionSocket(async (socket) => {
    let earliestWakeup: string | null = null;
    await bootConsumer("admission-unreadable-timer", {
      pendingWork: () => ({ ...idleWork(), earliestWakeup }),
    });
    expect((await request(socket, "status")).earliest_wakeup).toBeNull();
    earliestWakeup = "not a timestamp";
    expect(await answer(socket, "status")).toBe(UNAVAILABLE);
    expect(await answer(socket, "close")).toBe(UNAVAILABLE);
  })
);
