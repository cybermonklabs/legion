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

// Each model request finds its place on the branch, and the main loop's request often ends at a
// message not written yet, which no entry matches: a long session's request walks only the entries
// the branch gained since the last request, as a host that hands a new array of them at each call.
test("the request's place on a branch that grows walks only the entries it gained", () => {
  const reads = new Map<string, number>();
  const entry = (id: string, message: Record<string, unknown>) =>
    Object.defineProperty({ id, message }, "type", {
      enumerable: true,
      get: () => {
        reads.set(id, (reads.get(id) ?? 0) + 1);
        return "message";
      },
    });
  const older = Array.from({ length: 200 }, (_, index) =>
    entry(`e${index}`, { role: index % 2 === 0 ? "user" : "assistant", timestamp: index })
  );
  const unwritten = [{ role: "toolResult", timestamp: 1_000 }];
  expect(branchPosition(unwritten, [...older])).toEqual({ at: "absent" });

  reads.clear();
  const failed = entry("e201", { role: "assistant", stopReason: "error", timestamp: 201 });
  const grown = [...older, entry("e200", { role: "user", timestamp: 200 }), failed];
  expect(branchPosition(unwritten, grown)).toEqual({ at: "absent" });
  // A failed reply after the request's last message is no later message.
  expect(branchPosition([{ role: "user", timestamp: 200 }], [...grown])).toEqual({
    at: "last",
    tip: "e201",
  });
  expect(branchPosition([{ role: "assistant", timestamp: 199 }], [...grown])).toEqual({
    at: "before",
  });
  expect([...reads.keys()].filter((id) => older.some((each) => each.id === id))).toEqual([]);
});
