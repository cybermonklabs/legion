import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { newestMessage, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { z } from "zod";
import {
  createDispatchFixture,
  DISPATCH_PROJECT,
  forwardToStack,
  useControllerDispatchServer,
} from "../test/controller-start-omp-dispatch-support";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  waitIdle,
} from "../test/controller-start-omp-support";

const { skip } = ompNatsGuard();
const { cleanup } = createControllerFixture();
const { startDispatchController } = createDispatchFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  useRowGuard(COLD_PANE_GUARD_MS);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
}, COLD_PANE_GUARD_MS);
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const sideTurnDirectories = useDispatchCliDirectories();
const agentSendDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's message that the listener hands from the controller's dead session to the session replacing it reaches the new session's model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const registered = z
      .record(z.string(), z.unknown())
      .parse(
        JSON.parse(
          await readFile(
            path.resolve(
              import.meta.dir,
              "../../contracts/fixtures/daemon-api/register-controller.json"
            ),
            "utf8"
          )
        )
      );
    let first: string | undefined;
    const { session, live, listener, controller } = await startDispatchController(
      handoverDirectories,
      {
        register: (body) => {
          const registering = typeof body.sessionId === "string" ? body.sessionId : "";
          first ??= registering;
          return Response.json(
            registering === first ? registered : { ...registered, replaces: first }
          );
        },
      }
    );

    listener.hold(controller);
    const words = `REQUEST-HANDED-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson<{ readonly id: string }>("POST", `/api/v1/agents/${controller}/messages`, {
      body: words,
      delivery: "steer",
    });
    await session.until("Dispatch's send of the person's message to the controller", () =>
      listener.held(controller).length > 0 ? true : undefined
    );

    await session.restart();
    const fresh = (await session.state()).sessionId;
    if (typeof fresh !== "string" || fresh === controller) {
      throw new Error(`the restart started no new session: ${String(fresh)}`);
    }
    const handed = await session.until("the listener's hand-over of the person's message", () =>
      listener.handovers.find((each) => each.from === controller)
    );
    expect(handed.to).toBe(fresh);
    const firstTurn = await session.nextTurn("the handed-over message's model request");
    firstTurn.reply("Read the handed-over message.");
    const answers = await session.until("the new session to settle the copy", () =>
      handed.copy.settled ? handed.copy.answers : undefined
    );
    expect(answers).toEqual(["done"]);
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
    expect(conversation(firstTurn.request).split(words)).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, and reaches the model after recovery",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const refusedDeliveries = 3;
    let unavailable = true;
    let storedPaths: ReadonlySet<string> = new Set();
    let refusedCalls = 0;
    const { session, live, listener, controller } = await startDispatchController(
      outageDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (unavailable && request.method === "GET" && storedPaths.has(url.pathname)) {
                refusedCalls += 1;
                return Response.json(
                  { code: "UNAVAILABLE", message: "Dispatch restarting" },
                  { status: 503 }
                );
              }
              return forwardToStack(upstream, request);
            },
          });
          cleanup.push(() => proxy.stop(true));
          return proxy.url.href;
        },
      }
    );
    listener.hold(controller);
    const words = "Please read the issue board after Dispatch comes back.";
    const sent = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "steer" }
    );
    storedPaths = new Set([`/api/v1/messages/${sent.id}`, `/api/v1/comments/${sent.id}`]);
    const frame = await session.until(
      "Dispatch's stored delivery",
      () => listener.held(controller)[0]
    );
    const delivery = listener.deliverUntilSettled(controller, frame, {
      deliveries: refusedDeliveries + 1,
      before: (attempt) => {
        unavailable = attempt <= refusedDeliveries;
        expect(session.turns).toHaveLength(0);
      },
    });
    const firstTurn = await session.nextTurn("the recovered request's model turn");
    expect(newestMessage(firstTurn.request.body)).toContain(words);
    firstTurn.reply("Read the recovered request.");
    const answers = await session.until("the request delivery to settle", () =>
      delivery.settled ? delivery.answers : undefined
    );
    expect(refusedCalls).toBeGreaterThanOrEqual(refusedDeliveries);
    expect(answers).toEqual(["nak", "nak", "nak", "done"]);
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's direct message and comment can start side turns whose replies reach Dispatch",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { session, live, controller } = await startDispatchController(sideTurnDirectories);
    const issue = await live.createIssue(DISPATCH_PROJECT, "A controller comment request");
    for (const resource of ["messages", "comments"] as const) {
      const words = `SIDE-${resource}-${randomUUID().slice(0, 8)}: please check the board.`;
      const reply = `ACK-${randomUUID().slice(0, 8)}`;
      const direct = resource === "messages";
      const { id } = await live.asPerson<{ readonly id: string }>(
        "POST",
        direct ? `/api/v1/agents/${controller}/messages` : `/api/v1/issues/${issue.key}/comments`,
        {
          body: words,
          delivery: "btw",
          ...(direct ? {} : { mentions: [{ target: `session:${controller}` }] }),
        }
      );
      const turn = await session.nextTurn(`the person's ${resource} side turn`);
      expect(conversation(turn.request)).toContain(words);
      turn.reply(reply);
      await session.until("the side turn's reply to reach Dispatch", async () => {
        const stored = await live.asPerson<unknown>("GET", `/api/v1/${resource}/${id}`);
        return JSON.stringify(stored).includes(reply) || undefined;
      });
      await waitIdle(session);
    }
    expect(session.turns).toHaveLength(2);
  }
);

test.skipIf(skip || !dispatchStackEnabled)(
  "an agent using a person's Dispatch credential reaches the controller as a card",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const { session, live, controller, dispatchURL } =
      await startDispatchController(agentSendDirectories);
    const { token } = await live.asPerson<{ readonly token: string }>(
      "POST",
      "/api/v1/me/agent-tokens",
      { name: "peer agent" }
    );
    const words = `PEER-MESSAGE-${randomUUID().slice(0, 8)}: please review the board.`;
    const sent = await fetch(
      `${dispatchURL}/api/v1/agents/${controller}/messages?session=ses-peer-agent`,
      {
        method: "POST",
        headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
        body: JSON.stringify({ body: words, delivery: "steer" }),
      }
    );
    const body: unknown = await sent.json();
    expect(sent.status, JSON.stringify(body)).toBe(201);
    const { id } = z.looseObject({ id: z.string() }).parse(body);

    const turn = await session.nextTurn("the turn woken by the agent's Dispatch card");
    expect(conversation(turn.request)).toContain(words);
    turn.reply("Read the agent's message.");
    await waitIdle(session);
    const cards = (await session.transcriptLines()).filter(
      (line) => line.includes('"custom_message"') && line.includes(words)
    );
    expect(cards).toHaveLength(1);
    const stored = await live.asPerson<unknown>("GET", `/api/v1/messages/${id}`);
    expect(JSON.stringify(stored)).not.toContain("The message was not sent");
  }
);
