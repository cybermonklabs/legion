import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  call,
  isSummarization,
  newestMessage,
  type Request,
} from "@legion/pi-shared/test/omp-harness";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { settled } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  type CardSession,
  createCardDeliveryFixture,
  type Turn,
  text,
} from "../test/card-delivery-fixture";

const { cleanup, cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

/** What the wake (src/card-wake.ts, `CardWake`) says, in its one- and many-card forms. */
const WAKE_TEXT = /Envoy messages? above arrived with no turn to read (it|them)/;

/** A Messages request's conversation, as one string to find texts and their order in. */
function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/**
 * Ends a negative check: the session has settled with no Messages request after the `expected`
 * ones, and a probe prompt is the next request, on that prompt. Answers the probe and waits for
 * the session to settle again. Returns the probe's request. A request past the `expected` ones
 * fails it at once, with the message it was started on, since a held request never settles.
 */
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
    child.reply([
      call("write", { path: "xd://envoy_subscribe", content: JSON.stringify({ topics: [topic] }) }),
    ]);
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
        path === "/v1/interests/subscribe" &&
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

// A card queued while a turn runs used to be a steer, and the host drains its steering queue one
// message per step, first in first out: five cards ahead of a person's Send held the Send back
// five steps. As asides, the cards wait behind the Send, which reaches the model at the first step
// after it was sent.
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
    // A tool the host runs to its end: a `bash` call is moved to the background when a message
    // is queued, and its result starts a run of its own.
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

    // Every card was read in a run: none gets a wake.
    const request = await probe(session, next.index + 1);
    expect(conversation(request)).not.toMatch(WAKE_TEXT);
  }
);

/** How an interrupt case holds the run when it interrupts it. */
type Hold = "model request" | "tool call";

/**
 * Interrupts a run with `abort` (the RPC `abort` a Legion daemon sends, or `abort_and_restore_queue`,
 * the TUI's Esc) while `hold` holds it and three cards are queued: the cards start one turn of their
 * own at once, with no prompt after the interrupt, and that turn reads all three.
 */
async function interruptedCardsStartATurn(
  abort: "abort" | "abort_and_restore_queue",
  hold: Hold
): Promise<void> {
  const session = await startSession();
  await session.command({ type: "prompt", message: `Start case b, ${abort} during a ${hold}.` });
  const first = await session.nextTurn("the first model request");
  if (hold === "tool call") {
    // A real tool that runs until it is killed or released: the started marker says the shell
    // is in its loop, and the release at cleanup ends a shell an abort left behind.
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
    test.skipIf(skip)(
      `an RPC ${abort} during a held ${hold} leaves the three queued cards a turn of their own at once`,
      () => interruptedCardsStartATurn(abort, hold)
    );
  }
}

