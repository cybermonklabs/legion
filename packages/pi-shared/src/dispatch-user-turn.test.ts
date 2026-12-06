import { describe, expect, test } from "bun:test";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttemptRecord,
  handledAttempts,
  handledMessages,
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
