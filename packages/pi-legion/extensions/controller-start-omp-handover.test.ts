import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { legionControllerNoticeSubject, slackMentionTopic } from "@legion/contracts";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import {
  describeDifference,
  firstRequestDifference,
  newestMessage,
  ompNatsGuard,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { z } from "zod";
import { REQUEST_LABEL, SUMMARY_LIMIT } from "../src/controller-open-records";
import {
  createRecordsFixture,
  fileRequest,
  forwardToStack,
  RELAY_FAILURES_BEFORE_NOTICE,
  recordProof,
  rereadIn,
  useControllerDispatchServer,
} from "../test/controller-start-omp-records-support";
import {
  answerTurnsUntil,
  answerUntilWordsReachTheModel,
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  newHold,
  PROJECT,
  SLACK_CHANNEL,
  START_MESSAGE,
  START_MESSAGE_JSON,
  settledOn,
  WAKE_ONE,
  WAKE_TEXT,
} from "../test/controller-start-omp-support";

const { skip, setup } = ompNatsGuard();
const { cleanup, controllerInbound, startController, startDaemonController } =
  createControllerFixture();
const { startRecordsController } = createRecordsFixture({
  cleanup,
  person: "alice",
  server: () => dispatchServer(),
});
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);
const handoverDirectories = useDispatchCliDirectories();
const outageDirectories = useDispatchCliDirectories();
const refusedReadDirectories = useDispatchCliDirectories();
const lateRegistrationDirectories = useDispatchCliDirectories();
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
// Dispatch and the person's message are the real server's, sent as a person sends it. What stands
// in is the listener (`dispatchListener`): its store of the message while no consumer reads it,
// its copy at the claim, its successor answer, and its relay's redelivery of a copy the session
// sends back. The copy lands at the claim, before the new session's start turn, and the session
// sends it back while its start turn is still to run (the startup mark, `checkControllerRequest`
// in packages/pi-envoy/extensions/envoy.ts). The listener delivers it again only after a wait of
// its own (`relayNakDelayFor`, 1 s and then doubling), which outlasts that hold; the stand-in
// delivers it again once the new session's start turn has reached the model, the moment the hold
// has ended, so the copy is taken whatever the machine's load makes of the time between the claim
// and that turn. A session that kept sending the copy back after its start turn still answers
// `nak` to every delivery the case allows, and fails the row.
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
    const { session, live, listener, controller, taken } = await startRecordsController(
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

    listener.redeliverHandoversWhen(() =>
      session.until("the new session's start turn at the model", () =>
        session.turns.length > taken ? true : undefined
      )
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

    // The process dies, and the daemon starts a new session, then gives it its start prompt.
    await session.restart();
    const fresh = (await session.state()).sessionId;
    if (typeof fresh !== "string" || fresh === controller) {
      throw new Error(`the restart started no new session: ${String(fresh)}`);
    }
    session.deliver(START_MESSAGE);
    const handed = await session.until("the listener's hand-over of the person's message", () =>
      listener.handovers.find((each) => each.from === controller)
    );
    expect(handed.to).toBe(fresh);
    const answered = await answerTurnsUntil(
      session,
      taken,
      "the new session to settle the copy of the person's message",
      () => (handed.copy.settled ? handed.copy.answers : undefined)
    );
    expect(answered.value.at(-1)).toBe("done");
    await answerUntilWordsReachTheModel(session, answered.next, words);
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
    let unavailable = true;
    let threadPath: string | undefined;
    let refusedCalls = 0;
    const { session, live, listener, controller, taken } = await startRecordsController(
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
      deliveries: RELAY_FAILURES_BEFORE_NOTICE + 1,
      before: (attempt) => {
        unavailable = attempt <= RELAY_FAILURES_BEFORE_NOTICE;
      },
    });
    const answered = await answerTurnsUntil(session, taken, "the request delivery to settle", () =>
      delivery.settled ? delivery.answers : undefined
    );
    expect(refusedCalls).toBeGreaterThanOrEqual(RELAY_FAILURES_BEFORE_NOTICE);
    expect(answered.value).toEqual(["nak", "nak", "nak", "done"]);
    await answerUntilWordsReachTheModel(session, answered.next, words);
  },
  COLD_PANE_GUARD_MS
);

