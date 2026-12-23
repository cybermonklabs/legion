import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  dispatchCliLive,
  useDispatchCliDirectories,
} from "@legion/envoy-client/test/dispatch-cli-live";
import { type DispatchStack, dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { z } from "zod";
import {
  createDispatchFixture,
  DISPATCH_PROJECT,
  PEER_SESSION,
  useControllerDispatchServer,
} from "../test/controller-start-omp-dispatch-support";
import {
  COLD_PANE_GUARD_MS,
  conversation,
  createControllerFixture,
  newHold,
  START_MESSAGE,
  START_MESSAGE_JSON,
} from "../test/controller-start-omp-support";

const REQUEST_PERSON = "alice";
const { skip, setup } = ompNatsGuard();
const { cleanup, startDaemonController } = createControllerFixture();
const { dispatchListener, startCaseDispatch } = createDispatchFixture({
  cleanup,
  person: REQUEST_PERSON,
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const dispatchDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

test.skipIf(skip || !dispatchStackEnabled)(
  "a daemon-launched controller receives Dispatch requests, peer messages and side turns",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let stack: DispatchStack | undefined;
    const running = (): DispatchStack => {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      return stack;
    };
    const live = dispatchCliLive({
      stack: () => stack,
      session: PEER_SESSION,
      person: REQUEST_PERSON,
      spec: "",
      directories: dispatchDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const ready = newHold();
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        listener: listener.route,
        fault: listener.fault,
      },
      {
        environment: async (base) => {
          stack = await startCaseDispatch(dispatchDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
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
    // Send through Dispatch while the daemon still holds the startup sequence.
    const earlyWords = `REQUEST-DONE-${randomUUID().slice(0, 8)}: please look at the board.`;
    await live.asPerson("POST", `/api/v1/agents/${controller}/messages`, {
      body: earlyWords,
      delivery: "steer",
    });
    const frame = await session.until(
      "Dispatch's early delivery",
      () => listener.held(controller)[0]
    );
    const afterStart = Promise.withResolvers<void>();
    const delivering = listener.deliverUntilSettled(controller, frame, {
      deliveries: 2,
      before: (delivery) => {
        if (delivery === 2) return afterStart.promise;
      },
    });
    const earlyOutcome = await session.until(
      "the early request to wait in the relay",
      () => delivering.answers[0] ?? (session.turns.length > 0 ? "started a turn" : undefined)
    );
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

    // Messages that are no person's request, each a card whose wake starts a turn: an agent's
    // Envoy message on a topic that is not addressed to the controller, an agent's own Envoy
    // message to the controller's session, and a message an agent sends through Dispatch for its
    // person, whose actor's `act` names the agent. Dispatch does not accept that one as a person's
    // turn, so it stays a card, and the controller refuses it to no one.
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
      "/api/v1/me/agent-tokens",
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

    await session.restart();
    const fresh = (await session.state()).sessionId;
    if (typeof fresh !== "string" || fresh === controller) {
      throw new Error("the replacement did not start a new controller session");
    }
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first request of the replacement controller");
    renewed.reply("Start procedure done.");
    await settles("the replacement controller's startup turn to settle");

    // A person's side turn and a comment side turn each reach the model and get their replies
    // to Dispatch, once each passes the check against the copy Dispatch stored.
    const sideWords = `REQUEST-SIDE-${randomUUID().slice(0, 8)}: please check the board.`;
    const sideReply = `ACK-${randomUUID().slice(0, 8)}`;
    const side = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${fresh}/messages`,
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
      { body: commentWords, delivery: "btw", mentions: [{ target: `session:${fresh}` }] }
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
);
