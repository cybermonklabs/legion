import { expect, test } from "bun:test";
import { createGoalContextHook } from "./goal-context-hook";

test("a new compaction reads even when the previous anchor survives; a closed goal adds nothing", async () => {
  const hook = createGoalContextHook();
  const message = { role: "user", timestamp: 1 };
  const branch = [{ type: "message", id: "anchor", message }];
  let reads = 0;
  const request = {
    sessionID: "session",
    branch,
    messages: [message],
    compacting: false,
    read: async () => {
      reads += 1;
      return reads === 1
        ? { kind: "read" as const, at: "2026-12-01T00:00:00Z", text: "First goal read." }
        : { kind: "closed" as const };
    },
  };
  expect(await hook.read(request)).toHaveLength(2);
  hook.replyCompleted(request.sessionID, "stop");
  expect(await hook.read(request)).toBeUndefined();
  expect(reads).toBe(1);
  const compacted = { ...request, branch: [...branch, { type: "compaction", id: "cut" }] };
  expect(await hook.read({ ...compacted, compacting: true })).toBeUndefined();
  expect(reads).toBe(1);
  expect(await hook.read(compacted)).toBeUndefined();
  expect(reads).toBe(2);
  expect(await hook.read(compacted)).toBeUndefined();
  expect(reads).toBe(2);
});
