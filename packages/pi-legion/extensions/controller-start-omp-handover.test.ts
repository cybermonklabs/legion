import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { legionControllerNoticeSubject } from "@legion/contracts";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  newHold,
  PROJECT,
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
    const opened = await session.until("the session's way to Envoy", () => sid);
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
      await session.shows("the answer to the typed message", "Typed message answered.");
      registration.release();
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

test.skipIf(skip)(
  "a notice on the controller's topic is read once, and the session leaves the topic when its role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const lane = legionControllerNoticeSubject(PROJECT);
    const inbound = await controllerInbound(setup().nats);
    let topics: readonly string[] = [];
    let sid: string | undefined;
    const session = await startDaemonController({
      onRoleClaim: (claimed) => {
        sid = claimed;
      },
      onTopics: (_claimed, followed) => {
        topics = followed;
      },
      fault: inbound.fault,
    });
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the session to follow the controller's topic", () =>
      topics.includes(lane) ? true : undefined
    );

    session.deliver(START_MESSAGE);
    const start = await session.nextTurn("the start turn's model request");
    expect(conversation(start.request)).toContain(START_MESSAGE_JSON);
    start.reply("Start procedure done.");
    let answered = 1;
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
    const read = (what: string, text: string): Promise<void> =>
      settled(`the session settled having read ${what}`, () =>
        session.turns.some(({ request }) => conversation(request).includes(text))
      );
    await settled("the session settled after the start turn");

    const notice = inbound.storeNotice();
    await notice.deliver(claimed);
    await notice.deliver(claimed, { givenAgain: true });
    await read("the notice", notice.summary);

    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');

    await inbound.loseRole(claimed, "ses-controller-start-other");
    await session.until("the session to leave the controller's topic", () =>
      topics.includes(lane) ? undefined : true
    );
  },
  COLD_PANE_GUARD_MS
);
