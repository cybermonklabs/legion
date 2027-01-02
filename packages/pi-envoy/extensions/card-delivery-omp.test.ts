import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  call,
  isSummarization,
  newestMessage,
  pluginCall,
  type Request,
} from "@legion/pi-shared/test/omp-harness";
import { STAND_IN_TOPICS } from "@legion/pi-shared/test/omp-native-mail";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { settled } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  type CardSession,
  createCardDeliveryFixture,
  type Turn,
  text,
} from "../test/card-delivery-fixture";
import {
  attemptsIn,
  commandsIn,
  completionsIn,
  handOversIn,
  storedEntries,
} from "../test/stored-records";

const { cleanup, cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

const WAKE_TEXT = /Envoy messages? above arrived with no turn to read (it|them)/;

function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

async function probe(session: CardSession, expected: number): Promise<Request> {
  await session.until("the session to settle", async () => {
    const extra = session.turns[expected];
    if (extra !== undefined) {
      throw new Error(
        `Messages request ${expected} came before the probe, on ${newestMessage(extra.request.body)}`
      );
    }
    return (await session.state()).isSettled ? true : undefined;
  });
  expect(session.turns.length).toBe(expected);
  const prompt = `PROBE-${randomUUID().slice(0, 8)}`;
  await session.command({ type: "prompt", message: prompt });
  const turn = await session.nextTurn("the probe's model request");
  expect(turn.index).toBe(expected);
  expect(newestMessage(turn.request.body)).toContain(prompt);
  turn.reply([text("Probe answered.")]);
  await session.settled();
  expect(session.turns.length).toBe(expected + 1);
  return turn.request;
}

test.skipIf(skip)(
  "a task subagent reads a GitHub check from the parent's relay, not the parent",
  async () => {
    const session = await startSession({ answerNonToolCalls: true });
    const topic = "notifications.github.acme.widgets.pr.42.checks";
    const update = "Subscription fixture: checks passed.";
    const assignment = "Subscribe to the GitHub check.";
    const childTurn = (turn: Turn) =>
      conversation(turn.request).includes(assignment) &&
      !conversation(turn.request).includes("Start the check watcher.");
    await session.command({ type: "prompt", message: "Start the check watcher." });
    const first = await session.nextTurn("the parent's first model request");
    first.reply([
      call("task", {
        i: "Starting check watcher",
        context: "This task has its own conversation.",
        tasks: [
          { name: "Watcher", task: assignment, solutionSpace: "Call the subscription tool." },
        ],
      }),
    ]);
    const child = await session.nextTurn(
      "the watcher starts with the write tool",
      (turn) => childTurn(turn) && JSON.stringify(turn.request.body.tools ?? []).includes('"write"')
    );
    child.reply([pluginCall(child.request, "envoy_subscribe", { topics: [topic] })]);
    const followed = await session.nextTurn(
      "the watcher receives the subscription result",
      (turn) => childTurn(turn) && conversation(turn.request).includes('"tool_result"')
    );
    const result = conversation(followed.request);
    if (!result.includes(`Subscribed: ${topic}`)) {
      throw new Error(`watcher did not subscribe: ${result.slice(-1600)}`);
    }
    const registration = session.requests.find(
      ({ path, body }) =>
        path === STAND_IN_TOPICS &&
        Array.isArray(body.topics) &&
        body.topics.includes(topic)
    );
    expect(registration?.body.session_id).toBe(session.sid);

    await session.topicCard(topic, update);
    followed.reply([text("I subscribed.")]);
    const delivery = await session.nextTurn("the watcher reads the check card", childTurn);
    expect(conversation(delivery.request)).toContain(update);
    delivery.reply([text("I received the check.")]);
    const parent = await session.nextTurn(
      "the parent sees the task result",
      (turn) => !childTurn(turn)
    );
    expect(conversation(parent.request)).not.toContain(update);
    parent.reply([text("Done.")]);
    expect(await session.cardEntries()).not.toContainEqual(expect.stringContaining(update));
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a person's Send sent after five cards reaches the model at the next step, ahead of all five",
  async () => {
    const session = await startSession();
    await session.command({ type: "prompt", message: "Start case a." });
    const held = await session.nextTurn("the first model request");

    const cards: string[] = [];
    for (let n = 1; n <= 5; n += 1) cards.push(await session.card(`a${n}`));
    const send = await session.send("a");
    await session.until("the Send in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(send))
        ? true
        : undefined
    );
    held.reply([call("read", { path: "." })]);

    const next = await session.nextTurn("the model request after the held one");
    const firstWithSend = session.turns.find((turn) => conversation(turn.request).includes(send));
    expect(firstWithSend?.index).toBe(held.index + 1);
    const messages = conversation(next.request);
    for (const card of cards) {
      expect(messages).toContain(card);
      expect(messages.indexOf(send)).toBeLessThan(messages.indexOf(card));
    }
    next.reply([text("Read the Send and the cards.")]);

    const request = await probe(session, next.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a person's direct post sent after five cards is taken as the turn with its stored body, ahead of all five",
  async () => {
    const session = await startSession();
    await session.command({ type: "prompt", message: "Start the direct post's case." });
    const held = await session.nextTurn("the first model request");

    const cards: string[] = [];
    for (let n = 1; n <= 5; n += 1) cards.push(await session.card(`p${n}`));
    const post = await session.post("p");
    await session.until("the post in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((chip) => chip.includes(post))
        ? true
        : undefined
    );
    expect(
      session.requests.filter((request) => request.path.endsWith("/state")).map(({ path }) => path)
    ).toEqual([expect.stringMatching(/^\/api\/v2\/comments\/[^/]+\/deliveries\/1\/state$/)]);
    held.reply([call("read", { path: "." })]);

    const next = await session.nextTurn("the model request after the held one");
    const firstWithPost = session.turns.find((turn) => conversation(turn.request).includes(post));
    expect(firstWithPost?.index).toBe(held.index + 1);
    const messages = conversation(next.request);
    expect(messages).not.toContain("FRAME-p");
    for (const card of cards) {
      expect(messages).toContain(card);
      expect(messages.indexOf(post)).toBeLessThan(messages.indexOf(card));
    }
    next.reply([text("Read the post and the cards.")]);

    const request = await probe(session, next.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

type Hold = "model request" | "tool call";

async function interruptedCardsStartATurn(
  abort: "abort" | "abort_and_restore_queue",
  hold: Hold
): Promise<void> {
  const session = await startSession();
  await session.command({ type: "prompt", message: `Start case b, ${abort} during a ${hold}.` });
  const first = await session.nextTurn("the first model request");
  if (hold === "tool call") {
    const started = path.join(session.root, "tool-started");
    const release = path.join(session.root, "tool-release");
    cleanup.push(() => writeFile(release, ""));
    first.reply([
      call("bash", {
        command: `touch ${shellQuote(started)}; while [ ! -e ${shellQuote(release)} ]; do sleep 0.1; done; echo released`,
      }),
    ]);
    await session.until("the blocking tool call to start", async () =>
      (await Bun.file(started).exists()) ? true : undefined
    );
  }

  const cards = [await session.card("b1"), await session.card("b2"), await session.card("b3")];
  await session.command({ type: abort });

  const woken = await session.nextTurn("the turn the queued cards start after the interrupt");
  for (const card of cards) expect(conversation(woken.request)).toContain(card);
  woken.reply([text("Read the three cards.")]);
  await session.settled();
  expect(session.turns.length).toBe(woken.index + 1);
  const entries = await session.cardEntries();
  for (const card of cards) {
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
  }
}

for (const abort of ["abort", "abort_and_restore_queue"] as const) {
  for (const hold of ["model request", "tool call"] as const) {
    // If this test fails because it is brittle, delete it.
    test.skipIf(skip)(
      `an RPC ${abort} during a held ${hold} leaves the three queued cards a turn of their own at once`,
      () => interruptedCardsStartATurn(abort, hold)
    );
  }
}

test.skipIf(skip)(
  "a card sent while a prompt is set up gets the host's own turn when an interrupt follows, and the plugin adds no wake",
  async () => {
    const session = await startSession({ holdSetup: true });
    await session.command({ type: "prompt", message: "Start case e." });
    await session.setupHeld();
    const card = await session.card("e1");
    expect((await session.state()).isSettled).toBe(false);
    const agentStarted = (): boolean =>
      session.frames.some((frame) => "type" in frame && frame.type === "agent_start");
    expect(agentStarted()).toBe(false);
    await session.command({ type: "abort" });
    session.releaseSetup();

    const woken = await session.nextTurn("the turn the card starts after the interrupt");
    expect(woken.index).toBe(0);
    expect(conversation(woken.request)).toContain(card);
    expect(conversation(woken.request)).not.toMatch(WAKE_TEXT);
    woken.reply([text("Read the card.")]);
    const request = await probe(session, woken.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
    const entries = await session.cardEntries();
    expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
  }
);

test.skipIf(skip).each([undefined, "SIGTERM"] as const)(
  "cards that wait as Oh My Pi stops (signal: %s) wake the agent once at the next start",
  async (signal) => {
    const session = await startSession();
    await session.command({ type: "prompt", message: "Start case r." });
    const first = await session.nextTurn("the first model request");
    first.reply([text("Started.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "Go on with case r." });
    const cut = await session.nextTurn("the request that the stop cuts off");
    const cards = [await session.card("r1"), await session.card("r2")];
    await session.until("the plugin to hand both cards to Oh My Pi", async () =>
      handOversIn(await session.journal()).length >= cards.length ? true : undefined
    );
    await session.restart(signal);

    const woken = await session.nextTurn("the turn that the next start brings");
    expect(woken.index).toBe(cut.index + 1);
    expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
    for (const card of cards) expect(conversation(woken.request)).toContain(card);
    woken.reply([text("Read both cards.")]);
    await session.settled();
    const entries = await session.cardEntries();
    for (const card of cards) {
      expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
    }
  }
);

test.skipIf(skip)(
  "a card that lands during a run's automatic compaction, in a session interrupted earlier, gets a turn",
  async () => {
    const session = await startSession({
      config: [
        "compaction:",
        "  thresholdTokens: 100000",
        "  asyncEnabled: false",
        "  autoContinue: false",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
        "  midTurnEnabled: false",
      ],
    });
    await session.command({ type: "prompt", message: "Start case c." });
    await session.nextTurn("the first model request");
    await session.command({ type: "abort" });
    await session.settled();

    const first = await session.card("c1");
    const cardTurn = await session.nextTurn("the turn the idle card's wake started");
    expect(conversation(cardTurn.request)).toContain(first);
    expect(newestMessage(cardTurn.request.body)).toMatch(WAKE_TEXT);
    cardTurn.reply([text("Read the first card.")], 150_000);

    const summary = await session.nextTurn("the automatic compaction's summary request");
    expect(isSummarization(summary.request)).toBe(true);
    const framesBefore = session.frames.length;
    const late = await session.card("c2");
    summary.reply([text("The conversation so far.")]);

    let woken = await session.nextTurn("the turn the folded card got");
    while (isSummarization(woken.request)) {
      woken.reply([text("The conversation so far.")]);
      woken = await session.nextTurn("the turn the folded card got");
    }
    expect(conversation(woken.request)).toContain(late);
    const startedBy = newestMessage(woken.request.body);
    expect(WAKE_TEXT.test(startedBy) || startedBy.includes(late)).toBe(true);
    const agentEndsSince = (from: number): object[] =>
      session.frames.slice(from).filter((frame) => "type" in frame && frame.type === "agent_end");
    const continuing = (frame: object): boolean =>
      "isTerminal" in frame && frame.isTerminal === false;
    expect(agentEndsSince(framesBefore).some(continuing)).toBe(true);
    const framesAtWake = session.frames.length;
    woken.reply([text("Read the late card.")]);
    await session.settled();
    expect(agentEndsSince(framesAtWake).some((frame) => !continuing(frame))).toBe(true);
    expect(session.turns.length).toBe(woken.index + 1);
  }
);

const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  content: z.unknown(),
  details: z.object({ handOver: z.string() }),
});

test.skipIf(skip).each([
  {
    card: "a card that Oh My Pi still has at the next heartbeat",
    heartbeatMs: 200,
    commands: [],
    handOver: "run-active",
  },
  {
    card: "a card that Oh My Pi drops with a cleared context",
    heartbeatMs: 1_000,
    commands: ["clear_context"],
    handOver: "startup",
  },
])(
  "an RPC abort leaves $card in the conversation once",
  async ({ heartbeatMs, commands, handOver }) => {
    const session = await startSession({ heartbeatMs });
    await session.command({ type: "prompt", message: "Start case h." });
    await session.nextTurn("the request that the abort cuts");
    const card = await session.card("h1");
    const copies = (written: string) => written.split(card).length - 1;
    const lines = async () =>
      (await session.cardEntries())
        .filter((entry) => entry.includes(card))
        .map((entry) => CardEntrySchema.parse(JSON.parse(entry)));
    await session.until("the plugin to hand the card to Oh My Pi", async () => {
      const { sessionFile } = await session.state();
      if (sessionFile === undefined || !(await Bun.file(sessionFile).exists())) return undefined;
      return handOversIn(await storedEntries(sessionFile)).length > 0 ? true : undefined;
    });
    await session.heartbeats(2);
    for (const type of ["abort", ...commands]) await session.command({ type });

    const woken = await session.nextTurn("the turn that the card gets");
    expect(conversation(woken.request)).toContain(card);
    woken.reply([text("Read the card.")]);
    await session.until("the session to settle or to ask the model again", async () =>
      session.turns.length > woken.index + 1 || (await session.state()).isSettled ? true : undefined
    );
    expect((await lines()).map(({ details }) => details.handOver)).toEqual([handOver]);

    await session.heartbeats(2);
    const last = await probe(session, woken.index + 1);
    const stored = await lines();
    expect(stored.map(({ details }) => details.handOver)).toEqual([handOver]);
    expect(copies(conversation(last))).toBe(copies(JSON.stringify(stored[0]?.content)));
  }
);

test.skipIf(skip).each([
  { what: "a skill", line: "/skill:case-k", waits: commandsIn },
  { what: "a text", line: undefined, waits: attemptsIn },
])(
  "$what sent as an Aside is read once, and its person gets no answer of the plugin, where a compaction cuts the run that it waits for",
  async ({ line, waits }) => {
    const id = randomUUID();
    const words = `ASIDE-${randomUUID()}`;
    const session = await startSession({
      config: [
        "compaction:",
        "  asyncEnabled: false",
        "  keepRecentTokens: 1",
        "  methodOrder: [soft]",
      ],
      heartbeatMs: 200,
      skill: { name: "case-k", words },
    });
    await session.command({ type: "prompt", message: "Start case k." });
    (await session.nextTurn("the first model request")).reply([text("Started case k.")]);
    await session.settled();
    await session.command({ type: "prompt", message: "Work on case k." });
    await session.nextTurn("the request that the compaction cuts");
    await session.send("k1", { id, body: line ?? words }, { mode: "aside" });
    await session.until("the plugin to hand the Aside over", async () => {
      const { sessionFile } = await session.state();
      if (sessionFile === undefined) return undefined;
      return waits(await storedEntries(sessionFile)).length > 0 ? true : undefined;
    });
    await session.heartbeats(2);

    const compaction = session.command({ type: "compact" });
    let asked = await session.nextTurn("the compaction's summary request");
    expect(isSummarization(asked.request)).toBe(true);
    await session.heartbeats(3);
    while (isSummarization(asked.request)) {
      asked.reply([text("The conversation so far.")]);
      asked = await session.nextTurn("the turn after the compaction");
    }
    await compaction;
    await session.heartbeats(2);

    let answered = asked.index;
    const outcomes = await session.until("the plugin to be done with the Aside", async () => {
      for (const turn of session.turns.slice(answered)) turn.reply([text("Case k goes on.")]);
      answered = session.turns.length;
      const { isSettled, sessionFile } = await session.state();
      if (!isSettled || sessionFile === undefined) return undefined;
      const ends = completionsIn(await storedEntries(sessionFile)).filter(
        ({ identity }) => identity.person?.id === id
      );
      return ends.length > 0 ? ends.map(({ outcome }) => outcome.kind) : undefined;
    });
    expect(outcomes).toEqual(["conversation"]);
    expect(session.replied(id)).toBe(false);
    const question = `What did case k say? ${randomUUID()}`;
    await session.command({ type: "prompt", message: question });
    const last = await session.nextTurn("the request after the skill", ({ request }) =>
      newestMessage(request.body).includes(question)
    );
    last.reply([text("It is read.")]);
    expect(conversation(last.request).split(words)).toHaveLength(2);
  }
);

test.skipIf(skip)(
  "a card that reaches an idle session starts a turn, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    const first = await session.card("d1");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const card = await session.card("d2");
    const turn = await session.nextTurn("the turn the idle card started");
    expect(newestMessage(turn.request.body)).toContain(card);
    turn.reply([text("Read the card.")]);
    await probe(session, turn.index + 1);

    const entries = await session.cardEntries();
    const handOver = (label: string): string => {
      const written = entries.filter((entry) => entry.includes(label));
      expect(written).toHaveLength(1);
      return CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver;
    };
    expect(handOver(first)).toBe("startup");
    expect(handOver(card)).toBe("idle");
  }
);

test.skipIf(skip)(
  "a late BTW is written as an inert card, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    await session.settled();
    const btw = await session.lateBtw("i1");

    await probe(session, 0);

    const written = (await session.cardEntries()).filter((entry) => entry.includes(btw));
    expect(written).toHaveLength(1);
    expect(CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver).toBe("inert");
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "cards that reach an idle session together are all read by the second step, each once, in order",
  async () => {
    const session = await startSession();
    const first = await session.card("f0");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const labels = ["f1", "f2", "f3", "f4", "f5", "f6"];
    const cards = await Promise.all(labels.map((label) => session.card(label)));
    const started = await session.nextTurn("the turn the burst started");
    started.reply([call("read", { path: "." })]);
    const next = await session.nextTurn("the run's second model request");

    const messages = conversation(next.request);
    let previous = -1;
    for (const card of cards) {
      expect(messages.split(card)).toHaveLength(2);
      expect(messages.indexOf(card)).toBeGreaterThan(previous);
      previous = messages.indexOf(card);
    }
    expect(messages.match(/\\n {2}delivered: /g)?.length ?? 0).toBeGreaterThanOrEqual(
      cards.length + 1
    );
    next.reply([text("Read the burst.")]);
    await probe(session, next.index + 1);
    const entries = await session.cardEntries();
    for (const card of cards) {
      expect(entries.filter((entry) => entry.includes(card))).toHaveLength(1);
    }
  }
);

test.skipIf(skip)("a card that arrives while the session starts holds no RPC input", async () => {
  const session = await startSession({ holdStartup: true });
  const cards = [await session.card("s1"), await session.card("s2")];
  const endedBeforeTheAnswer = await settled(
    "get_state written while the startup is held",
    session.state().then(() => session.startupEnded())
  );
  if (endedBeforeTheAnswer !== undefined) {
    throw new Error(
      `get_state was answered only once the held startup had ended: ${endedBeforeTheAnswer}`
    );
  }
  expect(session.startupEnded(), "the held startup ended before the row released it").toBe(
    undefined
  );
  expect(session.turns).toHaveLength(0);
  session.releaseStartup();

  const woken = await session.nextTurn("the turn the startup cards' wake started");
  expect(session.startupEnded(), "what ended the held startup").toBe("the row released it");
  await settled("get_state written while the turn is held", session.state());

  const messages = conversation(woken.request);
  expect(
    cards.filter((card) => !messages.includes(card)),
    "the startup cards the wake's turn did not read: a turn that misses one started before it " +
      "arrived, so the host's startup ended before the row released it"
  ).toEqual([]);
  expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
  woken.reply([text("Read the startup cards.")]);
  await probe(session, woken.index + 1);
});
