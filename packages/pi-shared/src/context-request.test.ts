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
  expect(branchPosition([{ role: "user", timestamp: 200 }], [...grown])).toEqual({
    at: "last",
    tip: "e201",
  });
  expect(branchPosition([{ role: "assistant", timestamp: 199 }], [...grown])).toEqual({
    at: "before",
  });
  expect([...reads.keys()].filter((id) => older.some((each) => each.id === id))).toEqual([]);
});
