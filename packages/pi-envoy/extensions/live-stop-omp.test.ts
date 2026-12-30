import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  AGENT_STREAM_PROTOCOL,
} from "@legion/contracts";
import {
  call,
  newestMessage,
  ownMessages,
  transcriptRecordsIn,
} from "@legion/pi-shared/test/omp-harness";
import { STOP_WITHDRAWN_ENTRY } from "../src/stop-withdrawn";
import {
  AssistantEntry,
  createLiveStopFixture,
  stopped,
  UserEntry,
} from "../test/live-stop-omp-fixture";

const { cleanup, extensionDirectory, skip, startSession } = createLiveStopFixture();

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
    const last = (await readFile(before.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => AssistantEntry.safeParse(JSON.parse(line)))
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
    let beforeEntries: unknown[] = [];
    try {
      beforeEntries = (await readFile(before.sessionFile, "utf8"))
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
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
    const afterStop: unknown[] = (await readFile(stoppedState.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    const withdrawals = transcriptRecordsIn(afterStop, STOP_WITHDRAWN_ENTRY);
    expect(withdrawals).toHaveLength(1);
    expect(withdrawals[0]?.data).toEqual({
      turnId,
      messageIds: [withdrawnID],
      at: expect.any(Number),
    });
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
    const finalEntries: unknown[] = (await readFile(after.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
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
    expect(transcriptRecordsIn(finalEntries, STOP_WITHDRAWN_ENTRY)).toEqual(withdrawals);
    const modelRequests = session.requests.filter(
      (request) => request.path === "/anthropic/v1/messages"
    );
    expect(modelRequests).toHaveLength(2);
    for (const request of modelRequests) {
      const serialized = JSON.stringify(request.body);
      expect(serialized).not.toContain(queued);
      expect(serialized).not.toContain(STOP_WITHDRAWN_ENTRY);
      expect(serialized).not.toContain(withdrawnID);
    }
    expect(
      session.requests.filter((request) => request.path === `/api/v1/messages/${withdrawnID}/reply`)
    ).toEqual([]);
  }
);

test.skipIf(skip)(
  "a Stop while Dispatch has not answered a Send's accept ends the turn at once, withdraws the Send once it is accepted, and the Send never becomes a turn",
  async () => {
    const session = await startSession();
    await session.send("Hold this turn until stopped.");
    await session.nextModel("the request the stop will abort");
    const turnId = await session.runningAfter(1);
    const accept = session.holdNextAccept();
    const late = `Withdraw this Send once it is accepted: ${randomUUID()}`;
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
    expect(transcriptRecordsIn(entries, STOP_WITHDRAWN_ENTRY).map(({ data }) => data)).toEqual([
      { turnId, messageIds: [lateID], at: expect.any(Number) },
    ]);
    expect(
      entries.some((entry) => {
        const user = UserEntry.safeParse(entry);
        return user.success && user.data.message.tag === lateID;
      })
    ).toBe(false);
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
    const afterStop: unknown[] = (await readFile(stoppedState.sessionFile, "utf8"))
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(transcriptRecordsIn(afterStop, STOP_WITHDRAWN_ENTRY).map(({ data }) => data)).toEqual([
      { turnId, messageIds: [withdrawnID], at: expect.any(Number) },
    ]);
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
