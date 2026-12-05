import { describe, expect, test } from "bun:test";
import { carriedByRule } from "../test/carry-census";
import {
  HANDLED_ATTEMPT_CARRY,
  HANDLED_ATTEMPT_ENTRY,
  handledAttempts,
  handledMessages,
} from "./dispatch-user-turn";
import type { CarryEntry } from "./pi-types";

const HOUR = 3_600_000;
const START = Date.parse("2026-12-01T00:00:00.000Z");

/** A handled-attempt record of `message`'s `attempt`, `hour` hours in, on a branch or off it. */
function record(id: string, hour: number, data: unknown): CarryEntry {
  return {
    type: "custom",
    customType: HANDLED_ATTEMPT_ENTRY,
    id,
    parentId: null,
    timestamp: new Date(START + hour * HOUR).toISOString(),
    data,
  };
}

describe("handled attempts read a resume record's fold of them as the records it folded", () => {
  test("every attempt and every message of every branch, malformed records passed over", () => {
    const before = [
      record("a", 1, { message_id: "m1", attempt: 1 }),
      record("b", 2, { message_id: "m1", attempt: 2 }),
      record("c", 3, { message_id: "m2", attempt: 1 }),
      record("d", 4, { message_id: "m3" }),
      record("e", 5, { message_id: "m1", attempt: 2 }),
      record("f", 200, { message_id: "m4", attempt: 1 }),
    ];
    const after = [record("g", 201, { message_id: "m5", attempt: 3 })];
    const offPath = new Set(["c", "f"]);
    const carried = carriedByRule(HANDLED_ATTEMPT_CARRY.spec, before, {
      sessionId: "ses",
      now: START + 201 * HOUR,
      onPath: (entry) => !offPath.has(String(entry.id)),
    });
    // A later record folds the newer records onto this one's fold, as the host does.
    const again = carriedByRule(HANDLED_ATTEMPT_CARRY.spec, [...carried, ...after], {
      sessionId: "ses",
      now: START + 202 * HOUR,
    });

    expect(carried).toHaveLength(1);
    expect(handledAttempts([...carried, ...after])).toEqual(handledAttempts([...before, ...after]));
    expect(handledMessages([...carried, ...after])).toEqual(handledMessages([...before, ...after]));
    expect(handledAttempts(again)).toEqual(handledAttempts([...before, ...after]));
    expect([...handledAttempts(again)].sort()).toEqual(["m1#1", "m1#2", "m2#1", "m4#1", "m5#3"]);
  });
});
