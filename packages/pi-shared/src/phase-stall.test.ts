import { expect, test } from "bun:test";
import {
  assistantRanTool,
  assistantText,
  isInbound,
  LAST_MESSAGE_LIMIT,
  owedReminder,
  phaseStallEntryFrom,
  quietReminderText,
  reminderText,
  stepPhaseStall,
  turnEndOf,
} from "./phase-stall";

const assistant = (...content: unknown[]) => ({ role: "assistant", content });

test("a tool call under either host's block name is a tool call the turn ran", () => {
  expect(
    assistantRanTool(
      assistant(
        { type: "text", text: "Reading the file." },
        { type: "toolCall", id: "call_1", name: "read", arguments: { path: "main.py" } }
      )
    )
  ).toBe(true);
  expect(
    assistantRanTool(
      assistant({ type: "tool_use", id: "toolu_1", name: "read", input: { path: "main.py" } })
    )
  ).toBe(true);
});

test("a message with no tool-call block, or one that is not the assistant's, ran no tool", () => {
  expect(assistantRanTool(assistant({ type: "text", text: "Done." }))).toBe(false);
  expect(assistantRanTool(assistant({ type: "thinking", thinking: "Hmm." }))).toBe(false);
  expect(
    assistantRanTool({
      role: "user",
      content: [{ type: "toolCall", id: "call_1", name: "read", arguments: {} }],
    })
  ).toBe(false);
  expect(assistantRanTool(undefined)).toBe(false);
});

test("an assistant message's text is its text blocks joined, and nothing of its tool calls", () => {
  expect(
    assistantText(
      assistant(
        { type: "text", text: "Pushed." },
        { type: "toolCall", id: "call_1", name: "bash", arguments: { command: "ls" } },
        { type: "text", text: "WAITING: CI." }
      )
    )
  ).toBe("Pushed.\n\nWAITING: CI.");
});

test("a reply the provider refused classifies as the refusal, not as what the worker said", () => {
  expect(
    turnEndOf({
      ...assistant({ type: "text", text: "" }),
      stopReason: "error",
      errorMessage: "Overloaded: the model is busy",
    })
  ).toEqual({ kind: "refused", message: "Overloaded: the model is busy" });
  expect(turnEndOf({ ...assistant(), stopReason: "error" })).toEqual({
    kind: "refused",
    message: "error",
  });
  expect(
    turnEndOf({ ...assistant({ type: "text", text: "Pushed." }), stopReason: "stop" })
  ).toEqual({ kind: "settle", lastAssistantText: "Pushed." });
});

test("a refused turn earns no reminder and moves nothing", () => {
  const active = { state: "active", count: 2 } as const;
  expect(stepPhaseStall(active, { kind: "refused", message: "Overloaded" })).toEqual({
    state: active,
  });
  const waiting = { state: "waiting", count: 1 } as const;
  expect(stepPhaseStall(waiting, { kind: "refused", message: "Overloaded" })).toEqual({
    state: waiting,
  });
});

test("a record an earlier build wrote, with no last message, still reads", () => {
  expect(phaseStallEntryFrom({ state: "active", count: 2, reported: false })).toEqual({
    state: "active",
    count: 2,
    reported: false,
  });
});

test("every state an earlier release recorded reads as the rhythm it now is", () => {
  expect(phaseStallEntryFrom({ state: "open", count: 2, reported: true })).toEqual({
    state: "active",
    count: 2,
    reported: true,
  });
  expect(phaseStallEntryFrom({ state: "closed", count: 0, reported: false })).toEqual({
    state: "active",
    count: 0,
    reported: false,
  });
  expect(phaseStallEntryFrom({ state: "waiting", count: 1 })).toEqual({
    state: "waiting",
    count: 1,
    reported: false,
  });
  for (const state of ["quiet", "text-call"]) {
    expect(phaseStallEntryFrom({ state, count: 4 })).toEqual({
      state: "active",
      count: 0,
      reported: false,
    });
  }
  expect(phaseStallEntryFrom({ state: "awaiting-update", count: 0 })).toBeUndefined();
  expect(phaseStallEntryFrom({ state: 7 })).toBeUndefined();
});

test("a record's last message reads back no longer than the notice quotes", () => {
  expect(
    phaseStallEntryFrom({ state: "active", count: 1, reported: false, lastMessage: "Pushed." })
  ).toEqual({ state: "active", count: 1, reported: false, lastMessage: "Pushed." });
  const long = "x".repeat(LAST_MESSAGE_LIMIT + 40);
  expect(phaseStallEntryFrom({ state: "active", count: 1, lastMessage: long })?.lastMessage).toBe(
    long.slice(0, LAST_MESSAGE_LIMIT)
  );
  expect(phaseStallEntryFrom({ state: "active", count: 1, lastMessage: 7 })).toEqual({
    state: "active",
    count: 1,
    reported: false,
  });
});

test("every message from outside the session is one inbound input, and the reminder's own is none", () => {
  expect(isInbound({ role: "user", content: "Run the update." })).toBe(true);
  expect(isInbound({ role: "custom", customType: "envoy-message", details: {} })).toBe(true);
  expect(isInbound({ role: "custom", customType: "legion-phase-reminder" })).toBe(false);
  expect(isInbound({ role: "assistant", content: [] })).toBe(false);
  for (const state of ["active", "waiting", "awaiting-update"] as const) {
    expect(stepPhaseStall({ state, count: 3 }, { kind: "inbound" })).toEqual({
      state: { state: "active", count: 0 },
    });
  }
});

