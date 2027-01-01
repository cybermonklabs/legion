import { describe, expect, test } from "bun:test";
import {
  judgeActivity,
  planQueue,
  type QueueItem,
} from "../../../skills/owner-proxy/scripts/lib/wake-queue.ts";

const minute = 60_000;
const epoch = Date.parse("2026-12-29T10:00:00Z");
const time = (minutes: number) => epoch + minutes * minute;

function item(id: string, entered: number, kind = "questions"): QueueItem {
  return { id, kind, arrived: time(entered) };
}

function busy(started: number, ends: readonly (number | null)[]) {
  return ends.map((ended, slot) => ({
    kind: "questions",
    started: time(started),
    ended: ended === null ? undefined : time(ended),
    slot,
  }));
}

describe("wake queue", () => {
  test("lists work oldest first and uses the logged release as the first free moment", () => {
    const work = [item("newer", 12), item("older", 1)];
    const activity = busy(0, [null, 11, null, null]);
    const queue = planQueue(work, activity, time(14));

    expect(queue.work.map(({ id }) => id)).toEqual(["older", "newer"]);
    expect(queue.ready).toEqual([{ id: "older", slot: 1, freeAt: time(11) }]);
  });

  test("a renewed owner wait releases the preceding judge's occupied slot", () => {
    const claim = {
      id: "approval claim",
      type: "judging",
      kind: "approvals",
      item: "dispatch://TEST-42/ask/approval",
      revision: "same document",
      request_seq: 1,
      at: new Date(time(0)).toISOString(),
      judge_session: "earlier judge",
      slot: 1,
    };
    const sealed = {
      ...claim,
      id: "sealed approval",
      type: "verdict_before",
      at: new Date(time(4)).toISOString(),
    };
    const held = {
      ...claim,
      id: "owner hold",
      type: "owner_wait",
      request_seq: 2,
      at: new Date(time(8)).toISOString(),
      judge_session: "new request",
    };
    const others = busy(0, [null, null, null, null]).filter(({ slot }) => slot !== 1);
    const next = [item("next", 3)];
    const ready = (records: (typeof claim)[]) =>
      planQueue(next, [...others, ...judgeActivity(records).values()], time(10)).ready;
    expect(ready([claim, sealed])).toEqual([]);
    expect(ready([claim, sealed, held])).toEqual([{ id: "next", slot: 1, freeAt: time(8) }]);
  });

  test("uses arrival when a slot was already free", () => {
    const queue = planQueue([item("new", 12)], busy(0, [null, 11, null, null]), time(14));

    expect(queue.ready).toEqual([{ id: "new", slot: 1, freeAt: time(12) }]);
  });

  test("raises capacity before the oldest item breaches 60 minutes without reordering", () => {
    const work = [item("newer", 40), item("oldest", 0), item("middle", 25)];
    const queue = planQueue(work, busy(30, [null, null, null, null]), time(42));

    expect(queue.limit).toBe(12);
    expect(queue.ready.map(({ id }) => id)).toEqual(["oldest", "middle", "newer"]);
    expect(queue.ready[0]?.freeAt).toBe(time(42));
  });

  test("a custom kind's deadline does not raise the standard limit", () => {
    const waiting = { ...item("graph", 0, "graph_items"), cap: 2, verdictDueMs: 24 * 60 * minute };
    const queue = planQueue([waiting], busy(30, [null, null, null, null]), time(42));

    expect(queue.limit).toBe(4);
    expect(queue.ready).toEqual([]);
  });

  test("keeps a recorded free time while it allocates the open slot", () => {
    const work = [{ ...item("waiting", 1), freeAt: time(10) }];
    const queue = planQueue(work, busy(0, [null, 11, null, null]), time(14));

    expect(queue.ready).toEqual([{ id: "waiting", slot: 1, freeAt: time(10) }]);
  });

  test("allocates standard work ahead of graph items and respects the kind cap", () => {
    const graph = { ...item("graph", 1, "graph_items"), cap: 1, verdictDueMs: 24 * 60 * minute };
    const activity = [{ kind: "graph_items", started: time(0), slot: 0 }];
    const queue = planQueue([graph, item("question", 8)], activity, time(10));

    expect(queue.work.map(({ id }) => id)).toEqual(["question", "graph"]);
    expect(queue.ready.map(({ id }) => id)).toEqual(["question"]);
  });
});
