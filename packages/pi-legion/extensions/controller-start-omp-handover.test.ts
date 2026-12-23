import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import { legionControllerNoticeSubject, slackMentionTopic } from "@legion/contracts";
import { useDispatchCliDirectories } from "@legion/envoy-client/test/dispatch-cli-live";
import { dispatchStackEnabled } from "@legion/envoy-client/test/dispatch-stack";
import { ompNatsGuard } from "@legion/pi-shared/test/omp-harness";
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

test.skipIf(skip)(
  "a legacy notice is read once after registration returns and the controller lanes close when the role ends",
  async () => {
    useRowGuard(COLD_PANE_GUARD_MS);
    const lane = legionControllerNoticeSubject(PROJECT);
    const mentions = slackMentionTopic(SLACK_CHANNEL);
    const inbound = await controllerInbound(setup().nats);
    const registered: string[][] = [];
    const unregistered: string[] = [];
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

    await notice.deliver(claimed);
    await notice.deliver(claimed, 2);
    await read("the notice stored while its registration had lapsed", notice.summary);

    const written = async (text: string): Promise<string[]> =>
      (await session.transcriptLines()).filter((line) => line.includes(text));
    const noticeWritten = await written(notice.summary);
    expect(noticeWritten).toHaveLength(1);
    expect(noticeWritten[0]).toContain('"custom_message"');

    otherHolder = "ses-controller-start-other";
    await session.until("the lane and the mention topic taken out of the registry", () =>
      unregistered.includes(lane) && unregistered.includes(mentions) ? true : undefined
    );
    const ended = registered.length;
    const after = await session.until("a registration that carries neither topic", () =>
      registered.slice(ended).find((topics) => !topics.includes(lane) && !topics.includes(mentions))
    );
    expect(after).toContain(`notifications.agent.${claimed}`);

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
