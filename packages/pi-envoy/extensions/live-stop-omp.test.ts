import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
} from "@legion/contracts";
import { HOST_RECORD_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { call, newestMessage, ownMessages } from "@legion/pi-shared/test/omp-harness";
import {
  AssistantEntry,
  CardEntry,
  createLiveStopFixture,
  stopped,
  UserEntry,
} from "../test/live-stop-omp-fixture";
import { storedEntries, withdrawnIn } from "../test/stored-records";

const { cleanup, extensionDirectory, skip, startSession } = createLiveStopFixture();

type LiveSession = Awaited<ReturnType<typeof startSession>>;

const modelRequests = (session: LiveSession) =>
  session.requests.filter(({ path }) => path === "/anthropic/v1/messages");

const cardLines = async (file: string, card: string) =>
  (await storedEntries(file)).flatMap((entry) => {
    const line = CardEntry.safeParse(entry);
    return line.success && JSON.stringify(line.data.content).includes(card) ? [line.data] : [];
  });

test.skipIf(skip)(
  "an interrupt during a sleeping bash tool ends the turn and the same session takes the next Dispatch message",
  async () => {
    const session = await startSession();
    const firstLine = "Run a command that waits.";
    await session.send(firstLine);
    const first = await session.nextModel("the first Dispatch message to reach the model");
    expect(newestMessage(first.request.body)).toContain(firstLine);
    const turnId = await session.runningAfter(1);
    const started = join(session.root, "tool-started");
    const release = join(session.root, "tool-release");
    cleanup.push(() => writeFile(release, ""));
    first.reply([
      call("bash", {
        command: `touch '${started}'; while [ ! -e '${release}' ]; do sleep 0.1; done`,
      }),
    ]);
    await session.observe("bash to start sleeping", async () => await Bun.file(started).exists());
    expect(await session.interrupt(turnId)).toEqual(stopped);
    const before = await session.waitForIdle();
    const last = (await storedEntries(before.sessionFile))
      .map((entry) => AssistantEntry.safeParse(entry))
      .findLast((entry) => entry.success);
    expect(last?.data?.message.stopReason).toBe("aborted");

    const nextLine = "Answer the next message in the same session.";
    await session.send(nextLine);
    const next = await session.nextModel(
      "the next Dispatch message to reach the same model process"
    );
    expect(newestMessage(next.request.body)).toContain(nextLine);
    expect(await session.runningAfter(3)).not.toBe(turnId);
    next.reply([{ type: "text", text: "I received it." }]);
    const after = await session.waitForIdle();
    expect(after.sessionId).toBe(session.sid);
    expect(after.sessionFile).toBe(before.sessionFile);
  }
);

test.skipIf(skip)("an interrupt during a streaming model reply ends the turn", async () => {
  const session = await startSession();
  await session.send("Stream a reply and wait.");
  const model = await session.nextModel("the streaming request");
  const turnId = await session.runningAfter(1);
  const partial = "This is only the beginning.";
  model.stream(partial);
  await session.observe("the host's partial text event", () =>
    session.events.find(
      (event) =>
        "type" in event &&
        event.type === "message_update" &&
        JSON.stringify(event).includes(partial)
    )
  );
  expect(await session.interrupt(turnId)).toEqual(stopped);
  await session.waitForIdle();
  await session.observe("the stopped turn frame", () => session.frames[2]);
  expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false]);
});

test.skipIf(skip)(
  "a stop whose turn end a blocked event loop holds past Dispatch's 5 s wait, withdrawing nothing, is still answered within the late window",
  async () => {
    const blockMs = AGENT_STREAM_INTERRUPT_ANSWER_MS + 3_000;
    const blocker = join(extensionDirectory(), "block-after-abort.ts");
    await writeFile(
      blocker,
      `export default function blockAfterAbort(pi) {
  pi.on("message_end", (event) => {
    if (event.message?.role !== "assistant" || event.message.stopReason !== "aborted") return;
    const end = performance.now() + ${blockMs};
    while (performance.now() < end);
  });
}
`
    );
    const session = await startSession({ extensions: [blocker] });
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const pressed = performance.now();
    const answer = await session.interrupt(
      turnId,
      AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS
    );
    expect(performance.now() - pressed).toBeGreaterThan(AGENT_STREAM_INTERRUPT_ANSWER_MS);
    expect(answer).toEqual(stopped);
  }
);