// A card sent while the host sets a prompt up is the host's to start a turn for (src/card-wake.ts:
// the plugin sends no fold wake for it). The prompt marks the host busy, and its run's
// `agent_start` comes only after the `before_agent_start` handlers, envoy.ts's open-asks read among
// them, which the stand-in holds here. A card sent then is queued as an aside. RPC `abort` cancels
// the setup with no loop running, and the host then drains the queued card. The pinned build
// starts the turn the card's `triggerTurn` asks for, though the interrupt came after its send
// (agent-session.ts `#strandedRecordWakes`). The hold is released after the abort, inside the
// read's 3 s timeout, which would otherwise let the prompt run.
test.skipIf(skip)(
  "a card sent while a prompt is set up gets the host's own turn when an interrupt follows, and the plugin adds no wake",
  async () => {
    const session = await startSession({ holdSetup: true });
    await session.command({ type: "prompt", message: "Start case e." });
    await session.setupHeld();
    const card = await session.card("e1");
    // The host is busy setting the prompt up, and no run has started.
    expect((await session.state()).isSettled).toBe(false);
    const agentStarted = (): boolean =>
      session.frames.some((frame) => "type" in frame && frame.type === "agent_start");
    expect(agentStarted()).toBe(false);
    await session.command({ type: "abort" });
    session.releaseSetup();

    // The interrupt folds no card: the first model request is the card's own turn, which the host
    // starts with no wake, and no wake follows that turn.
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

// An aside that reaches the host after the run's last step (here: during the run's automatic
// compaction), while an interrupt since the last user prompt is still in effect, which a
// card-started run does not end. Oh My Pi 18.12.2-sami.20261026 folds it into the context with no
// turn, and pi-envoy's wake gives it one; from v18.12.2-sami.20261027 the host starts that turn
// for the card's `triggerTurn` itself. Either way the card gets one turn.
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
    // The interrupt the host keeps in effect until the next user prompt.
    await session.command({ type: "abort" });
    await session.settled();

    // An idle card gets a turn under the interrupt; its reply reports usage past the threshold.
    // The session got no card while it started, so this one is still in the startup phase
    // (src/card-wake.ts, `CardWake`): it goes into the context with no turn, and its wake
    // starts the turn, as its steer did before.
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

    // A compaction can make more than one summary call (a split turn's prefix is summarised on
    // its own); each is answered as it comes, and the first other request is the card's turn.
    let woken = await session.nextTurn("the turn the folded card got");
    while (isSummarization(woken.request)) {
      woken.reply([text("The conversation so far.")]);
      woken = await session.nextTurn("the turn the folded card got");
    }
    expect(conversation(woken.request)).toContain(late);
    const startedBy = newestMessage(woken.request.body);
    expect(WAKE_TEXT.test(startedBy) || startedBy.includes(late)).toBe(true);
    // The card-started run ended with a continuation still owed: the late aside.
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

// Plan mode folds no card: the pinned build starts the turn a card's `triggerTurn` asks for in plan
// mode too (agent-session.ts `#dispatchCustomMessage`'s `turnRequested` and
// `#strandedRecordWakes`). No case here reaches plan mode in any event: the pinned build's `/plan`
// is a TUI-only built-in (a `handleTui` and no `handle` in slash-commands/builtin-modes.ts), which
// RPC's builtin dispatch (`executeAcpBuiltinSlashCommand`) skips, so over RPC the text is an
// ordinary prompt and no RPC surface reaches plan mode.

/** What of a persisted `envoy-message` entry the hand-over assertions read: the host keeps the
 *  card's `details` (src/card-wake.ts, `EnvoyCardMarker`) on the entry it writes to the file. */
const CardEntrySchema = z.object({
  type: z.literal("custom_message"),
  customType: z.literal("envoy-message"),
  details: z.object({ handOver: z.string() }),
});

// The first idle card of a session that got none while it started is still in the startup phase
// (src/card-wake.ts, `CardWake`): it goes into the context with no turn, and its wake
// starts the turn and ends the phase. An idle card after that starts its turn itself.
//
// The host state pi-envoy read at each hand-over (src/card-wake.ts, `CardHandOver`) survives the
// host's own persistence path: it is in the `details` of the `envoy-message` entry the host
// writes to the session file, which is all a later reading of the stored transcripts has. Both
// states asserted are the only one their host condition can produce. The first card is
// `startup`: `deliveryFor` reads the startup phase still open, the host idle and the mode `rpc`,
// which is that state and nothing else, and the wake's turn proves the phase held. That turn
// ends the phase, so the second card, handed once the host has settled again, is read as idle
// with no run and no prompt being set up: `idle`.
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

    // Read off the file the host wrote, never the extension's own record of what it handed over.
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

// The third hand-over an Envoy card can be given (extensions/envoy.ts, `handCard`): the inert
// card, a steer with `triggerTurn: false`. A BTW is answered on Dispatch and never shown as a
// card that starts a turn, and one whose relay frame is late — delivered before, or stored before
// this connection's epoch began (`ConsumerFrame.late`) — can no longer be answered there: it is
// written to the transcript as one card and nothing more. That is the only path `handCard` hands
// an inert card on, and the state it stamps is `inert` whatever the host is doing, since
// `UnwrittenFrames` holds the card until the host is settled and hands it only then (`hostSettled`).
// What `lateBtw` publishes is a relay frame, so a late BTW reaches the session over its own
// consumer's relay subject, which the stand-in answers every registration with. The state is read
// off the file the host wrote, as the two cases above read theirs: an inert card the host
// persisted without `handOver` would be read, in a later reading of the stored transcripts, as a
// card written before any state was stamped at all.
test.skipIf(skip)(
  "a late BTW is written as an inert card, and its hand-over state reaches the file",
  async () => {
    const session = await startSession();
    // An inert card is handed only to a settled host; one sent before that waits for one.
    await session.settled();
    const btw = await session.lateBtw("i1");

    // The card started no turn of its own: the session's first model request is the probe's. A
    // session that ran no turn has written no file yet, so the probe is also what puts the card
    // the host holds on disk, as it is in every other case that reads the file.
    await probe(session, 0);

    const written = (await session.cardEntries()).filter((entry) => entry.includes(btw));
    expect(written).toHaveLength(1);
    expect(CardEntrySchema.parse(JSON.parse(written[0] as string)).details.handOver).toBe("inert");
  }
);

// Several cards that reach an idle session together. pi-envoy reads `isIdle` when it hands each
// card, and the host checks `isStreaming` only after its own awaits, so the first card starts the
// run and the rest find the session streaming. A card handed as a steer then joins the host's one
// steering queue, which the agent loop releases one message per step: the rest of the cards would
// reach the model one step at a time. As asides, every one is taken at the run's next step. The
// contract checked: every card reaches the model by the run's second request, each once, in the
// order it was sent, each with the time the session got it, and the session file holds each once.
test.skipIf(skip)(
  "cards that reach an idle session together are all read by the second step, each once, in order",
  async () => {
    const session = await startSession();
    // The first idle card of a session that got none while it started is a startup card, which
    // its wake reads; the burst comes after the startup phase.
    const first = await session.card("f0");
    const woken = await session.nextTurn("the turn the first idle card's wake started");
    expect(conversation(woken.request)).toContain(first);
    woken.reply([text("Read the first card.")]);
    await session.settled();

    const labels = ["f1", "f2", "f3", "f4", "f5", "f6"];
    // Every request goes out before any receipt is awaited, in this order on one connection.
    const cards = await Promise.all(labels.map((label) => session.card(label)));
    const started = await session.nextTurn("the turn the burst started");
    // A tool the host runs to its end, so the run takes another step.
    started.reply([call("read", { path: "." })]);
    const next = await session.nextTurn("the run's second model request");

    const messages = conversation(next.request);
    let previous = -1;
    for (const card of cards) {
      expect(messages.split(card)).toHaveLength(2);
      expect(messages.indexOf(card)).toBeGreaterThan(previous);
      previous = messages.indexOf(card);
    }
    // Each card in the request also says when the session got it (src/card-age.ts).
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

// A card that reaches pi-envoy while Oh My Pi starts holds none of the host's RPC input. The
// stand-in holds the registration envoy.ts's `session_start` awaits, with the relay subject
// already open (it is opened before the registration that asks for the consumer), so both cards
// reach pi-envoy inside the host's startup. The pinned build (18.18.6-sami.20261221-233719) reads
// RPC input while its startup runs (`rpc-mode.ts` `runRpcMode`): it answers at once a command
// that starts no turn, as `get_state`, holds one that starts a turn or changes the session
// (`waitsForStartup`) until its startup is over, and calls `initializeExtensions` with
// `drainSends: false`, so that startup waits on no extension send. So the `get_state` written
// once both cards are in is answered while the startup is still held. The row reads that from the
// order of events, not a clock: `get_state`'s answer must come before whatever ended the held
// startup, which the stand-in names (`startupEnded`), and a failure says which bound it was: the
// row's own release, the client giving up its registration call (two attempts of 5 s plus the
// delay between them, about 10.25 s), or a turn that reached the model while the registration was
// still held (a turn inside the startup, or the host's 30 s session_start cap). 18.16.0 held every
// RPC command but `set_ask_dialog`, in arrival order, until its startup was over, after
// `initializeExtensions` had returned, and this test then held that the `get_state` written during
// startup went unanswered until the startup was released. On 18.12.2, when this test was written,
// RPC mode also drained every startup send first (`runner.sends.drain()`), so a card's own turn
// there would have held `get_state` and `prompt` back until it ended.
test.skipIf(skip)("a card that arrives while the session starts holds no RPC input", async () => {
  const session = await startSession({ holdStartup: true });
  const cards = [await session.card("s1"), await session.card("s2")];
  // How the startup stood when `get_state`'s answer arrived: read in the turn the answer settles
  // in, before any later event of the stand-in's can run.
  const endedBeforeTheAnswer = await settled(
    "get_state written while the startup is held",
    session.state().then(() => session.startupEnded())
  );
  if (endedBeforeTheAnswer !== undefined) {
    throw new Error(
      `get_state was answered only once the held startup had ended: ${endedBeforeTheAnswer}`
    );
  }
  // The cards wait for the startup: neither has started a turn while it is held. A turn that
  // reached the model first would have ended the hold's reading, so the reading says why.
  expect(session.startupEnded(), "the held startup ended before the row released it").toBe(
    undefined
  );
  expect(session.turns).toHaveLength(0);
  session.releaseStartup();

  // The cards' turn is held at its model request, and the host still answers RPC commands.
  const woken = await session.nextTurn("the turn the startup cards' wake started");
  expect(session.startupEnded(), "what ended the held startup").toBe("the row released it");
  await settled("get_state written while the turn is held", session.state());

  const messages = conversation(woken.request);
  // Both cards were taken before the row released the startup, and a held startup starts no turn
  // before that release, so the wake's turn reads both. One that misses a card started before
  // that card arrived: the host's startup had ended inside the row's hold.
  expect(
    cards.filter((card) => !messages.includes(card)),
    "the startup cards the wake's turn did not read: a turn that misses one started before it " +
      "arrived, so the host's startup ended before the row released it"
  ).toEqual([]);
  expect(newestMessage(woken.request.body)).toMatch(WAKE_TEXT);
  woken.reply([text("Read the startup cards.")]);
  await probe(session, woken.index + 1);
});
