import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { legionControllerNoticeSubject, slackMentionTopic } from "@legion/contracts";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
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
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, COLD_PANE_GUARD_MS);

// An RPC abort stops the daemon's start turn. The startup card that reached the session while its
// ready was held is owed a wake after the start turn, which the abort does not hold back: the next
// model request after the start turn's is the wake's, carrying the card, with no prompt after the
// abort.
test.skipIf(skip)(
  "an RPC abort stops the daemon-launched controller's start turn, and its startup card then starts a turn at once",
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

    const wake = await session.nextTurn("the startup card's wake after the abort");
    expect(conversation(wake.request)).toContain(card.summary);
    expect(conversation(wake.request)).toMatch(WAKE_TEXT);
    wake.reply("Read the startup card.");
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
