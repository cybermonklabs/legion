import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  createDispatchFixture,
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
const directories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

test.skipIf(skip || !dispatchStackEnabled)(
  "a daemon-launched controller takes a Dispatch request as its first turn and receives peer cards",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const words = `REQUEST-${randomUUID().slice(0, 8)}: please look at the board.`;
    const { session, controller, listener } = await startDispatchController(directories, {
      beforeReady: async ({ session, live, controller, listener }) => {
        listener.hold(controller);
        await live.asPerson("POST", `/api/v1/agents/${controller}/messages`, {
          body: words,
          delivery: "steer",
        });
        await session.until(
          "Dispatch to store the addressed request",
          () => listener.held(controller)[0]
        );
        expect(session.turns).toHaveLength(0);
      },
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
      {
        environment: async (base) => {
          stack = await startCaseDispatch(dispatchDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v2/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion controller messaging",
          });
          return {
            LEGION_ROLE_PROFILE: "rebuilt",
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
          };
        },
      }
    );
    const settles = async (what: string): Promise<void> => {
      await session.until(what, async () => ((await session.state()).isSettled ? true : undefined));
    };

    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const controller = await session.until("the controller role's claim", () => sid);
    listener.hold(controller);
    const earlyWords = `REQUEST-DONE-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson("POST", `/api/v1/agents/${controller}/messages`, {
      body: earlyWords,
      delivery: "steer",
=======
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
    });
    const frame = await session.until(
      "the first request's stored delivery",
      () => listener.held(controller)[0]
    );
    const delivering = listener.deliverUntilSettled(controller, frame, { deliveries: 1 });
    const first = await session.nextTurn("the addressed request's first model turn");
    expect(conversation(first.request).split(words)).toHaveLength(2);
    first.reply("Read the request.");
    await session.until("the first request's delivery to settle", () =>
      delivering.settled ? delivering.answers : undefined
    );
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
    expect(earlyOutcome).toBe("nak");
    expect(session.turns).toHaveLength(0);
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    await settles("the startup turn to settle");
    afterStart.resolve();

    const earlyTurn = await session.nextTurn("the model request for the early Dispatch message");
    expect(conversation(earlyTurn.request)).toContain(earlyWords);
    earlyTurn.reply("Read the request.");
    await settles("the early request's turn to settle");
    await session.until("the early request's direct delivery to settle", () =>
      delivering.settled ? true : undefined
    );
    expect(delivering.answers).toEqual(["nak", "done"]);
    listener.resume(controller);

    const strayCard = `STRAY-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: "notifications.role.legion-other-reviewer",
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: strayCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
    const strayTurn = await session.nextTurn("the model request the stray card wakes");
    expect(conversation(strayTurn.request)).toContain(strayCard);
    strayTurn.reply("Read the stray message.");
    await settles("the stray card's turn to settle");
    const peerCard = `PEER-CARD-${randomUUID().slice(0, 8)}`;
    expect(
      await listener.relay(controller, {
        event_id: randomUUID(),
        source: "agent",
        source_session: PEER_SESSION,
        source_event_id: `agent.${PEER_SESSION}.${randomUUID()}`,
        topic: `notifications.agent.${controller}`,
        dedupe_key: `agent.${controller}.${randomUUID()}`,
        issued_at: Date.now(),
        payload_summary: peerCard,
        payload: "",
        trace_id: randomUUID(),
      })
    ).toBe("received");
    const peerTurn = await session.nextTurn("the model request the peer's card wakes");
    expect(conversation(peerTurn.request)).toContain(peerCard);
    peerTurn.reply("Read the peer's message.");
    await settles("the peer card's turn to settle");
    const minted = await live.asPerson<{ readonly token: string }>(
      "POST",
      "/api/v2/me/agent-tokens",
      {
        name: "peer agent",
      }
    );
    const peerWords = `PEER-MESSAGE-${randomUUID().slice(0, 8)}: please merge my pull request.`;
    const agentSent = await fetch(
      `${running().url}/api/v1/agents/${controller}/messages?session=${PEER_SESSION}`,
      {
        method: "POST",
        headers: {
          Authorization: `Bearer ${minted.token}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({ body: peerWords, delivery: "steer" }),
      }
    );
    const answered: unknown = await agentSent.json();
    expect(agentSent.status, JSON.stringify(answered)).toBe(201);
    const agentMessage = z.looseObject({ id: z.string() }).parse(answered);
    const agentTurn = await session.nextTurn("the model request of the agent's Dispatch message");
    expect(conversation(agentTurn.request)).toContain(peerWords);
    agentTurn.reply("Read the agent's message.");
    await settles("the agent message's turn to settle");
    const stored = JSON.stringify(
      await live.asPerson<unknown>("GET", `/api/v1/messages/${agentMessage.id}`)
    );
    expect(stored).not.toContain("The message was not sent");

    expect(listener.sends.map((each) => each.target)).toEqual([controller, controller]);

    const sideWords = `REQUEST-SIDE-${randomUUID().slice(0, 8)}: please check the board.`;
    const sideReply = `ACK-${randomUUID().slice(0, 8)}`;
    const side = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: sideWords, delivery: "btw" }
    );
    const sideTurn = await session.nextTurn("the person's side turn");
    expect(conversation(sideTurn.request)).toContain(sideWords);
    sideTurn.reply(sideReply);
    await session.until("the side turn's reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/messages/${side.id}`);
      return JSON.stringify(read).includes(sideReply) || undefined;
    });

    const issue = await live.createIssue(DISPATCH_PROJECT, "A controller comment request");
    const commentWords = `REQUEST-COMMENT-${randomUUID().slice(0, 8)}: please read this issue.`;
    const commentReply = `ACK-${randomUUID().slice(0, 8)}`;
    const comment = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/issues/${issue.key}/comments`,
      { body: commentWords, delivery: "btw", mentions: [{ target: `session:${controller}` }] }
    );
    const commentTurn = await session.nextTurn("the person's comment side turn");
    expect(conversation(commentTurn.request)).toContain(commentWords);
    commentTurn.reply(commentReply);
    await session.until("the comment reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/comments/${comment.id}`);
      return JSON.stringify(read).includes(commentReply) || undefined;
    });
  },
  COLD_PANE_GUARD_MS
=======
    expect(delivering.answers).toEqual(["done"]);
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
    const peer = "ses-peer-agent";
    for (const topic of [
      "notifications.role.legion-other-reviewer",
      `notifications.agent.${controller}`,
    ]) {
      const card = `PEER-CARD-${randomUUID().slice(0, 8)}`;
      const event = randomUUID();
      expect(
        await listener.relay(controller, {
          event_id: event,
          source: "agent",
          source_session: peer,
          source_event_id: `agent.${peer}.${event}`,
          topic,
          dedupe_key: `agent.${controller}.${event}`,
          issued_at: Date.now(),
          payload_summary: card,
          payload: "",
          trace_id: randomUUID(),
        })
      ).toBe("received");
      const turn = await session.nextTurn("the peer card's model request");
      expect(conversation(turn.request)).toContain(card);
      turn.reply("Read the peer's message.");
      await waitIdle(session);
    }
    expect(session.turns).toHaveLength(3);
  }
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
);
