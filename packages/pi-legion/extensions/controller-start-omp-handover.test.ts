import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { slackMentionTopic } from "@legion/contracts";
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
} from "../test/controller-dispatch-omp-support";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  type DaemonController,
  newHold,
  SLACK_CHANNEL,
  settledOn,
} from "../test/controller-start-omp-support";

const { skip, setup } = ompNatsGuard();
const { cleanup, controllerInbound, startController, startDaemonController } =
  createControllerFixture();
const { startDispatchController } = createDispatchFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const sideTurnDirectories = useDispatchCliDirectories();
const agentSendDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

// A person writes to the controller just before its process dies, and the daemon starts a new
// session in its place. The new session's registration names the session it replaces
// (`replaces`, as the daemon names the session its controller abandoned: replacedSession in
// packages/daemon/internal/api/claims.go), so its role claim names it as `previous_session_id`.
// The listener copies the message the dead session never read to the new session's agent
// subject, its Dispatch delivery unchanged (handOverDirectFrame in
// packages/envoy/cmd/listener/role_handover.go), and names the new session as that session's
// successor (GET /v1/sessions/<session>/successors), which Dispatch reads to let the new session
// answer the delivery (lookUpRoleHolderReply in
// packages/envoy/internal/dispatch/api/role_route_reply.go). The request is the person's, so the
// new session checks the copy against the one Dispatch stored, which names the dead session as
// its recipient and the new one as its successor, settles it, and takes it as its turn.
//
// The listener stand-in holds the real Dispatch message and relays its copy as soon as the
// successor claims. Settling on the first delivery proves the copy needs no intervening prompt.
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

    // The daemon starts a new session in place of the process that died.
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
    expect(newestMessage(firstTurn.request.body)).toContain(words);
    firstTurn.reply("Read the handed-over message.");
    const answers = await session.until("the new session to settle the copy", () =>
      handed.copy.settled ? handed.copy.answers : undefined
    );
    expect(answers).toEqual(["done"]);
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch answers 503 to the read of a person's stored message for the first three deliveries of
// its frame, as a Dispatch that restarts does. The controller cannot check the frame against the
// copy Dispatch stored, so it sends the frame back to the relay each time, and takes it as its turn
// once the read answers.
test.skipIf(skip || !dispatchStackEnabled)(
  "a person's request waits in the relay while Dispatch cannot answer the read of its stored copy, and reaches the model after recovery",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const refusedDeliveries = 3;
    let unavailable = true;
    let threadPath: string | undefined;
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
              if (unavailable && request.method === "GET" && url.pathname === threadPath) {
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
    threadPath = `/api/v1/messages/${sent.id}`;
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
  },
  COLD_PANE_GUARD_MS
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
  },
  COLD_PANE_GUARD_MS
);

async function waitIdle(session: DaemonController): Promise<void> {
  await session.until("the controller to settle", async () =>
    (await session.state()).isSettled ? true : undefined
  );
}