test.skipIf(skip)(
  "a real host Stop is answered while Oh My Pi still prepares the turn of a card that waited",
  async () => {
    const directory = extensionDirectory();
    const hold = join(directory, "hold");
    const holder = join(directory, "hold-start.ts");
    await writeFile(
      holder,
      `import { existsSync } from "node:fs";

export default function holdStart(pi) {
  pi.on("before_agent_start", async () => {
    while (existsSync(${JSON.stringify(hold)})) await Bun.sleep(20);
  });
}
`
    );
    cleanup.push(() => rm(hold, { force: true }));
    const session = await startSession({ extensions: [holder] });
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    await writeFile(hold, "");
    const card = `Read this card after the Stop: ${randomUUID()}`;
    await session.card(card);
    const behind = `Withdraw the Send behind the card: ${randomUUID()}`;
    const behindID = await session.send(behind);
    await session.observe("the Send behind the card in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(behind))
    );

    expect(await session.interrupt(turnId, AGENT_STREAM_INTERRUPT_ANSWER_MS)).toEqual({
      ...stopped,
      withdrawn: [behindID],
    });
    expect(modelRequests(session)).toHaveLength(1);
    await session.observe("the stopped turn's frame", () => session.frames[2]);
    expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false]);

    await rm(hold);
    const started = await session.nextModel("the turn of the card");
    expect(JSON.stringify(ownMessages(started.request.body))).toContain(card);
    started.reply([{ type: "text", text: "Read the card." }]);
    await session.waitForIdle();
  }
);

test.skipIf(skip)(
  "an interrupt naming the previous turn leaves the running turn to its end",
  async () => {
    const session = await startSession();
    await session.send("Finish the first turn.");
    const first = await session.nextModel("the first request");
    const old = await session.runningAfter(1);
    first.reply([{ type: "text", text: "Finished." }]);
    await session.waitForIdle();
    await session.send("Hold the next turn.");
    const next = await session.nextModel("the second request");
    const live = await session.runningAfter(3);
    expect(live).not.toBe(old);
    expect(await session.interrupt(old)).toEqual({
      outcome: "nothing_to_stop",
      v: AGENT_STREAM_PROTOCOL,
    });
    expect((await session.state()).isSettled).toBe(false);
    const complete = "The second turn ended normally.";
    next.reply([{ type: "text", text: complete }]);
    const state = await session.waitForIdle();
    expect(await readFile(state.sessionFile, "utf8")).toContain(complete);
    await session.observe("the second turn's settled frame", () => session.frames[4]);
    expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false, true, false]);
  }
);

