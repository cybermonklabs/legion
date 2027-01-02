import { expect, test } from "bun:test";
import {
  assistantRanTool,
  assistantText,
  isInbound,
  LAST_MESSAGE_LIMIT,
  owedReminder,
  phaseStallEntryFrom,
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
  expect(
    phaseStallEntryFrom({
      state: "active",
      count: 2,
      reported: false,
      reportKey: "key-1",
      reportNotBefore: 1_793_000_060_000,
    })
  ).toEqual({
    state: "active",
    count: 2,
    reported: false,
    reportKey: "key-1",
    reportNotBefore: 1_793_000_060_000,
  });
  expect(
    phaseStallEntryFrom({
      state: "active",
      count: 2,
      reported: false,
      reportNotBefore: 1_793_000_060_000,
    })
  ).toEqual({
    state: "active",
    count: 2,
    reported: false,
  });
  for (const bad of ["123", -5, 0, Number.NaN, Number.POSITIVE_INFINITY, null]) {
    expect(
      phaseStallEntryFrom({
        state: "active",
        count: 2,
        reported: false,
        reportKey: "key-1",
        reportNotBefore: bad,
      })
    ).toEqual({
      state: "active",
      count: 2,
      reported: false,
      reportKey: "key-1",
    });
  }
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
test("the reminder text says what to do when handoff_complete is refused HANDOFF_NOT_CURRENT_PHASE", () => {
  for (const work of ["the testing phase of LEGION-208", "the production check of LEGION-208"]) {
    const reminder = owedReminder(work);
    const sentences = reminder.split(/(?<=\.) /);
    expect(reminder.startsWith(`Your turn ended with ${work} still owed`)).toBe(true);
    expect(reminder).toContain("This reminder repeats at the end of every turn");

    const nothingMore = sentences.filter((sentence) =>
      sentence.includes("`HANDOFF_NOT_CURRENT_PHASE`")
    );
    expect(nothingMore).toHaveLength(1);
    expect(nothingMore[0]).toContain(
      "do nothing more for that work: the daemon sends you any next task itself"
    );
    for (const other of ["CHECK_", "HANDOFF_ALREADY_RECORDED"]) {
      expect(nothingMore[0]).not.toContain(other);
    }

    const checkNotOpen = sentences.filter((sentence) => sentence.includes("`CHECK_NOT_OPEN`"));
    expect(checkNotOpen).toHaveLength(1);
    expect(checkNotOpen[0]).toContain(
      "when the answer says that the issue has no open production check, do nothing more for that report"
    );
    expect(checkNotOpen[0]).toEndWith(
      "when the answer names an open check that opened at another time than the " +
        "`check_opened_at` you gave, report again with `check_opened_at` and `look_id` from your " +
        "newest task of that check's current look, which the answer names, or, if you hold no " +
        "task of that look, do nothing more for that report, since the daemon sends you any next " +
        "task of the check itself."
    );
    for (const other of ["`CHECK_LOOK_NOT_OPEN`", "HANDOFF_", "for that work"]) {
      expect(checkNotOpen[0]).not.toContain(other);
    }

    const lookNotOpen = sentences.filter((sentence) => sentence.includes("`CHECK_LOOK_NOT_OPEN`"));
    expect(lookNotOpen).toHaveLength(1);
    for (const step of [
      "the `look_id` you gave is not the id of the current look",
      "if your newest task of that check's current look, which the answer names, gives a `look_id` other than the one you gave",
      "report again with `check_opened_at` and `look_id` from that task",
      "otherwise do nothing more for that report, since the daemon sends you any next task of the check itself",
    ]) {
      expect(lookNotOpen[0]).toContain(step);
    }
    for (const other of ["`CHECK_NOT_OPEN`", "HANDOFF_", "for that work"]) {
      expect(lookNotOpen[0]).not.toContain(other);
    }

    const alreadyRecorded = sentences.filter((sentence) =>
      sentence.includes("`HANDOFF_ALREADY_RECORDED`")
    );
    expect(alreadyRecorded).toHaveLength(1);

    const textCall =
      'court\n<invoke name="legion">\n<parameter name="op">handoff_complete</parameter>\n</invoke>';
    expect(reminderText(textCall, work)).toBe(
      "Your last message holds a tool call written as text, so it did not run: make it a real " +
        `tool call. ${reminder}`
    );
    expect(reminderText("Pushed the change.", work)).toBe(reminder);
  }
});

test("a record's last message does not split a surrogate pair at the limit", () => {
  const emoji = String.fromCodePoint(0x1f600);
  const prefix = "a".repeat(LAST_MESSAGE_LIMIT - 1);
  const text = `${prefix}${emoji}rest`;
  const entry = phaseStallEntryFrom({ state: "active", count: 1, lastMessage: text });
  expect(entry?.lastMessage).toBeDefined();
  expect(entry!.lastMessage!).not.toMatch(/[\uD800-\uDFFF]/u);
  expect(entry!.lastMessage!.length).toBeLessThanOrEqual(LAST_MESSAGE_LIMIT);
  expect(entry!.lastMessage!).toContain(prefix);
});
