import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { newestMessage, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  newHold,
  settledOn,
  waitIdle,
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
  }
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
      expect(newestMessage(first.request.body)).toContain(typed);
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
  "an addressed card is read once after the controller's registration recovers",
  async () => {
    useRowGuard(300_000);
    const inbound = await controllerInbound(setup().nats);
    const ready = newHold();
    const registered: (readonly string[])[] = [];
    let refusals = 0;
    let lapsed = false;
    let sid: string | undefined;
    const session = await startDaemonController(
      {
        ready,
        onRoleClaim: (claimed) => {
          sid = claimed;
        },
        onRegistration: (_claimed, topics) => {
          if (!lapsed) {
            registered.push(topics);
            return undefined;
          }
          refusals += 1;
          return Response.json(
            { error: "consumer_error: this session has no consumer" },
            { status: 503 }
          );
        },
      },
      { heartbeatMs: 250 }
    );
    const claimed = await session.until("the controller role's claim", () => sid);
    const direct = `notifications.agent.${claimed}`;
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    expect(registered.flat()).toContain(direct);
    expect(registered.flat()).not.toContain("notifications.legion.legion.controller");
    ready.release();

    lapsed = true;
    await session.until("a registration refused while the session has no consumer", () =>
      refusals > 0 ? true : undefined
    );
    const card = inbound.storeCard(claimed, "registration-lapse");
    await session.until("a second refusal, with the card stored behind it", () =>
      refusals > 1 ? true : undefined
    );
    const beforeRecovery = registered.length;
    lapsed = false;
    await session.until("the listener to accept the direct inbox again", () =>
      registered.slice(beforeRecovery).find((topics) => topics.includes(direct))
    );

    expect(session.turns).toHaveLength(0);
    await card.deliver(claimed);
    await card.deliver(claimed, 2);
    const first = await session.nextTurn("the card stored while registration had lapsed");
    expect(conversation(first.request)).toContain(card.summary);
    first.reply("Read the card.");
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);
    const written = (await session.transcriptLines()).filter((line) => line.includes(card.summary));
    expect(written).toHaveLength(1);
    expect(written[0]).toContain('"custom_message"');
  }
);