test.skipIf(skip)(
  "a real host Stop withdraws a queued tagged Dispatch Send, records it privately and delivers a new resend once",
  async () => {
    const session = await startSession();
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const queued = `Withdraw this queued Dispatch Send: ${randomUUID()}`;
    const withdrawnID = await session.send(queued);
    await session.observe("the Send in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(queued))
    );
    const before = await session.state();
    let beforeEntries: readonly unknown[] = [];
    try {
      beforeEntries = await storedEntries(before.sessionFile);
    } catch (error) {
      if (
        typeof error !== "object" ||
        error === null ||
        !("code" in error) ||
        error.code !== "ENOENT"
      ) {
        throw error;
      }
    }
    expect(
      beforeEntries.some((entry) => {
        const user = UserEntry.safeParse(entry);
        return user.success && user.data.message.tag === withdrawnID;
      })
    ).toBe(false);

    expect(await session.interrupt(turnId)).toEqual({
      ...stopped,
      withdrawn: [withdrawnID],
    });
    const stoppedState = await session.waitForIdle();
    expect(stoppedState.queuedMessages.steering).toEqual([]);
    const afterStop = await storedEntries(stoppedState.sessionFile);
    expect(withdrawnIn(afterStop)).toEqual([withdrawnID]);
    const stoppedUsers = afterStop.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(stoppedUsers).not.toContainEqual(expect.objectContaining({ tag: withdrawnID }));
    expect(stoppedUsers.some((message) => JSON.stringify(message.content).includes(queued))).toBe(
      false
    );

    const resend = `A new resend after Stop: ${randomUUID()}`;
    const resendID = await session.send(resend);
    const next = await session.nextModel("the new resend, not the withdrawn Send, to start a turn");
    expect(newestMessage(next.request.body)).toContain(resend);
    expect(JSON.stringify(ownMessages(next.request.body))).not.toContain(queued);
    expect(await session.runningAfter(3)).not.toBe(turnId);
    next.reply([{ type: "text", text: "Read the new resend once." }]);
    const after = await session.waitForIdle();
    expect(after.sessionId).toBe(session.sid);
    expect(after.sessionFile).toBe(before.sessionFile);
    const finalEntries = await storedEntries(after.sessionFile);
    const users = finalEntries.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(users.filter((message) => message.tag === withdrawnID)).toEqual([]);
    expect(users.some((message) => JSON.stringify(message.content).includes(queued))).toBe(false);
    expect(users.filter((message) => message.tag === resendID)).toHaveLength(1);
    expect(
      users.filter((message) => JSON.stringify(message.content).includes(resend))
    ).toHaveLength(1);
    expect(withdrawnIn(finalEntries)).toEqual([withdrawnID]);
    const modelRequests = session.requests.filter(
      (request) => request.path === "/anthropic/v1/messages"
    );
    expect(modelRequests).toHaveLength(2);
    for (const request of modelRequests) {
      const serialized = JSON.stringify(request.body);
      expect(serialized).not.toContain(queued);
      expect(serialized).not.toContain(HOST_RECORD_ENTRY);
      expect(serialized).not.toContain(withdrawnID);
    }
    expect(
      session.requests.filter((request) => request.path === `/api/v1/messages/${withdrawnID}/reply`)
    ).toEqual([]);
  }
);

