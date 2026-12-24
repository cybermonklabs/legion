import { expect, test } from "bun:test";
import { branchPosition } from "./context-request";

test("the request's place on the branch reads each failed reply's tool calls once per process", () => {
  const reads = { count: 0 };
  const aborted = { role: "assistant", stopReason: "aborted", timestamp: 2 };
  Object.defineProperty(aborted, "content", {
    enumerable: true,
    get: () => {
      reads.count += 1;
      return [{ type: "toolCall", id: "call-1" }];
    },
  });
  const entries = [
    { type: "message", id: "e1", message: { role: "user", timestamp: 1 } },
    { type: "message", id: "e2", message: aborted },
    {
      type: "message",
      id: "e3",
      message: { role: "toolResult", toolCallId: "call-1", timestamp: 3 },
    },
  ];
  const messages = [{ role: "user", timestamp: 1 }];
  expect(branchPosition(messages, entries)).toEqual({ at: "last", tip: "e3" });
  expect(branchPosition(messages, entries)).toEqual({ at: "last", tip: "e3" });
  expect(reads.count).toBe(1);
});
