import { expect, test } from "bun:test";
import { createOmpGoalContext } from "./omp-goal-context";

const header = "[Dispatch goal context]";
const prompt = { role: "user", timestamp: 101, content: [{ type: "text", text: "Continue" }] };
const entry = { type: "message", id: "branch-message", message: prompt };

function scenario() {
  const context = createOmpGoalContext();
  let state = "initial title";
  let reads = 0;
  const options = {
    sessionId: "current-session",
    visit: 0,
    branch: [entry] as readonly unknown[],
    compacting: false,
    current: () => true,
    read: async () => {
      reads++;
      return { text: `${header}\n${state}`, read_at: "2026-01-01T00:00:00Z", stale: false };
    },
  };
  return {
    context,
    options,
    reads: () => reads,
    setState: (next: string) => {
      state = next;
    },
  };
}

test("reads after the branch compacts even when the last prompt and wake anchor survive", async () => {
  const { context, options, reads, setState } = scenario();
  expect(JSON.stringify(await context([prompt], options))).toContain("initial title");
  setState("updated title");
  expect(await context([prompt], { ...options, compacting: true })).toBeUndefined();
  expect(reads()).toBe(1);
  const branch = [{ type: "compaction", id: "cut-1", firstKeptEntryId: entry.id }, entry];
  const current = await context([prompt], { ...options, branch });
  expect(JSON.stringify(current)).toContain("updated title");
  expect(JSON.stringify(current)).not.toContain("initial title");
  expect(reads()).toBe(2);
});

test("refreshes once for a durable wake, and never adds a second copy to one request", async () => {
  const { context, options, reads, setState } = scenario();
  await context([prompt], options);
  const card = {
    role: "custom",
    customType: "envoy-message",
    timestamp: 102,
    details: { goalWake: "wake-1" },
    content: "Wait ended",
  };
  setState("new holder");
  const request = await context([prompt, card], options);
  expect(JSON.stringify(request)).toContain("new holder");
  expect(request).toBeDefined();
  expect(await context(request ?? [], options)).toBeUndefined();
  const nextRequest = await context([prompt, card], options);
  expect(JSON.stringify(nextRequest)).toContain("new holder");
  expect(reads()).toBe(2);
});

test("does not hand the old session's in-flight context to a session that took its place", async () => {
  const { context, options, setState } = scenario();
  const stale = await options.read();
  const pending = Promise.withResolvers<typeof stale>();
  let current = true;
  const response = context([prompt], {
    ...options,
    current: () => current,
    read: () => pending.promise,
  });
  current = false;
  pending.resolve(stale);
  expect(await response).toBeUndefined();
  setState("replacement title");
  expect(JSON.stringify(await context([prompt], options))).toContain("replacement title");
});

test("a wake in the main loop keeps its context while speculative compaction converts a prefix", async () => {
  const { context, options, reads, setState } = scenario();
  await context([prompt], options);
  setState("wait ended in Dispatch");
  const card = {
    role: "custom",
    customType: "envoy-message",
    timestamp: 102,
    details: { goalWake: "wake-during-speculation" },
    content: "Wait ended",
  };
  const branch = [
    entry,
    { type: "custom_message", id: "card", timestamp: new Date(card.timestamp).toISOString() },
  ];
  const compacting = { ...options, branch, compacting: true };
  expect(await context([prompt], compacting)).toBeUndefined();
  expect(JSON.stringify(await context([prompt, card], compacting))).toContain(
    "wait ended in Dispatch"
  );
  expect(JSON.stringify(await context([prompt, card], compacting))).toContain(
    "wait ended in Dispatch"
  );
  expect(reads()).toBe(2);
});

test("returning to the same session without a turn elsewhere re-reads its current goal", async () => {
  const { context, options, reads, setState } = scenario();
  await context([prompt], options);
  setState("holder changed while away");
  const returned = await context([prompt], { ...options, visit: 1 });
  expect(JSON.stringify(returned)).toContain("holder changed while away");
  expect(reads()).toBe(2);
});
