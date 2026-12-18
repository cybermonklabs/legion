import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  dispatchCliLive,
  useDispatchCliDirectories,
} from "@legion/envoy-client/test/dispatch-cli-live";
import { type DispatchStack, dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { HANDOFF_PROMPT } from "@legion/pi-shared/context-request";
import {
  describeDifference,
  firstRequestDifference,
  ompNatsGuard,
  ownMessages,
  textsOf,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { z } from "zod";
import { REREAD_MARKER } from "../src/controller-open-records";
import {
  type ClosedRequest,
  closeRequest,
  createRecordsFixture,
  DISPATCH_PROJECT,
  expectTheRecords,
  fileRequest,
  PEER_SESSION,
  type PersonRequest,
  placesOutsideTheReread,
  REREAD_OFF_EXTENSION,
  recordProof,
  rereadArm,
  rereadIn,
  useControllerDispatchServer,
} from "../test/controller-start-omp-records-support";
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
const { dispatchListener, startCaseDispatch } = createRecordsFixture({
  cleanup,
  person: REQUEST_PERSON,
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const recordsDirectories = useDispatchCliDirectories();
const dispatchServer = useControllerDispatchServer();

test.skipIf(skip || !dispatchStackEnabled)(
  "a person's requests are labelled issues on a real Dispatch, and the first model request after a compaction, a resume and a new session holds the open one and the ones closed since the last read with their outcomes",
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
      directories: recordsDirectories,
    });
    const listener = await dispatchListener(setup().nats);
    const rereadOff = path.join(recordsDirectories.state, "reread-off.ts");
    const rereadOffFrom = path.join(recordsDirectories.state, "reread-off-from");
    if (rereadArm === "off") await writeFile(rereadOff, REREAD_OFF_EXTENSION);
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
        config: ["compaction:", "  keepRecentTokens: 1"],
      },
      {
        extensions: rereadArm === "off" ? [rereadOff] : [],
        environment: async (base) => {
          stack = await startCaseDispatch(recordsDirectories, base);
          cleanup.push(() => running().stop());
          await live.asPerson("POST", "/api/v1/projects", {
            key: DISPATCH_PROJECT,
            name: "Legion open records",
          });
          return {
            LEGION_ROLE_PROFILE: "rebuilt",
            DISPATCH_URL: running().url,
            DISPATCH_TOKEN: running().token,
            LEGION_TEST_REREAD_OFF_FROM: rereadOffFrom,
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
    const early = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: earlyWords, delivery: "steer" }
    );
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
    // The process's first request reads the records, and the project holds none yet.
    expect(rereadIn(start.request).rereads.at(-1)).toContain("- None is open.");
    start.reply("Start procedure done.");
    await settles("the startup turn to settle");
    afterStart.resolve();

    // Three requests a person sends: each is the turn it starts, and the controller files each as
    // an issue with the label before it ends the turn.
    const requests: PersonRequest[] = [];
    for (const label of ["DONE", "DECLINED", "OPEN"]) {
      const words =
        label === "DONE"
          ? earlyWords
          : `REQUEST-${label}-${randomUUID().slice(0, 8)}: please look at the board.`;
      const sent =
        label === "DONE"
          ? early
          : await live.asPerson<{ readonly id: string }>(
              "POST",
              `/api/v1/agents/${controller}/messages`,
              { body: words, delivery: "steer" }
            );
      const turn = await session.nextTurn(`the model request of the person's ${label} request`);
      await recordProof({
        when: `the model request of the person's ${label} request`,
        message: sent.id,
      });
      expect(rereadIn(turn.request).rest).toContain(words);
      const key = await fileRequest(live, controller, words);
      requests.push({ words, key });
      turn.reply(`Filed ${key}.`);
      await settles(`the turn of the ${label} request to settle`);
      if (label === "DONE") {
        await session.until("the early request's direct delivery to settle", () =>
          delivering.settled ? true : undefined
        );
        expect(delivering.answers).toEqual(["nak", "done"]);
        listener.resume(controller);
      }
    }
    const [done, declined, open] = requests;
    if (done === undefined || declined === undefined || open === undefined) {
      throw new Error("three requests were sent");
    }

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
    await recordProof({ when: "the agent's message, as Dispatch reads it", message: stored });
    expect(stored).not.toContain("The message was not sent");
    const probe = `PROMPT-AFTER-PEERS-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const probed = await session.nextTurn("the daemon prompt's model request after the peers");
    expect(rereadIn(probed.request).rest).toContain(probe);
    // The texts outside the re-read that carry the open request's words before the compaction:
    // the turn it started, and pi-envoy's reference of what people wrote to this session in the
    // last 72 hours, which it reads from Dispatch by the session's id.
    const carriersBefore = placesOutsideTheReread(rereadIn(probed.request).rest, open.words).length;
    await recordProof({ when: "the last model request before the compaction", carriersBefore });
    probed.reply("Prompt answered.");
    await settles("the daemon prompt's turn to settle");
    // One turn each: the start, the three requests, the stray card, the peer's card, the agent's
    // Dispatch message and the prompt.
    expect(session.turns).toHaveLength(8);

    // The controller closes two, as its job says it closes a record: with its outcome.
    const closed: ClosedRequest[] = [
      { ...done, outcome: `done: the board shows it (${randomUUID().slice(0, 8)})` },
      {
        ...declined,
        outcome: `declined: the project holds no such board (${randomUUID().slice(0, 8)})`,
      },
    ];
    for (const each of closed) await closeRequest(live, controller, each.key, each.outcome);

    // The compaction, and the daemon's next prompt.
    if (rereadArm === "off") await writeFile(rereadOffFrom, "");
    const summary = `SUMMARY-${randomUUID().slice(0, 8)}: the controller handled the turns before.`;
    const asked = session.turns.length;
    let compactionEnded = false;
    const compacting = session.compact().finally(() => {
      compactionEnded = true;
    });
    await session.until("the compaction to end", () => {
      for (const turn of session.turns.slice(asked)) turn.reply(summary);
      return compactionEnded ? true : undefined;
    });
    await compacting;
    expect(session.turns.length).toBeGreaterThan(asked);
    for (let index = asked; index < session.turns.length; index += 1) {
      await session.nextTurn("a request of the compaction");
    }
    const afterCompaction = `PROMPT-AFTER-COMPACTION-${randomUUID().slice(0, 8)}`;
    session.deliver(afterCompaction);
    const compacted = await session.nextTurn("the first model request after the compaction");
    // The re-read goes after the request's last message, the daemon's prompt.
    expect(rereadIn(compacted.request).rest).toContain(afterCompaction);
    expect(conversation(compacted.request)).toContain(summary);
    // The compaction summarized the turn the open request started, so fewer texts outside the
    // re-read carry its words than before it. The two closes came after the read at the start, so
    // this read names them with their outcomes.
    const carriersAfter = await expectTheRecords(
      compacted.request,
      open,
      closed,
      "after the compaction",
      { only: false, closedShown: true }
    );
    expect(carriersAfter).toBeLessThan(carriersBefore);
    compacted.reply("Prompt after the compaction answered.");
    await settles("the turn after the compaction to settle");

    // The process dies and the daemon resumes the session, then gives it its start prompt. The
    // session records the read after the compaction, and the two closes came before it.
    await session.restart(["--resume", controller]);
    expect((await session.state()).sessionId).toBe(controller);
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first model request after the resume");
    await expectTheRecords(resumed.request, open, closed, "after the resume", {
      only: false,
      closedShown: false,
    });
    resumed.reply("Start procedure done after the resume.");
    await settles("the resumed start turn to settle");

    // The process dies and the daemon starts a new session, which holds no transcript of any
    // request and no read of its own: the records on Dispatch are all it has, and it reads the
    // closes of the day before.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    expect(typeof fresh === "string" && fresh !== controller).toBe(true);
    session.deliver(START_MESSAGE);
    const renewed = await session.nextTurn("the first model request of the new session");
    // A new session's id reads no answers of the old one's, so the re-read is the one path here.
    await expectTheRecords(renewed.request, open, closed, "of the new session", {
      only: true,
      closedShown: true,
    });
    renewed.reply("Start procedure done in the new session.");
    await settles("the new session's start turn to settle");

    // No message of the person's but the three, and the agent's.
    expect(listener.sends.map((each) => each.target)).toEqual([
      controller,
      controller,
      controller,
      controller,
    ]);

    // A person's side turn and a comment side turn each reach the model and get their replies
    // to Dispatch, once each passes the check against the copy Dispatch stored.
    if (typeof fresh !== "string") throw new Error("the replacement has no session id");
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

// The handoff converts the conversation the main loop's requests sent and adds its own prompt
// after it, so the provider reads the cache those requests wrote only as far as the handoff's
// request repeats them byte for byte. The controller's start request ends with the re-read
// message, here the one a read with no Dispatch to reach gives, so the handoff repeats that
// request only where it carries that message at the place the start request carried it, and adds
// no re-read of its own. Under `keepRecentTokens: 1` the handoff has the start turn to summarize:
// it refuses a conversation it would keep whole.
test.skipIf(skip)(
  "L11: the handoff's request repeats the controller's main request before it through the re-read message that request carried",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const ready = newHold();
    const session = await startDaemonController({
      ready,
      config: ["compaction:", "  keepRecentTokens: 1"],
    });
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    ready.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    const sent = rereadIn(start.request).rereads;
    expect(sent).toHaveLength(1);
    expect(textsOf(ownMessages(start.request.body).at(-1))[0]).toStartWith(REREAD_MARKER);
    start.reply("Start procedure done.");
    await session.until("the start turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );

    const handingOff = session.handoff();
    const handoff = await session.nextTurn("the handoff's model request");
    handoff.reply("Handoff document: the controller has started and holds no open record.");
    await handingOff;
    expect(textsOf(ownMessages(handoff.request.body).at(-1))[0]).toStartWith(HANDOFF_PROMPT);
    expect(
      describeDifference(firstRequestDifference(start.request.body, handoff.request.body))
    ).toBeUndefined();
    expect(rereadIn(handoff.request).rereads).toEqual(sent);
  },
  COLD_PANE_GUARD_MS
);