test.skipIf(skip).each([
  { sent: "a Send", line: (file: string) => `Withdraw this Send once it is accepted: ${file}` },
  { sent: "a shell command", line: (file: string) => `!touch '${file}'` },
])(
  "a Stop while Dispatch has not answered the accept of $sent ends the turn at once, withdraws it once it is accepted, and it never runs",
  async ({ line }) => {
    const session = await startSession();
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const accept = session.holdNextAccept();
    const ran = join(session.root, `ran-${randomUUID()}`);
    const late = line(ran);
    const lateID = await session.send(late);
    expect(await accept.asked).toBe(lateID);

    const answer = session.interrupt(turnId);
    await session.waitForIdle();
    accept.release();
    expect(await answer).toEqual({ ...stopped, withdrawn: [lateID] });

    const next = `The next Send after the Stop: ${randomUUID()}`;
    await session.send(next);
    const turn = await session.nextModel("the next Send, not the withdrawn one, to start a turn");
    expect(newestMessage(turn.request.body)).toContain(next);
    expect(JSON.stringify(ownMessages(turn.request.body))).not.toContain(late);
    turn.reply([{ type: "text", text: "Read the next Send." }]);
    const entries: unknown[] = (await readFile((await session.waitForIdle()).sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(withdrawnIn(entries)).toEqual([lateID]);
    expect(
      entries.some((entry) => {
        const user = UserEntry.safeParse(entry);
        return user.success && user.data.message.tag === lateID;
      })
    ).toBe(false);
    expect(await Bun.file(ran).exists()).toBe(false);
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a person's direct post is taken as the turn, and a real host Stop withdraws a second queued post",
  async () => {
    const session = await startSession();
    const first = `Hold this turn until stopped: ${randomUUID()}`;
    await session.post(first);
    const held = await session.nextModel("the request the post started");
    expect(newestMessage(held.request.body)).toContain(first);
    const turnId = await session.runningAfter(1);
    const queued = `Withdraw this queued direct post: ${randomUUID()}`;
    const withdrawnID = await session.post(queued);
    await session.observe("the second post in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(queued))
    );

    expect(await session.interrupt(turnId)).toEqual({ ...stopped, withdrawn: [withdrawnID] });
    const stoppedState = await session.waitForIdle();
    expect(stoppedState.queuedMessages.steering).toEqual([]);
    const afterStop = await storedEntries(stoppedState.sessionFile);
    expect(withdrawnIn(afterStop)).toEqual([withdrawnID]);
    const users = afterStop.flatMap((entry) => {
      const user = UserEntry.safeParse(entry);
      return user.success ? [user.data.message] : [];
    });
    expect(users.filter((message) => message.tag === withdrawnID)).toEqual([]);
    expect(users.some((message) => JSON.stringify(message.content).includes(queued))).toBe(false);
    expect(
      session.requests.filter((request) => request.path.endsWith("/state")).map(({ path }) => path)
    ).toEqual(
      expect.arrayContaining([
        expect.stringMatching(/^\/api\/v2\/comments\/[^/]+\/deliveries\/1\/state$/),
      ])
    );
  }
);

test.skipIf(skip).each([
  {
    whose: "a person's",
    hand: (session: LiveSession, card: string) => session.send(card, { isAccepted: false }),
  },
  {
    whose: "another agent's",
    hand: (session: LiveSession, card: string) => session.card(card),
  },
])(
  "a real host Stop is answered while $whose card waits, a second Stop ends the turn that the card then starts, and the card stands once",
  async ({ hand }) => {
    const session = await startSession({ heartbeatMs: 200 });
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const card = `Read this card after the Stop: ${randomUUID()}`;
    await hand(session, card);
    const behind = `Withdraw the Send behind the card: ${randomUUID()}`;
    const behindID = await session.send(behind);
    await session.observe("the Send behind the card in the host's steering queue", async () =>
      (await session.state()).queuedMessages.steering.some((message) => message.includes(behind))
    );

    expect(await session.interrupt(turnId, AGENT_STREAM_INTERRUPT_ANSWER_MS)).toEqual({
      ...stopped,
      withdrawn: [behindID],
    });
    const started = await session.nextModel("the turn that the card starts after the Stop");
    expect(JSON.stringify(ownMessages(started.request.body))).toContain(card);
    session.answerModels(() => [{ type: "text", text: "Read." }]);
    const cardTurn = await session.runningAfter(3);
    expect(cardTurn).not.toBe(turnId);

    expect(await session.interrupt(cardTurn)).toEqual(stopped);
    const { sessionFile } = await session.waitForIdle();
    const handOvers = (await cardLines(sessionFile, card)).map(({ details }) => details.handOver);
    expect(handOvers).toEqual(["startup"]);
    await session.observe("the card's stopped turn frame", () => session.frames[4]);
    expect(session.frames.map((frame) => frame.running)).toEqual([false, true, false, true, false]);
    expect(modelRequests(session)).toHaveLength(2);

    const next = `Read what stands above: ${randomUUID()}`;
    await session.send(next);
    const last = await session.observe("the next Send's request", () =>
      modelRequests(session).find(({ body }) => JSON.stringify(ownMessages(body)).includes(next))
    );
    await session.waitForIdle();
    await session.heartbeats(2);
    await session.waitForIdle();
    const stored = await cardLines(sessionFile, card);
    expect(stored.map(({ details }) => details.handOver)).toEqual(["startup"]);
    expect(JSON.stringify(ownMessages(last.body)).split(card)).toHaveLength(
      JSON.stringify(stored[0]?.content).split(card).length
    );
  }
);
