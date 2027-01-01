import { expect, test } from "bun:test";
import { settled } from "@legion/test-fixtures/wait";
import {
  ASK_ID,
  at,
  binary,
  conversationOf,
  createStaleAskFixture,
  HOUR,
  isReminder,
  QUESTION,
  REMINDER_HEAD,
  reminderOf,
  skipped,
  stamps,
  T,
  type Turn,
} from "../test/stale-asks-omp-fixture";

const { staleSession } = createStaleAskFixture();

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "(a) a 25-hour ask continues the turn once with its age, stays quiet a span less a second, through a resume and a move along the tree, and is named again a full span later",
  async () => {
    const session = await staleSession(binary());
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = at(-HOUR - 1);
    await session.prompt("First question.");
    const young = session.stepOf(1);
    expect(young.start.map((read) => read.session)).toEqual([id]);
    expect(young.stop).toEqual([]);
    expect(young.turns.map(isReminder)).toEqual([false]);

    session.state.asOf = T;
    await session.prompt("Second question.");
    const due = session.stepOf(2);
    expect(due.stop.map((read) => read.session)).toEqual([id]);
    const reminder = reminderOf(due.turns);
    expect(reminder).toContain(REMINDER_HEAD);
    expect(reminder).toContain(`1d 1h · question · waiting on person · ACME-1: The deploy`);
    expect(reminder).toContain(QUESTION);
    expect(reminder).toContain(`ask ${ASK_ID}`);

    session.state.asOf = at(24 * HOUR - 1);
    await session.prompt("Third question.");
    expect(session.stepOf(3).start).toHaveLength(1);
    expect(session.stepOf(3).stop).toEqual([]);
    expect(session.stepOf(3).turns.map(isReminder)).toEqual([false]);

    await session.restart();
    await session.prompt("Fourth question.");
    expect(session.stepOf(4).start).toHaveLength(1);
    expect(session.stepOf(4).stop).toEqual([]);
    expect(session.stepOf(4).turns.map(isReminder)).toEqual([false]);

    const { entries } = await session.command({ type: "get_entries" });
    const firstId = (Array.isArray(entries) ? entries : []).flatMap((entry: unknown) =>
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "message" &&
      "id" in entry &&
      typeof entry.id === "string" &&
      JSON.stringify(entry).includes("First question.")
        ? [entry.id]
        : []
    )[0];
    if (firstId === undefined) throw new Error("no entry holds the first question");
    await session.command({ type: "navigate_tree", entryId: firstId, summarize: false });
    await session.prompt("Fifth question.");
    const moved = session.stepOf(5);
    expect(moved.start).toHaveLength(1);
    expect(moved.stop).toEqual([]);
    expect(moved.turns.map(isReminder)).toEqual([false]);
    expect(conversationOf((moved.turns[0] as Turn).request)).not.toContain("Second question.");

    session.state.asOf = at(24 * HOUR);
    await session.prompt("Sixth question.");
    expect(session.stepOf(6).stop).toHaveLength(1);
    expect(reminderOf(session.stepOf(6).turns)).toContain("2d 1h · question");

    await session.end();
    expect([
      ...new Set((await stamps(session.sessions)).map(({ data }) => JSON.stringify(data))),
    ]).toEqual([
      JSON.stringify({ session_id: id, prompted: { [ASK_ID]: T } }),
      JSON.stringify({ session_id: id, prompted: { [ASK_ID]: at(24 * HOUR) } }),
    ]);
  }
);

test.skipIf(skipped)(
  "(d) /fork mints a new session id and inherits none of the parent's cooldown",
  async () => {
    const session = await staleSession(binary());
    const parentId = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("Parent turn.");
    expect(reminderOf(session.stepOf(1).turns)).toContain("1d 1h · question");

    const forked = await session.command({ type: "fork" });
    expect(forked.cancelled).toBe(false);
    const childId = String((await session.command({ type: "get_state" })).sessionId);
    expect(childId).not.toBe(parentId);

    session.state.asOf = at(HOUR);
    await session.prompt("Forked turn.");
    const child = session.stepOf(2);
    expect(child.stop.map((read) => read.session)).toEqual([childId]);
    expect(reminderOf(child.turns)).toContain("1d 2h · question");

    await session.end();
    const recorded = await stamps(session.sessions);
    expect(recorded.map(({ data }) => data)).toContainEqual({
      session_id: parentId,
      prompted: { [ASK_ID]: T },
    });
    expect(recorded.map(({ data }) => data)).toContainEqual({
      session_id: childId,
      prompted: { [ASK_ID]: at(HOUR) },
    });
  }
);

test.skipIf(skipped)(
  "(e) two loaded copies make one turn-start read, one stop read, one continuation and one stamp",
  async () => {
    const session = await staleSession(binary(), { twoCopies: true });
    const id = String((await session.command({ type: "get_state" })).sessionId);

    session.state.asOf = T;
    await session.prompt("First question.");
    const first = session.stepOf(1);
    expect(first.reads.map((read) => read.kind)).toEqual(["start", "stop", "continuation"]);
    const reminder = reminderOf(first.turns);
    expect(reminder.split(REMINDER_HEAD)).toHaveLength(2);

    session.state.asOf = at(HOUR);
    await session.prompt("Second question.");
    const second = session.stepOf(2);
    expect(second.reads).toHaveLength(1);
    expect(second.turns.map(isReminder)).toEqual([false]);

    await session.end();
    expect((await stamps(session.sessions)).map(({ data }) => data)).toEqual([
      { session_id: id, prompted: { [ASK_ID]: T } },
    ]);
  }
);

test.skipIf(skipped)(
  "(j) switching to a new session while A's stop read is held leaks neither prompt nor stamp into B",
  async () => {
    const session = await staleSession(binary());
    const idA = String((await session.command({ type: "get_state" })).sessionId);
    session.state.owner = idA;
    session.state.asOf = T;
    session.state.stopAnswer = "hold";

    session.sendPrompt("Question in A.");
    const heldRead = await settled("A's stop read to reach the stand-in", session.held());
    expect(heldRead.session).toBe(idA);

    const switched = await session.command({ type: "new_session" });
    expect(switched.cancelled).toBe(false);
    session.releaseHold();
    const idB = String((await session.command({ type: "get_state" })).sessionId);
    expect(idB).not.toBe(idA);

    session.state.stopAnswer = "snapshot";
    await session.prompt("Question in B.");
    await session.end();

    const stepB = session.stepOf(2);
    expect(stepB.turns.map(isReminder)).toEqual([false]);
    expect(conversationOf((stepB.turns[0] as Turn).request)).not.toContain(REMINDER_HEAD);
    expect(await stamps(session.sessions)).toEqual([]);
  }
);
