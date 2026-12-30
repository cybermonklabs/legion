import { expect, test } from "bun:test";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

function at(minute: number): string {
  return new Date(Date.UTC(2026, 0, 1, 0, minute)).toISOString();
}

const item = {
  item: "dispatch://SAMPLE-1/ask/waiting",
  project: "SAMPLE",
  revision: 1,
  arrived: at(0),
};

function fixture(overrides: Partial<WakeScope> = {}) {
  const scope: WakeScope = {
    kind: "questions",
    mode: () => "shadow",
    waiting: async () => ({ ok: true, count: 0, items: [], emptyConfirmed: true }),
    full: async () => ({ ok: true, count: 0, items: [], emptyConfirmed: true }),
    fromEvent: async () => null,
    ...overrides,
  };
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at: at(-10), event_cursor: 10 },
  ];
  return {
    records,
    wake: (minute: number, options: Pick<WakeRuntime, "clock" | "dispatch"> = {}) =>
      runWake({
        now: new Date(at(minute)),
        records: [...records],
        ...options,
        sources: [scope],
        append: async (fields) => {
          const entry = { ...fields, id: `record-${records.length}`, at: at(minute) };
          records.push(entry);
          return entry;
        },
        alwaysAsk: [],
        report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
      }),
  };
}

function record(type: string, minute: number, fields: Partial<WakeEntry> = {}): WakeEntry {
  return {
    ...item,
    kind: "questions",
    mode: "shadow",
    type,
    id: `${type}-${minute}`,
    at: at(minute),
    ...fields,
  };
}

test.each([
  [30, []],
  [33, ["verdict_late"]],
] as const)(
  "reports a completed verdict at minute %i only if it missed the deadline",
  async (written, notices) => {
    const run = fixture();
    run.records.push(
      record("found", 0, { found_at: at(0), found_by: "event" }),
      record("slot_free", 0, { free_at: at(0), slot: 0 }),
      record("judging", 15, { started: at(15), judge_session: "judge", slot: 0 }),
      record("verdict", written, { verdict: "act", judge_session: "judge", finished: at(29) })
    );

    const result = await run.wake(35);
    expect(result.work).toEqual([]);
    expect(result.in_flight).toEqual([]);
    expect(result.reports.map(({ type }) => type)).toEqual([...notices]);
  }
);

test.each([
  ["all slots busy until minute 25", 25, ["missed_event"]],
  ["first slot released at minute 12", 12, ["missed_event", "late_discovery"]],
  ["slot free at arrival", null, ["missed_event", "late_discovery"]],
] as const)(
  "checks the original deadline on discovery at minute 50 with %s",
  async (_capacity, firstRelease, notices) => {
    const run = fixture({ full: async () => ({ ok: true, count: 1, items: [item] }) });
    if (firstRelease !== null) {
      for (let slot = 0; slot < 4; slot++) {
        const fields = {
          item: `dispatch://SAMPLE-1/ask/worker-${slot}`,
          judge_session: `worker-${slot}`,
          slot,
        };
        const released = slot === 0 ? firstRelease : 25;
        run.records.push(
          record("judging", -1, { ...fields, id: `judging-${slot}`, started: at(-1) }),
          record("retry", released, { ...fields, id: `retry-${slot}`, finished: at(released) })
        );
      }
    }

    const result = await run.wake(50);
    expect(run.records).toContainEqual(
      expect.objectContaining({
        type: "found",
        item: item.item,
        found_by: "reconcile",
        found_at: at(50),
      })
    );
    expect(
      result.reports.filter((report) => report.item === item.item).map(({ type }) => type)
    ).toEqual([...notices]);
  }
);

