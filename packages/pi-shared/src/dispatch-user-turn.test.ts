import { describe, expect, test } from "bun:test";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptKey,
  handledAttempts,
  parseAttemptKey,
  requestedWriteReceipts,
  typedInputReply,
  WRITE_RESERVATION_ENTRY,
} from "./dispatch-user-turn";

test("attempt recovery preserves message ids containing separators and rejects invalid attempt numbers", () => {
  expect(parseAttemptKey(handledAttemptKey("message#part", 2))).toEqual({
    messageId: "message#part",
    attempt: 2,
  });
  for (const key of [
    "message",
    "#1",
    "message#0",
    "message#-1",
    "message#1.5",
    "message#NaN",
    "message#9007199254740992",
  ])
    expect(parseAttemptKey(key)).toBeUndefined();
});

test("receipt cancellation is independent of handled markers and ignores malformed updates", () => {
  const entry = (customType: string, data: object) => ({ type: "custom", customType, data });
  const attempt = { message_id: "message", attempt: 1 };
  const entries = [
    entry(HANDLED_ATTEMPT_ENTRY, attempt),
    entry(WRITE_RESERVATION_ENTRY, { ...attempt, requested: true }),
    entry(WRITE_RESERVATION_ENTRY, { ...attempt, requested: false }),
    entry(WRITE_RESERVATION_ENTRY, { ...attempt, requested: "true" }),
    entry(WRITE_RESERVATION_ENTRY, { message_id: "message", attempt: "1", requested: true }),
    entry(HANDLED_ATTEMPT_ENTRY, { ...attempt, requested: true }),
    entry(WRITE_RESERVATION_ENTRY, { message_id: "pending", attempt: 2, requested: true }),
  ];
  expect([...requestedWriteReceipts(entries)]).toEqual(["pending#2"]);
  expect([...handledAttempts(entries)]).toEqual(["message#1"]);
});

describe("typedInputReply", () => {
  test("a withdrawn input gets no reply, even when the host returns output", () => {
    for (const text of ["Do not run this queued Send.", "/skill:review queued arguments"]) {
      expect(typedInputReply(text, { handled: "withdrawn" })).toBeUndefined();
      expect(
        typedInputReply(text, { handled: "withdrawn", output: "Output prepared before Stop." })
      ).toBeUndefined();
    }
  });

  test("a non-withdrawn prompt or command still returns its output", () => {
    expect(
      typedInputReply("/force:read queued arguments", {
        handled: "prompt",
        output: "Next turn forced to use read.",
      })
    ).toBe("Next turn forced to use read.");
    expect(typedInputReply("/jobs", { handled: "command", output: "3 jobs running" })).toBe(
      "3 jobs running"
    );
  });
});