// Aborting the first card's turn must leave the session able to receive another card.
test.skipIf(skip)(
  "RPC abort interrupts the first card's turn and a fresh Envoy card still reaches the model",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController({
      ready,
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const claimed = await session.until("the controller role's claim", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const card = inbound.storeCard(claimed, "abort");
    await card.deliver(claimed);
    ready.release();
    const first = await session.nextTurn("the first card's model request");
    expect(conversation(first.request)).toContain(card.summary);
    await session.abort();
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);

    const next = inbound.storeCard(claimed, "after-abort");
    await next.deliver(claimed);
    const wake = await session.nextTurn("the fresh card's model request");
    expect(conversation(wake.request)).toContain(next.summary);
    wake.reply("Read the fresh card.");
    await waitIdle(session);
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// A pending or omitted claim does not stop a person from starting a turn.
for (const variant of ["the start claim never answers", "the start command never runs"] as const) {
  test.skipIf(skip)(
    `the operator can start the first turn when ${variant}`,
    async () => {
      useRowGuard(COLD_PANE_GUARD_MS);
      const startupHold = newHold();
      const registration = newHold();
      const session = await startController(
        {
          startupHold,
          register: async () => {
            await registration.wait();
            return Response.json({ error: "case over" }, { status: 503 });
          },
        },
        variant === "the start command never runs" ? CONTROLLER_ARGS.slice(0, -1) : CONTROLLER_ARGS
      );
      cleanup.push(async () => registration.release());
      cleanup.push(async () => startupHold.release());
      await session.until("both controller extensions to start", () =>
        startupHold.reached() ? true : undefined
      );
      startupHold.release();
      if (variant === "the start claim never answers") {
        await session.until("the start claim to reach the daemon", () =>
          registration.reached() ? true : undefined
        );
      }
      const typed = `TYPED-${randomUUID().slice(0, 8)}`;
      session.terminal.write(typed);
      await session.shows("the typed text in the composer", typed);
      expect(session.turns).toHaveLength(0);
      session.terminal.write("\r");
      const first = await session.nextTurn("the operator's first turn's model request");
      expect(conversation(first.request)).toContain(typed);
      first.reply("Typed message answered.");
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

// A Slack mention is stored during a consumer outage, replayed once after registration
// returns, then ignored once the session loses the role that owned its subscription.
test.skipIf(skip)(
  "a Slack mention is read once after registration returns, and the mention lane closes when the role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const mentions = slackMentionTopic(SLACK_CHANNEL);
    const inbound = await controllerInbound(setup().nats);
    const ready = newHold();
    const registered: { topics: readonly string[]; roleTopics: readonly string[] }[] = [];
    /** Every topic a removal from the registry named (`/v1/interests/unsubscribe`). */
    const unregistered: string[] = [];
    /** How many registrations the listener refused while the session had no consumer. */
    let refusals = 0;
    let lapsed = false;
    let otherHolder: string | undefined;
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        onRegistration: (_claimed, topics, roleTopics) => {
          if (!lapsed) {
            registered.push({ topics, roleTopics });
            return undefined;
          }
          refusals += 1;
          return Response.json(
            { error: "consumer_error: this session has no consumer" },
            { status: 503 }
          );
        },
        onUnsubscribe: (topics) => unregistered.push(...topics),
        roleHeldBy: () => otherHolder,
      },
      { slackChannels: [SLACK_CHANNEL], heartbeatMs: 250 }
    );
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const subscribed = await session.until("the role-owned mention registration", () =>
      registered.find(
        ({ topics, roleTopics }) => topics.includes(mentions) && roleTopics.includes(mentions)
      )
    );
    expect(
      subscribed.topics.some((topic) => /^notifications\.legion\..*\.controller$/.test(topic))
    ).toBe(false);
    ready.release();

    let answered = 0;
    const read = async (what: string, text: string): Promise<void> => {
      for (;;) {
        const next = await session.until(what, async () => {
          if (session.turns.length > answered) return "request";
          return session.turns.some(({ request }) => conversation(request).includes(text)) &&
            (await session.state()).isSettled
            ? "settled"
            : undefined;
        });
        if (next === "settled") return;
        answered += 1;
        (await session.nextTurn(`model request ${answered}`)).reply(`Reply ${answered}.`);
      }
    };

    // The listener can give this session no consumer: every registration from here is refused,
    // and nothing is relayed to it. The mention is stored inside that window, as the stream holds
    // what it stores while nothing reads the session's consumer.
    lapsed = true;
    await session.until("a registration refused while the session has no consumer", () =>
      refusals > 0 ? true : undefined
    );
    const mention = inbound.storeMention(SLACK_CHANNEL);
    await session.until("a second refusal, with the mention stored behind it", () =>
      refusals > 1 ? true : undefined
    );
    lapsed = false;
    const lapsedUntil = registered.length;
    await session.until("the registration the listener accepts again", () =>
      registered.slice(lapsedUntil).find(({ topics }) => topics.includes(mentions))
    );

    // The relay restarts at its ack floor: the frame the stream held goes out, and the same
    // frame again behind it, which the session has written by then.
    await mention.deliver(claimed);
    await mention.deliver(claimed, 2);
    await read("the mention stored while registration had lapsed", mention.summary);

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    // The redelivery did not create a second card.
    const mentionWritten = await written(mention.summary);
    expect(mentionWritten).toHaveLength(1);
    expect(mentionWritten[0]).toContain('"custom_message"');

    // The heartbeat's re-assertion sees a new holder and removes the role-owned topic.
    otherHolder = "ses-controller-start-other";
    await session.until("the mention topic taken out of the registry", () =>
      unregistered.includes(mentions) ? true : undefined
    );
    const ended = registered.length;
    const after = await session.until("a registration without the mention topic", () =>
      registered.slice(ended).find(({ topics }) => !topics.includes(mentions))
    );
    expect(after.topics).toContain(`notifications.agent.${claimed}`);
    expect(after.roleTopics).not.toContain(mentions);

    // A deliberately misrouted frame must not enter the old holder's transcript or model.
    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    await read("the deliberate prompt after the role ended", probe);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  },
  COLD_PANE_GUARD_MS
);