test.each(["reconcile", "waiting_read", "gap", "event"] as const)(
  "reports first discovery after the verdict deadline via %s",
  async (path) => {
    let minute = 29;
    const read = async () => {
      minute = 31;
      return { ok: true as const, count: 1, items: [item] };
    };
    const source: Partial<WakeScope> = {};
    if (path === "reconcile") source.full = read;
    if (path === "waiting_read") source.waiting = read;
    if (path === "gap") {
      let reads = 0;
      source.waiting = async () =>
        reads++ === 0 ? { ok: true, count: 0, items: [], emptyConfirmed: true } : read();
    }
    if (path === "event") {
      source.fromEvent = async () => {
        minute = 31;
        return { id: 11, at: at(0), item, state: "waiting" };
      };
    }
    const run = fixture(source);
    const result = await run.wake(29, {
      clock: () => new Date(at(minute)),
      dispatch:
        path === "gap" || path === "event"
          ? {
              head: async () => 10,
              events: async () =>
                path === "gap"
                  ? [{ id: 12, type: "issue.updated" }]
                  : [{ id: 11, type: "question.created", kind: "question" }],
            }
          : undefined,
    });

    expect(
      result.reports.filter(({ type }) => type === "late_discovery" || type === "verdict_late")
    ).toMatchObject([{ type: "late_discovery", item: item.item, at: at(31) }]);
    expect(run.records.filter(({ type }) => type === "found")).toMatchObject([
      { item: item.item, found_by: path, found_at: at(31) },
    ]);
    if (path === "waiting_read") expect(result.sources.questions?.at).toBe(at(31));
    if (path === "gap") expect(result.sources.questions?.gap_read).toMatchObject({ at: at(31) });
    expect((await run.wake(60)).reports).toEqual([]);
    expect((await run.wake(62)).reports.map(({ type }) => type)).toEqual(["verdict_late"]);
  }
);

test("a completed verdict does not repeat an alert sent while its judge was running", async () => {
  const run = fixture();
  run.records.push(
    record("found", 0, { found_at: at(0), found_by: "event" }),
    record("slot_free", 0, { free_at: at(0), slot: 0 }),
    record("judging", 15, { started: at(15), judge_session: "judge", slot: 0 })
  );
  expect((await run.wake(31)).reports.map(({ type }) => type)).toEqual(["verdict_late"]);
  run.records.push(record("verdict", 33, { verdict: "act", judge_session: "judge" }));
  expect((await run.wake(35)).reports).toEqual([]);
});

test("reports the completed item's 33-minute queue wait even when its verdict was on time", async () => {
  const run = fixture();
  run.records.push(
    record("found", 0, { found_at: at(0), found_by: "event" }),
    record("slot_free", 33, { free_at: at(33), slot: 0 }),
    record("judging", 35, { started: at(35), judge_session: "judge", slot: 0 }),
    record("verdict", 55, { verdict: "act", judge_session: "judge" })
  );
  expect((await run.wake(65)).reports).toMatchObject([
    { type: "queue_wait", message: expect.stringContaining("33 minutes") },
  ]);
});

test.each([
  [80, []],
  [83, ["verdict_late"]],
] as const)(
  "uses minute 80 as the recovery deadline for a verdict written at minute %i",
  async (written, notices) => {
    const run = fixture({ full: async () => ({ ok: true, count: 1, items: [item] }) });
    expect((await run.wake(50)).reports.map(({ type }) => type)).toEqual([
      "missed_event",
      "late_discovery",
    ]);
    run.records.push(record("verdict", written, { verdict: "act" }));
    expect((await run.wake(85)).reports.map(({ type }) => type)).toEqual([...notices]);
  }
);

test("a graph item's custom deadline applies to discovery and its completed verdict", async () => {
  const run = fixture({
    kind: "graph_items",
    verdictDueMs: 90 * 60_000,
    full: async () => ({ ok: true, count: 1, items: [item] }),
  });
  expect((await run.wake(80)).reports.map(({ type }) => type)).toEqual(["missed_event"]);
  run.records.push(record("verdict", 91, { kind: "graph_items", verdict: "act" }));
  expect((await run.wake(95)).reports.map(({ type }) => type)).toEqual(["verdict_late"]);
});
