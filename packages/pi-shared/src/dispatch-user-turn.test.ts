import { describe, expect, test } from "bun:test";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptRecord,
  handledAttempts,
  handledMessages,
  typedInputReply,
} from "./dispatch-user-turn";

/** A handled-attempt record holding `data`. */
function record(id: string, data: unknown): Record<string, unknown> {
  return { type: "custom", customType: HANDLED_ATTEMPT_ENTRY, id, parentId: null, data };
}

describe("handled attempts", () => {
  test("every attempt and every message the records name, malformed records passed over", () => {
    const entries = [
      record("a", { message_id: "m1", attempt: 1 }),
      record("b", { message_id: "m1", attempt: 2 }),
      record("c", { message_id: "m2", attempt: 1 }),
      record("d", { message_id: "m3" }),
      record("e", { message_id: "m1", attempt: 2 }),
      record("f", null),
      { type: "custom_message", customType: HANDLED_ATTEMPT_ENTRY, id: "g", details: {} },
      { type: "custom", customType: "other", id: "h", data: { message_id: "m9", attempt: 1 } },
      record("i", { message_id: "m4", attempt: 1 }),
    ];

    expect([...handledAttempts(entries)]).toEqual(["m1#1", "m1#2", "m2#1", "m4#1"]);
    expect([...handledMessages(entries)]).toEqual(["m1", "m2", "m4"]);
    expect(handledAttemptRecord(entries[0])).toEqual({ messageId: "m1", attempt: 1 });
    expect([3, 5, 6, 7].map((index) => handledAttemptRecord(entries[index]))).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ]);
  });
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
