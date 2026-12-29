import { expect, spyOn, test } from "bun:test";
import type {
  EventIndexRow,
  SourceEvent,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const at = "2026-12-29T10:00:00.000Z";
const arrived = "2026-12-29T09:58:00.000Z";
const question = {
  item: "dispatch://EXAMPLE-1/ask/first",
  project: "EXAMPLE",
  revision: 1,
  arrived,
};
const deployment = {
  item: "https://github.com/example/service/actions/runs/5",
  project: "EXAMPLE",
  revision: 1,
  arrived,
};
const closed: SourceEvent = {
  id: 12,
  at: arrived,
  item: question,
  state: "closed",
  ownerAnswer: "yes",
};
const start: WakeEntry = { type: "start", kind: "proxy", id: "start", at };

function fixture() {
  const records: WakeEntry[] = [];
  const calls: string[] = [];
  const questions: WakeScope = {
    kind: "questions",
    mode: () => "shadow",
    waiting: async () => {
      calls.push("waiting:questions");
      return { ok: true, count: 0, items: [] };
    },
    full: async () => {
      calls.push("full:questions");
      return { ok: true, count: 0, items: [] };
    },
    fromEvent: async () => null,
  };
  const runtime: WakeRuntime = {
    now: new Date(at),
    records,
    sources: [questions],
    dispatch: {
      head: async () => {
        calls.push("head");
        return 10;
      },
      events: async (cursor) => {
        calls.push(`events:${cursor}`);
        return [];
      },
    },
    append: async (fields) => {
      const entry = { ...fields, id: String(records.length), at };
      records.push(entry);
      return entry;
    },
    report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
    alwaysAsk: [],
  };
  return { runtime, records, calls, questions };
}

test("a wake reads and schedules only after a recorded start", async () => {
  const { runtime, records, calls, questions } = fixture();
  questions.waiting = async () => {
    calls.push("waiting:questions");
    return { ok: true, count: 1, items: [question] };
  };
  runtime.beforeWork = async () => {
    calls.push("beforeWork");
  };

  const cold = await runWake(runtime);
  expect(calls).toEqual([]);
  expect(records).toEqual([]);
  expect(cold).toMatchObject({ wake: null, cursor: null, sources: {}, work: [], running: 0 });

  records.push(start);
  const started = await runWake(runtime);
  expect(calls).toEqual(["head", "events:10", "waiting:questions", "full:questions", "beforeWork"]);
  expect(started.work).toMatchObject([{ item: question.item, slot: 0 }]);
});

test("stalled replay recovers waiting work and resumes at its saved cursor", async () => {
  const { runtime, records, calls, questions } = fixture();
  records.push(start, { type: "cursor", kind: "proxy", id: "cursor", at, cursor: 10 });
  records.push({ type: "wake", kind: "proxy", id: "previous-wake", at, full: true });
  runtime.sources = [
    questions,
    {
      kind: "deployments",
      mode: () => "shadow",
      waiting: async () => {
        calls.push("waiting:deployments");
        return { ok: true, count: 1, items: [deployment] };
      },
      full: async () => ({ ok: true, count: 0, items: [] }),
    },
  ];
  const rows: EventIndexRow[] = [
    { id: 11, type: "issue.updated" },
    { id: 12, type: "ask.answered", kind: "question", project: "EXAMPLE" },
    { id: 14, type: "issue.updated" },
  ];
  runtime.dispatch = {
    head: async () => 10,
    events: async (cursor) => {
      calls.push(`events:${cursor}`);
      return rows.filter(({ id }) => id > cursor);
    },
  };
  const entered = Promise.withResolvers<void>();
  const detail = Promise.withResolvers<SourceEvent>();
  questions.fromEvent = async () => {
    entered.resolve();
    return detail.promise;
  };

  const timers: { delay: number; expire(): void }[] = [];
  const captureTimer = new Proxy(globalThis.setTimeout, {
    apply(target, receiver, args: [callback: TimerHandler, delay?: number, ...params: unknown[]]) {
      const [callback, delay, ...params] = args;
      if (typeof callback === "function" && delay !== undefined && delay >= 1000) {
        timers.push({ delay, expire: () => Reflect.apply(callback, undefined, params) });
      }
      return Reflect.apply(target, receiver, args);
    },
  });
  const clock = spyOn(globalThis, "setTimeout").mockImplementation(captureTimer);
  const wake = runWake(runtime);
  try {
    await entered.promise;
    const timer = timers.at(-1);
    if (timer) {
      expect(timer.delay).toBeLessThan(5 * 60_000);
      timer.expire();
    }
    const nextTurn = Promise.withResolvers<null>();
    setImmediate(() => nextTurn.resolve(null));
    const firstWake = await Promise.race([wake, nextTurn.promise]);
    expect(firstWake?.cursor).toBe(11);
    expect(firstWake?.sources).toMatchObject({
      questions: { ok: true, gap_read: { ok: true } },
      deployments: { ok: true, count: 1 },
    });
    expect(firstWake?.work).toMatchObject([{ item: deployment.item, slot: 0 }]);
    expect(firstWake?.reports).toContainEqual(
      expect.objectContaining({
        type: "source_unreadable",
        message: expect.stringContaining("time limit"),
      })
    );
    expect(records.findLast(({ type }) => type === "cursor")?.cursor).toBe(11);
    expect(records.filter(({ event_id }) => event_id === 12).map(({ type }) => type)).toEqual([
      "event_wait",
    ]);
  } finally {
    clock.mockRestore();
    detail.resolve(closed);
    await wake;
  }

  expect(records.some(({ type, event_id }) => type === "handled" && event_id === 12)).toBe(false);
  const resumed = await runWake(runtime);
  expect(resumed.cursor).toBe(14);
  expect(calls.filter((call) => call.startsWith("events:"))).toEqual(["events:10", "events:11"]);
  expect(
    records.filter(({ type, event_id }) => type === "owner_answer" && event_id === 12)
  ).toHaveLength(1);
});

test("a blocked discovery append does not delay another source's waiting read", async () => {
  const { runtime, records, calls, questions } = fixture();
  records.push(start, { type: "wake", kind: "proxy", id: "previous-wake", at, full: true });
  runtime.dispatch = undefined;
  questions.waiting = async () => ({ ok: true, count: 1, items: [question] });
  runtime.sources = [
    questions,
    {
      kind: "deployments",
      mode: () => "shadow",
      waiting: async () => {
        calls.push("waiting:deployments");
        return { ok: true, count: 1, items: [deployment] };
      },
      full: async () => ({ ok: true, count: 0, items: [] }),
    },
  ];
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const append = runtime.append;
  runtime.append = async (fields) => {
    if (fields.type === "found" && fields.item === question.item) {
      entered.resolve();
      await release.promise;
    }
    return append(fields);
  };
  const wake = runWake(runtime);
  try {
    await entered.promise;
    expect(calls).toContain("waiting:deployments");
    expect(records.filter(({ type }) => type === "found")).toHaveLength(0);
  } finally {
    release.resolve();
    await wake;
  }
  expect(records.filter(({ type }) => type === "found").map(({ item }) => item)).toEqual([
    question.item,
    deployment.item,
  ]);
  expect((await wake).work.map(({ item }) => item)).toEqual([deployment.item, question.item]);
});
