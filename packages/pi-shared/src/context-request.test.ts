import { expect, test } from "bun:test";
import { branchPosition } from "./context-request";

// An aborted reply as Oh My Pi keeps an older one: its role and stop reason stay in memory, and its
// content is read back from the session store on each access (a cold entry).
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
  // The aborted reply and the result of its call do not count as later than the request's end.
  const messages = [{ role: "user", timestamp: 1 }];
  expect(branchPosition(messages, entries)).toEqual({ at: "last", tip: "e3" });
  expect(branchPosition(messages, entries)).toEqual({ at: "last", tip: "e3" });
  expect(reads.count).toBe(1);
});
