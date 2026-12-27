import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { slackMentionTopic } from "@legion/contracts";
import { newestMessage, ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  COLD_PANE_GUARD_MS,
  CONTROLLER_ARGS,
  conversation,
  createControllerFixture,
  newHold,
  SLACK_CHANNEL,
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
      await settledOn(session, "Typed message answered.");
      expect(session.turns).toHaveLength(1);
    },
    COLD_PANE_GUARD_MS
  );
}

test.skipIf(skip)(
  "a Slack mention is read once after registration returns, and the mention lane closes when the role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const mentions = slackMentionTopic(SLACK_CHANNEL);
    const inbound = await controllerInbound(setup().nats);
    const ready = newHold();
    const registered: (readonly string[])[] = [];
    const unregistered: string[] = [];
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
        onUnsubscribe: (topics) => unregistered.push(...topics),
        roleHeldBy: () => otherHolder,
      },
      { slackChannels: [SLACK_CHANNEL], heartbeatMs: 250 }
    );
    const claimed = await session.until("the controller role's claim", () => sid);
    await session.until("the controller's ready", () => (ready.reached() ? true : undefined));
    const subscribed = await session.until("the exact mention topic registered", () =>
      registered.find((topics) => topics.includes(mentions))
    );
    expect(subscribed.some((topic) => /^notifications\.legion\..*\.controller$/.test(topic))).toBe(
      false
    );
    ready.release();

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
      registered.slice(lapsedUntil).find((topics) => topics.includes(mentions))
    );

    expect(session.turns).toHaveLength(0);
    await mention.deliver(claimed);
    await mention.deliver(claimed, 2);
    const first = await session.nextTurn("the mention stored while registration had lapsed");
    expect(conversation(first.request)).toContain(mention.summary);
    first.reply("Read the mention.");
    await waitIdle(session);
    expect(session.turns).toHaveLength(1);

    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    const mentionWritten = await written(mention.summary);
    expect(mentionWritten).toHaveLength(1);
    expect(mentionWritten[0]).toContain('"custom_message"');

    otherHolder = "ses-controller-start-other";
    await session.until("the mention topic taken out of the registry", () =>
      unregistered.includes(mentions) ? true : undefined
    );
    const ended = registered.length;
    const after = await session.until("a registration without the mention topic", () =>
      registered.slice(ended).find((topics) => !topics.includes(mentions))
    );
    const direct = `notifications.agent.${claimed}`;
    expect(after).toContain(direct);
    expect(unregistered).not.toContain(direct);

    const afterMention = inbound.storeMention(SLACK_CHANNEL);
    await afterMention.deliver(claimed);
    const probe = `PROBE-${randomUUID().slice(0, 8)}`;
    session.deliver(probe);
    const next = await session.nextTurn("the deliberate prompt after the role ended");
    expect(newestMessage(next.request.body)).toContain(probe);
    next.reply("Probe answered.");
    await waitIdle(session);
    expect(session.turns).toHaveLength(2);
    expect(await written(afterMention.summary)).toEqual([]);
    for (const { request } of session.turns) {
      expect(conversation(request)).not.toContain(afterMention.summary);
    }
  }
);
