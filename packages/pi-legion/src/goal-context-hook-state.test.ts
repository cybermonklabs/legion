import { expect, test } from "bun:test";
import { HANDOFF_PROMPT, SIDE_TURN_NOTICE } from "@legion/pi-shared/context-request";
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
  const request = (
    branch: readonly unknown[],
    compactionPending: boolean,
    messages: readonly unknown[] = [message]
  ) => ({
    sessionID: "session",
    branch,
    messages,
    compacting: false,
    compactionPending,
    read: async () => {
      reads += 1;
      return { kind: "read" as const, at: "2026-12-01T00:00:00Z", text: `Goal read ${reads}.` };
    },
  });
  return {
    message,
    anchor: [{ type: "message", id: "anchor", message }],
    request,
    reads: () => reads,
  };
}

const wake = (timestamp: number) => ({ role: "custom", customType: "envoy", timestamp });
const toolCall = (timestamp: number) => ({ role: "assistant", stopReason: "toolUse", timestamp });
const toolResult = (timestamp: number) => ({ role: "toolResult", toolCallId: "call", timestamp });
const hostMessage = (role: string, text: string, timestamp: number) => ({
  role,
  attribution: "agent",
  content: [{ type: "text", text }],
  timestamp,
});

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

test("a read during a background compaction counts only once answered, and a later reply to a request without the context does not count it", async () => {
  const hook = createGoalContextHook();
  const { message, anchor, request, reads } = countedReads();
  expect(await hook.read(request(anchor, false))).toHaveLength(2);
  hook.replyCompleted("session", "stop");

  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  hook.replyCompleted("session", "error");
  expect(await hook.read(request(anchor, true))).toHaveLength(2);
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(3);

  // A wake's read during the compaction fails. The retry comes after the compaction ended with no
  // entry and carries no context, so the next compaction reads for that turn again.
  const woken = [message, toolCall(2), toolResult(3), wake(4)];
  expect(await hook.read(request(anchor, true, woken))).toHaveLength(5);
  hook.replyCompleted("session", "error");
  expect(await hook.read(request(anchor, false, woken))).toBeUndefined();
  hook.replyCompleted("session", "stop");
  expect(await hook.read(request(anchor, true, woken))).toHaveLength(5);
  expect(reads()).toBe(5);
});

test("each turn that starts during one background compaction reads once, and the turn's tool calls do not read", async () => {
  const hook = createGoalContextHook();
  const { message, anchor, request, reads } = countedReads();
  expect(await hook.read(request(anchor, false))).toHaveLength(2);
  hook.replyCompleted("session", "stop");

  const first = [message, toolCall(2), toolResult(3), wake(4)];
  expect(await hook.read(request(anchor, true, first))).toHaveLength(5);
  hook.replyCompleted("session", "toolUse");
  const called = [...first, toolCall(5), toolResult(6)];
  expect(await hook.read(request(anchor, true, called))).toBeUndefined();
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(2);

  const second = [...called, toolCall(7), wake(8)];
  expect(await hook.read(request(anchor, true, second))).toHaveLength(second.length + 1);
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(3);
});

test("a wake during a background compaction reads when no request saw the previous compaction end, with or without an entry", async () => {
  const hook = createGoalContextHook();
  const { message, anchor, request, reads } = countedReads();
  expect(await hook.read(request(anchor, false))).toHaveLength(2);
  hook.replyCompleted("session", "stop");

  // The first compaction ends with no entry and the next one starts before any request.
  const first = [message, toolCall(2), toolResult(3), wake(4)];
  expect(await hook.read(request(anchor, true, first))).toHaveLength(5);
  hook.replyCompleted("session", "stop");
  const second = [...first, toolCall(5), wake(6)];
  expect(await hook.read(request(anchor, true, second))).toHaveLength(second.length + 1);
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(3);

  // The entry lands, and the host still reports the compaction for the next request; the next
  // compaction starts before any other request.
  const compacted = [...anchor, { type: "compaction", id: "cut" }];
  const summary = { role: "compactionSummary", timestamp: 7 };
  const kept = [summary, wake(6), toolCall(8), toolResult(9)];
  expect(await hook.read(request(compacted, true, kept))).toHaveLength(kept.length + 1);
  hook.replyCompleted("session", "stop");
  const third = [...kept, toolCall(10), wake(11)];
  expect(await hook.read(request(compacted, true, third))).toHaveLength(third.length + 1);
  expect(reads()).toBe(5);
});

test("a side turn or the handoff document's request between a read and its reply leaves the read to count", async () => {
  const hook = createGoalContextHook();
  const { message, anchor, request, reads } = countedReads();
  const compacted = [...anchor, { type: "compaction", id: "cut" }];

  // After a compaction, a side turn runs while the first request's reply streams.
  expect(await hook.read(request(compacted, false))).toHaveLength(2);
  const sideTurn = [
    message,
    hostMessage("developer", SIDE_TURN_NOTICE, 2),
    hostMessage("user", "Check the work.", 3),
  ];
  expect(await hook.read(request(compacted, false, sideTurn))).toBeUndefined();
  hook.replyCompleted("session", "toolUse");
  const called = [message, toolCall(4), toolResult(5)];
  expect(await hook.read(request(compacted, false, called))).toBeUndefined();
  hook.replyCompleted("session", "stop");
  expect(reads()).toBe(1);

  // During a handoff, the handoff document's request comes before the reply of a wake's read.
  const woken = [...called, toolCall(6), wake(7)];
  expect(await hook.read(request(compacted, true, woken))).toHaveLength(woken.length + 1);
  const handoff = [...woken, hostMessage("user", HANDOFF_PROMPT, 8)];
  expect(await hook.read(request(compacted, true, handoff))).toBeUndefined();
  hook.replyCompleted("session", "toolUse");
  const wokenCalled = [...woken, toolCall(9), toolResult(10)];
  expect(await hook.read(request(compacted, true, wokenCalled))).toBeUndefined();
  expect(reads()).toBe(2);
});