test("a worker that answered the update message stands in awaiting-update, where a settle earns no reminder", () => {
  const answered = stepPhaseStall({ state: "active", count: 2 }, { kind: "update-answered" });
  expect(answered).toEqual({ state: { state: "awaiting-update", count: 0 } });
  expect(
    stepPhaseStall(answered.state, { kind: "settle", lastAssistantText: "Pushed and answered." })
  ).toEqual({ state: { state: "awaiting-update", count: 0 } });
  expect(stepPhaseStall(answered.state, { kind: "tool-call" })).toEqual({
    state: { state: "awaiting-update", count: 0 },
  });
  expect(stepPhaseStall(answered.state, { kind: "inbound" })).toEqual({
    state: { state: "active", count: 0 },
  });
  expect(stepPhaseStall(answered.state, { kind: "reminded" })).toEqual({
    state: { state: "active", count: 1 },
  });
});

test("a settle with the worker's own background work running earns no reminder", () => {
  expect(
    stepPhaseStall(
      { state: "active", count: 2 },
      { kind: "settle", lastAssistantText: "Started the build.", backgroundWork: true }
    )
  ).toEqual({ state: { state: "waiting", count: 2 } });
});

test("a settle with no background work left running earns a reminder, as it always did", () => {
  for (const backgroundWork of [false, undefined]) {
    expect(
      stepPhaseStall(
        { state: "active", count: 2 },
        { kind: "settle", lastAssistantText: "Started the build.", backgroundWork }
      )
    ).toEqual({ state: { state: "active", count: 2 }, remind: true });
  }
});

test("a reply with a WAITING line earns the reminder any settle earns", () => {
  for (const lastAssistantText of ["WAITING on CI.", "Pushed.\n**WAITING**: the review."]) {
    expect(
      stepPhaseStall({ state: "active", count: 1 }, { kind: "settle", lastAssistantText })
    ).toEqual({ state: { state: "active", count: 1 }, remind: true });
  }
});

test("a settle in a quiet wait earns none, and the wait ends on a reminder", () => {
  expect(
    stepPhaseStall(
      { state: "waiting", count: 2 },
      { kind: "settle", lastAssistantText: "Done.", backgroundWork: true }
    )
  ).toEqual({ state: { state: "waiting", count: 2 } });
  expect(stepPhaseStall({ state: "waiting", count: 2 }, { kind: "reminded" })).toEqual({
    state: { state: "active", count: 3 },
  });
});

// If this test fails because it is brittle, delete it.
test("the reminder distinguishes stale phase completions from stale production checks", () => {
  for (const work of ["the testing phase of LEGION-208", "the production check of LEGION-208"]) {
    const reminder = owedReminder(work);
    const paragraphs = reminder.split("\n\n");
    expect(reminder.startsWith(`Your turn ended with ${work} still owed`)).toBe(true);
    expect(reminder).toContain("This reminder repeats at the end of every turn");

    const stalePhase = paragraphs.filter((paragraph) =>
      paragraph.includes("`HANDOFF_NOT_CURRENT_PHASE`")
    );
    expect(stalePhase).toHaveLength(1);
    expect(stalePhase[0]).toContain("stop work on the phase or step");
    expect(stalePhase[0]).toContain("Legion sends any next task");
    for (const other of ["CHECK_", "HANDOFF_ALREADY_RECORDED"]) {
      expect(stalePhase[0]).not.toContain(other);
    }

    const staleCheck = paragraphs.filter((paragraph) => paragraph.includes("`CHECK_NOT_OPEN`"));
    expect(staleCheck).toHaveLength(1);
    expect(staleCheck[0]).toContain(
      "drop the report unless the refusal says another production check is open"
    );
    expect(staleCheck[0]).toContain("Its `check_opened_at` must differ");
    expect(staleCheck[0]).toContain("`check_opened_at` and `look_id` from its task");
    expect(staleCheck[0]).toContain("Drop the report if you cannot identify a matching task");
    expect(staleCheck[0]).not.toContain("HANDOFF_");
    expect(staleCheck[0]).not.toContain("`CHECK_LOOK_NOT_OPEN`");

    const staleLook = paragraphs.filter((paragraph) => paragraph.includes("`CHECK_LOOK_NOT_OPEN`"));
    expect(staleLook).toHaveLength(1);
    expect(staleLook[0]).toContain(
      "the same `check_opened_at` you sent and the look number in the refusal"
    );
    expect(staleLook[0]).toContain("a different `look_id`");
    expect(staleLook[0]).toContain("Use both fields from that task. Otherwise drop the report");
    expect(staleLook[0]).not.toContain("HANDOFF_");
    expect(staleLook[0]).not.toContain("`CHECK_NOT_OPEN`");

    expect(
      paragraphs.filter((paragraph) => paragraph.includes("`HANDOFF_ALREADY_RECORDED`"))
    ).toHaveLength(1);
  }
});

test("a text-shaped call adds the same correction the quiet wait sends by itself", () => {
  const work = "the testing phase of LEGION-208";
  const reminder = owedReminder(work);
  const textCall =
    'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n</invoke>';
  const correction = quietReminderText(textCall);
  expect(correction).toBeTruthy();
  expect(reminderText(textCall, work)).toBe(`${correction} ${reminder}`);
  expect(reminderText("Pushed the change.", work)).toBe(reminder);
  expect(quietReminderText("Pushed the change.")).toBeUndefined();
});
