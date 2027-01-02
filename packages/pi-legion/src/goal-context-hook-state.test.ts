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
    compactionPending: false,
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

test("a goal context whose plans and tasks could not be read is shown, and each next request reads again until a whole read is answered", async () => {
  const hook = createGoalContextHook();
  const message = { role: "user", timestamp: 1 };
  const branch = [{ type: "message", id: "anchor", message }];
  const reason = "GET /legion/v1/state?view=goal failed with 502: goal task state unavailable";
  const at = "2026-12-01T00:00:00Z";
  const answers = [
    { kind: "partial" as const, at, reason, text: "Goal without its tasks." },
    { kind: "partial" as const, at, reason, text: "Goal without its tasks, again." },
    { kind: "read" as const, at, text: "Whole goal read." },
  ];
  let reads = 0;
  const request = {
    sessionID: "session",
    branch,
    messages: [message],
    compacting: false,
    compactionPending: false,
    read: async () => {
      const answer = answers[reads];
      reads += 1;
      if (answer === undefined) throw new Error("no read expected");
      return answer;
    },
  };
  const shown = async () => JSON.stringify((await hook.read(request))?.at(-1));

  expect(await shown()).toContain("Goal without its tasks.");
  hook.replyCompleted(request.sessionID, "stop");
  expect(await shown()).toContain("Goal without its tasks, again.");
  hook.replyCompleted(request.sessionID, "stop");
  expect(await shown()).toContain("Whole goal read.");
  hook.replyCompleted(request.sessionID, "stop");
  expect(await hook.read(request)).toBeUndefined();
  expect(reads).toBe(3);
});

test("after a compaction, a goal context whose plans and tasks could not be read is shown on each next request until a whole read is answered, which then holds until the next compaction", async () => {
  const hook = createGoalContextHook();
  const message = { role: "user", timestamp: 1 };
  const anchor = [{ type: "message", id: "anchor", message }];
  const reason = "GET /legion/v1/state?view=goal failed with 502: goal task state unavailable";
  const at = "2026-12-01T00:00:00Z";
  const answers = [
    { kind: "read" as const, at, text: "Whole goal before the compaction." },
    { kind: "partial" as const, at, reason, text: "Goal without its tasks after the compaction." },
    { kind: "partial" as const, at, reason, text: "Goal without its tasks, again." },
    { kind: "read" as const, at, text: "Whole goal after the compaction." },
    { kind: "read" as const, at, text: "Whole goal after the second compaction." },
  ];
  let reads = 0;
  const request = (branch: readonly unknown[]) => ({
    sessionID: "session",
    branch,
    messages: [message],
    compacting: false,
    compactionPending: false,
    read: async () => {
      const answer = answers[reads];
      reads += 1;
      if (answer === undefined) throw new Error("no read expected");
      return answer;
    },
  });
  const shown = async (branch: readonly unknown[]) =>
    JSON.stringify((await hook.read(request(branch)))?.at(-1));
  const compacted = [...anchor, { type: "compaction", id: "cut" }];

  expect(await shown(anchor)).toContain("Whole goal before the compaction.");
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(anchor))).toBeUndefined();
  expect(reads).toBe(1);

  expect(await hook.read({ ...request(compacted), compacting: true })).toBeUndefined();
  expect(reads).toBe(1);
  expect(await shown(compacted)).toContain("Goal without its tasks after the compaction.");
  hook.replyCompleted("session", "stop");
  expect(await shown(compacted)).toContain("Goal without its tasks, again.");
  hook.replyCompleted("session", "stop");
  expect(await shown(compacted)).toContain("Whole goal after the compaction.");
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(compacted))).toBeUndefined();
  expect(reads).toBe(4);

  const again = [...compacted, { type: "compaction", id: "cut-2" }];
  expect(await shown(again)).toContain("Whole goal after the second compaction.");
  expect(reads).toBe(5);
});

function countedReads() {
  const message = { role: "user", timestamp: 1 };
  let reads = 0;
  const request = (branch: readonly unknown[], compactionPending: boolean) => ({
    sessionID: "session",
    branch,
    messages: [message],
    compacting: false,
    compactionPending,
    read: async () => {
      reads += 1;
      return { kind: "read" as const, at: "2026-12-01T00:00:00Z", text: `Goal read ${reads}.` };
    },
  });
  return { anchor: [{ type: "message", id: "anchor", message }], request, reads: () => reads };
}

test("a turn that starts while a compaction is written in the background reads once, and the request after its entry lands reads again", async () => {
  const hook = createGoalContextHook();
  const { anchor, request, reads } = countedReads();
  expect(await hook.read(request(anchor, false))).toHaveLength(2);
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(anchor, false))).toBeUndefined();
  expect(reads()).toBe(1);

  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(anchor, true))).toBeUndefined();
  expect(reads()).toBe(2);

  const compacted = [...anchor, { type: "compaction", id: "cut" }];
  expect(await hook.read(request(compacted, true))).toHaveLength(2);
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(compacted, false))).toBeUndefined();
  expect(reads()).toBe(3);
});

test("a read during a background compaction counts only once answered, and a compaction that ends with no entry leaves the next one due", async () => {
  const hook = createGoalContextHook();
  const { anchor, request, reads } = countedReads();
  expect(await hook.read(request(anchor, false))).toHaveLength(2);
  hook.replyCompleted("session", "stop");

  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  hook.replyCompleted("session", "error");
  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(3);

  expect(await hook.read(request(anchor, false))).toBeUndefined();
  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  expect(reads()).toBe(4);
});