// Dispatch refuses the re-read's reads of the labelled issues from the controller's start on, and
// answers them once more from its second prompt. The start turn's request says that the open
// records could not be read, never that none is open, and the next request, which the failed read
// left due, reads them again and names the record the controller filed meanwhile.
test.skipIf(skip || !dispatchStackEnabled)(
  "a re-read that Dispatch refuses says that the records could not be read, and the next request reads them again",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    let refusing = true;
    let refusedReads = 0;
    const { session, live, controller, taken } = await startRecordsController(
      refusedReadDirectories,
      {
        dispatchURL: async (upstream) => {
          const proxy = Bun.serve({
            hostname: "127.0.0.1",
            port: 0,
            fetch(request) {
              const url = new URL(request.url);
              if (
                refusing &&
                request.method === "GET" &&
                url.pathname === "/api/v1/issues" &&
                url.searchParams.get("label") === REQUEST_LABEL
              ) {
                refusedReads += 1;
                return Response.json(
                  { code: "FORBIDDEN", error: "The issue list is closed to this token" },
                  { status: 403 }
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
    const start = session.turns[taken - 1];
    if (start === undefined) throw new Error("the controller made no start request");
    const failed = rereadIn(start.request).rereads.at(-1);
    await recordProof({
      when: "the start request under the refused read",
      newest: failed ?? null,
    });
    expect(refusedReads).toBeGreaterThan(0);
    expect(failed).toContain("could not be read");
    expect(failed).not.toContain("None is open");

    refusing = false;
    // Long enough that Dispatch's answer to the re-read's list is past the 1 KiB it gzips from
    // (`compressAnswers`) whatever else the row holds, so the read through the case's proxy is a
    // compressed answer every time (`forwardToStack`), and within the re-read's cut
    // (`SUMMARY_LIMIT`), which shows the words whole.
    const words = `REQUEST-AFTER-REFUSAL-${randomUUID().slice(0, 8)}: please look at the board. ${"Each open card needs its owner named and its next step written down before the review. ".repeat(4).trimEnd()}`;
    expect(words.length).toBeLessThanOrEqual(SUMMARY_LIMIT);
    const key = await fileRequest(live, controller, words);
    const prompt = `PROMPT-AFTER-REFUSAL-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const next = await session.nextTurn("the model request after the refused re-read");
    const read = rereadIn(next.request).rereads.at(-1);
    await recordProof({ when: "the request after the refused read", newest: read ?? null });
    expect(read).toContain(`- dispatch://${key} · `);
    expect(read).toContain(words);
    next.reply("Prompt answered.");
    await session.until("the prompt's turn to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
  },
  COLD_PANE_GUARD_MS
);

// The daemon relaunches its controller in the same session, and the new process registers again
// before it claims its role and reports ready. No main-loop request goes out until the daemon
// answers that registration, but a person's BTW from Dispatch is not held for the start turn
// (`checkControllerRequest` in packages/pi-envoy/extensions/envoy.ts) and runs a side turn on the
// relay pi-envoy opened at its own `session_start`. That side request converts the conversation
// the last process's main requests sent, so it repeats the last of them byte for byte only where it
// carries the re-read message that request carried, at the same place. The registration waits here
// until the side turn has answered; then the daemon's start prompt goes, and the first main
// request after the resume continues the last one before the relaunch too.
test.skipIf(skip || !dispatchStackEnabled)(
  "K1 M3: a controller resumed with a recorded re-read keeps its request prefix while its claim registers late",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const registered: unknown = JSON.parse(
      await readFile(
        path.resolve(
          import.meta.dir,
          "../../contracts/fixtures/daemon-api/register-controller.json"
        ),
        "utf8"
      )
    );
    const late = newHold();
    let registrations = 0;
    const { session, live, controller, taken } = await startRecordsController(
      lateRegistrationDirectories,
      {
        register: async () => {
          registrations += 1;
          if (registrations > 1) await late.wait();
          return Response.json(registered);
        },
      }
    );
    const start = session.turns[taken - 1];
    if (start === undefined) throw new Error("the controller made no start request");
    const sent = rereadIn(start.request).rereads;
    expect(sent).toHaveLength(1);

    // The process dies, and the daemon resumes the session.
    await session.restart(["--resume", controller]);
    await session.until("the resumed process's registration at the daemon", () =>
      late.reached() ? true : undefined
    );
    const words = `REQUEST-BTW-${randomUUID().slice(0, 8)}: is the board clear?`;
    const reply = `ACK-${randomUUID().slice(0, 8)}`;
    const btw = await live.asPerson<{ readonly id: string }>(
      "POST",
      `/api/v1/agents/${controller}/messages`,
      { body: words, delivery: "btw" }
    );
    const side = await session.nextTurn("the person's side turn");
    expect(conversation(side.request)).toContain(words);
    expect(
      describeDifference(firstRequestDifference(start.request.body, side.request.body))
    ).toBeUndefined();
    expect(rereadIn(side.request).rereads).toEqual(sent);
    side.reply(reply);
    await session.until("the side turn's reply to reach Dispatch", async () => {
      const read = await live.asPerson<unknown>("GET", `/api/v1/messages/${btw.id}`);
      return JSON.stringify(read).includes(reply) || undefined;
    });

    late.release();
    await session.state();
    session.deliver(START_MESSAGE);
    const resumed = await session.nextTurn("the first main request after the resume");
    expect(
      describeDifference(firstRequestDifference(start.request.body, resumed.request.body))
    ).toBeUndefined();
  },
  COLD_PANE_GUARD_MS
);

// An RPC abort stops the daemon's start turn. The startup card that reached the session while its
// ready was held is owed a wake after the start turn, and that wake would start the turn the abort
// stopped: the card stays in the context for the next turn instead. So the session settles with no
// model request after the start turn's, and the next deliberate prompt is the next request,
// carrying the card and no wake.
test.skipIf(skip)(
  "an RPC abort stops the daemon-launched controller's start turn without starting another, and its startup card waits for the next prompt",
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
    const { card, taken } = inbound.card(claimed, "interrupted-start");
    await taken;
    await inbound.repeat(claimed, card);
    ready.release();

    await session.state();
    expect((await session.state()).isStreaming).toBe(false);
    expect(session.turns).toHaveLength(0);
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    expect(conversation(start.request)).toContain(card.summary);
    await session.abort();

    const noRequestAfterStart = (): undefined => {
      const extra = session.turns[1];
      if (extra !== undefined) {
        throw new Error(
          `a model request came before the probe, on ${newestMessage(extra.request.body)}`
        );
      }
      return undefined;
    };
    await session.until("the interrupted session to settle", async () => {
      noRequestAfterStart();
      return (await session.state()).isSettled ? true : undefined;
    });
    await session.state();
    noRequestAfterStart();

    const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(prompt);
    const probe = await session.nextTurn("the probe's model request");
    expect(conversation(probe.request)).toContain(prompt);
    expect(conversation(probe.request)).toContain(card.summary);
    expect(conversation(probe.request)).not.toMatch(WAKE_TEXT);
    probe.reply("Probe answered.");
    await session.until("the session to settle", async () =>
      (await session.state()).isSettled ? true : undefined
    );
    expect(session.turns).toHaveLength(2);
  },
  COLD_PANE_GUARD_MS
);

// The operator's controller already listens during startup, before the start command runs. A card
// that reaches it then goes into the context with no turn of its own, and its wake waits for the
// start turn: the start message is the first turn, whose request carries the card before it, and
// the card's one wake runs after it.
test.skipIf(skip)(
  "a peer card that reaches the operator's controller before its start command runs waits for the start turn",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const startupHold = newHold();
    let sid: string | undefined;
    const session = await startController({
      startupHold,
      onListener: (listened) => {
        if (listened !== "") sid ??= listened;
      },
    });
    await session.until("the startup hold", () => (startupHold.reached() ? true : undefined));
    const opened = await session.until("the session's listener registration", () => sid);
    const inbound = await controllerInbound(setup().nats);
    const { card, taken } = inbound.card(opened, "startup");
    await taken;
    await inbound.repeat(opened, card);
    expect(session.turns).toHaveLength(0);
    startupHold.release();

    const start = await session.nextTurn("the first model request");
    const first = conversation(start.request);
    expect(first).toContain(START_MESSAGE_JSON);
    expect(first).not.toMatch(WAKE_TEXT);
    expect(first.indexOf(card.summary)).toBeGreaterThanOrEqual(0);
    expect(first.indexOf(card.summary)).toBeLessThan(first.indexOf(START_MESSAGE_JSON));
    start.reply("Start procedure done.");

    const wake = await session.nextTurn("the startup wake's model request");
    expect(conversation(wake.request)).toContain(WAKE_ONE);
    wake.reply("Read the startup card.");
    await settledOn(session, "Read the startup card.");
    expect(session.turns).toHaveLength(2);
    await session.transcriptWhole();
    const delivered = (await session.transcriptLines()).filter(
      (line) => line.includes('"custom_message"') && line.includes(card.summary)
    );
    expect(delivered).toHaveLength(1);
  },
  COLD_PANE_GUARD_MS
);

// If no start prompt is sent, the operator still owns the first turn.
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
      expect(conversation(first.request)).not.toContain(START_MESSAGE_JSON);
      first.reply("Typed message answered.");
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

// An older daemon's notice waits while its listener registration lapses. When it returns, the
// controller reads the notice once. When the controller loses its role both lanes close. The
// controller runs on a 250 ms registration heartbeat (ENVOY_HEARTBEAT_MS, which pi-envoy reads),
// since each step the row waits for - a refused registration, the one accepted again, the role's
// end - comes at a heartbeat's pass.
test.skipIf(skip)(
  "a legacy notice is read once after registration returns and the controller lanes close when the role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const lane = legionControllerNoticeSubject(PROJECT);
    const mentions = slackMentionTopic(SLACK_CHANNEL);
    const inbound = await controllerInbound(setup().nats);
    /** The topics of every registration the stand-in accepted, in order. */
    const registered: string[][] = [];
    /** Every topic a removal from the registry named (`/v1/interests/unsubscribe`). */
    const unregistered: string[] = [];
    /** How many registrations the listener refused while the session had no consumer. */
    let refusals = 0;
    let lapsed = false;
    let otherHolder: string | undefined;
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        onRegistration: (_claimed, topics) => {
          if (!lapsed) {
            registered.push([...topics]);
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
    await session.until("the registration that carries the lane and the channel", () =>
      registered.some((topics) => topics.includes(lane) && topics.includes(mentions))
        ? true
        : undefined
    );

    // The daemon's start prompt and the turn it runs: the session's startup phase ends there, so
    // what arrives after it is an idle session's to read.
    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    let answered = 1;
    /**
     * Answers every model request in order until the session has settled with `done` true: a
     * turn the session starts on its own (an inbound message, a wake, the notice a refused
     * registration shows) is answered like any other.
     */
    const settled = async (what: string, done: () => boolean = () => true): Promise<void> => {
      for (;;) {
        const next = await session.until(`the next model request, or ${what}`, async () => {
          if (session.turns.length > answered) return "request";
          return done() && (await session.state()).isSettled ? "settled" : undefined;
        });
        if (next === "settled") return;
        answered += 1;
        (await session.nextTurn(`model request ${answered}`)).reply(`Reply ${answered}.`);
      }
    };
    /** The same, until a request the session sent carries `text`: what it read. */
    const read = (what: string, text: string): Promise<void> =>
      settled(`the session settled having read ${what}`, () =>
        session.turns.some(({ request }) => conversation(request).includes(text))
      );
    await settled("the session settled after the start turn");

    // The listener can give this session no consumer: every registration from here is refused,
    // and nothing is relayed to it. The notice is stored inside that window, as the stream holds
    // what it stores while nothing reads the session's consumer.
    lapsed = true;
    await session.until("a registration refused while the session has no consumer", () =>
      refusals > 0 ? true : undefined
    );
    const notice = inbound.storeNotice();
    await session.until("a second refusal, with the notice stored behind it", () =>
      refusals > 1 ? true : undefined
    );
    lapsed = false;
    const lapsedUntil = registered.length;
    await session.until("the registration the listener accepts again", () =>
      registered.length > lapsedUntil ? true : undefined
    );

    // The relay restarts at its ack floor: the frame the stream held goes out, and the same
    // frame again behind it, which the session has written by then.
    await notice.deliver(claimed);
    await notice.deliver(claimed, 2);
    await read("the notice stored while its registration had lapsed", notice.summary);

    /** Every transcript line that holds `text`: what a reader of the session sees of it. */
    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    // The redelivery did not create a second card.
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');

    // The role ends: the listener names another live session as its holder, the heartbeat's
    // re-assertion is refused, and the subjects the controller opened for the role are closed
    // and taken out of the registry, so the registration after that carries neither.
    otherHolder = "ses-controller-start-other";
    await session.until("the lane and the mention topic taken out of the registry", () =>
      unregistered.includes(lane) && unregistered.includes(mentions) ? true : undefined
    );
    const ended = registered.length;
    const after = await session.until("a registration that carries neither topic", () =>
      registered.slice(ended).find((topics) => !topics.includes(lane) && !topics.includes(mentions))
    );
    expect(after).toContain(`notifications.agent.${claimed}`);

    // Deliver to the old session after it has removed both subjects. A deliberate RPC prompt
    // then shows what reached the model.
    const afterNotice = inbound.storeNotice();
    await afterNotice.deliver(claimed);
    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    await read("the deliberate prompt after the role ended", probe);
    expect(await written(afterNotice.summary)).toEqual([]);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterNotice.summary);
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  },
  COLD_PANE_GUARD_MS
);
