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
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import { settle, useExtensionHarness } from "../test/extension-harness";
import { inRow, pushNatsStatus } from "../test/listener-stand-in";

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

async function request(path: string, command: string) {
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
    return response.parse(
      JSON.parse(await settled(`the admission socket's ${command} response`, promise))
    );
  } finally {
    socket.destroy();
  }
}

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
    const target: SubagentTopicTarget = {
      topics: new Map(),
      open: () => true,
      deliver: (frame) => {
        cards.push(frame.data);
      },
    };
    process.env.AGENT_ADMISSION_SOCKET = socket;
    try {
      const session = await bootConsumer("admission-subagent", {
        pendingWork: () => ({ turnRunning: false, backgroundJobs: 0, earliestWakeup: null }),
        directReplies: {
          sessionFile: parentFile,
          agents: {
            list: () => [],
            get: () => undefined,
            ensureLive: async (id, options) => {
              expect(id).toBe(childID);
              expect(options.parentSessionFile).toBe(parentFile);
              resuming.resolve();
              const attach = await release.promise;
              attach?.();
              return { id };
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
      release.resolve(() => relay.attachDirect(target, childID));
      await settle();
      expect(cards).toEqual([]);
      expect(session.replies(inbox)).not.toContain("done");

      await request(socket, "open");
      await until("the child's delivery acknowledgement", () =>
        session.replies(inbox).includes("done")
      );
      expect(cards).toEqual([message]);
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
      await session.reconnect();
      const reconnect = await until("the reconnect's registration", () => requests[1]);
      expect(reconnect.epoch).not.toBe(first.epoch);
      expect((await request(socket, "status")).mailbox_attached).toBe(false);

      first.reply(
        Response.json(
          { error: "topic not in project", reason: "topic_not_in_project", refused: [denied] },
          { status: 403 }
        )
      );
      const retry = await until(
        "the subscription attempt without the refused topic",
        () => requests[2]
      );
      expect(retry.topics).not.toContain(denied);
      expect(retry.epoch).toBe(reconnect.epoch);
      retry.reply(undefined);
      await settled("the subscription tool to take the retry's answer", following);
      expect((await request(socket, "status")).mailbox_attached).toBe(true);

      await session.reconnect();
      const newest = await until("the next reconnect's registration", () => requests[3]);
      expect(newest.epoch).not.toBe(reconnect.epoch);
      reconnect.reply(undefined);
      await settle();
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
