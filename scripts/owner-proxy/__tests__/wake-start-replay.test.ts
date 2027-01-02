import { expect, spyOn, test } from "bun:test";
import type { SourceEvent } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const at = "2026-12-29T10:00:00.000Z";
const arrived = "2026-12-29T09:58:00.000Z";
const questionId = "01222222-1111-4222-8333-444444444444";
const question = {
  item: `dispatch://EXAMPLE-1/ask/${questionId}`,
  project: "EXAMPLE",
  revision: 1,
  arrived,
};
const deployment = { ...question, item: "https://github.com/example/service/actions/runs/5" };
const closed: SourceEvent = {
  id: 12,
  at: arrived,
  item: question,
  state: "closed",
  ownerAnswer: "yes",
  closureRead: {
    event_url: "https://example/api/v2/events?after=11&limit=1000",
    event_id: 12,
    pre_close_url: `https://example/api/v2/asks/${questionId}?as_of=2026-12-29T09%3A57%3A59Z`,
  },
};
const start = { type: "start", kind: "proxy", id: "start", at };
const previousWake = { ...start, type: "wake", id: "prior", full: true };
const empty = { ok: true as const, count: 0, items: [] };

function nextTurn() {
  const next = Promise.withResolvers<null>();
  setImmediate(() => next.resolve(null));
  return next.promise;
}

function deploymentReader(calls: string[]): WakeScope {
  return {
    kind: "deployments",
    mode: () => "shadow",
    waiting: async () => {
      calls.push("deployments");
      return { ok: true, count: 1, items: [deployment] };
    },
    full: async () => empty,
  };
}

function fixture() {
  const records: WakeEntry[] = [];
  const calls: string[] = [];
  const questions: WakeScope = {
    kind: "questions",
    mode: () => "shadow",
    waiting: async () => {
      calls.push("questions");
      return empty;
    },
    full: async () => {
      calls.push("full");
      return empty;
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
    calls.push("questions");
    return { ok: true, count: 1, items: [question] };
  };
  runtime.beforeWork = async () => {
    calls.push("beforeWork");
  };

  const cold = await runWake(runtime);
  expect(calls).toEqual([]);
  expect(records).toEqual([]);
  expect(cold).toMatchObject({ wake: null, cursor: null, sources: {}, work: [], running: 0 });

  records.push({ ...start, event_cursor: 10 });
  const started = await runWake(runtime);
  expect(calls[0]).toBe("questions");
  expect(calls.slice(1, -1).sort()).toEqual(["events:10", "full"]);
  expect(calls.at(-1)).toBe("beforeWork");
  expect(records[1]).toMatchObject({ type: "cursor", cursor: 10, verified: true });
  expect(started.work).toMatchObject([{ item: question.item, slot: 0 }]);
});

test.each([{}, { event_cursor_error: "invalid event head" }])(
  "a wake without a starting boundary leaves replay unavailable (%j)",
  async (boundary) => {
    const { runtime, records, calls, questions } = fixture();
    records.push({ ...start, ...boundary });
    const rows = [
      { id: 11, type: "ask.opened", kind: "question" },
      { id: 12, type: "ask.answered", kind: "question" },
    ];
    runtime.dispatch = {
      head: async () => {
        calls.push("head");
        return 12;
      },
      events: async (after) => {
        calls.push(`events:${after}`);
        return rows.filter(({ id }) => id > after);
      },
    };
    questions.fromEvent = async ({ id }) =>
      id === closed.id ? closed : { id, at: arrived, item: question, state: "waiting" };

    const result = await runWake(runtime);
    expect(result.cursor).toBeNull();
    expect(result.reports).toMatchObject([
      { type: "source_unreadable", message: expect.stringContaining("start boundary") },
    ]);
    expect(result.sources).toMatchObject({ questions: { ok: true, count: 0 } });
    expect(calls).toEqual(["questions", "full"]);
    expect(records.some(({ type }) => type === "cursor" || type === "handled")).toBe(false);
  }
);

test("stalled first replay starts at the saved start boundary", async () => {
  const { runtime, records, calls, questions } = fixture();
  const eventRows = () => records.filter(({ event_id }) => event_id === 12);
  records.push({ ...start, at: "2026-12-29T09:57:00.000Z", event_cursor: 10 }, start, previousWake);
  runtime.sources = [questions, deploymentReader(calls)];
  const rows = [
    { id: 11, type: "issue.updated" },
    { id: 12, type: "ask.answered", kind: "question" },
    { id: 14, type: "issue.updated" },
  ];
  runtime.dispatch = {
    head: async () => 14,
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
  const captureTimer = new Proxy(setTimeout, {
    apply(target, receiver, args) {
      const [callback, delay, ...params] = args;
      if (typeof callback === "function" && delay >= 1000) {
        timers.push({ delay, expire: () => Reflect.apply(callback, undefined, params) });
      }
      return Reflect.apply(target, receiver, args);
    },
  });
  const clock = spyOn(globalThis, "setTimeout").mockImplementation(captureTimer);
  const wake = runWake(runtime);
  try {
    await Promise.race([entered.promise, wake]);
    expect(calls).toContain("events:10");
    const timer = timers.at(-1);
    expect(timer?.delay).toBeLessThan(5 * 60_000);
    timer?.expire();
    const firstWake = await Promise.race([wake, nextTurn()]);
    expect(firstWake?.cursor).toBe(11);
    expect(firstWake?.sources).toMatchObject({
      questions: { ok: true, gap_read: { ok: true } },
      deployments: { ok: true, count: 1 },
    });
    expect(firstWake?.work).toMatchObject([{ item: deployment.item, slot: 0 }]);
    expect(firstWake?.reports[0]).toMatchObject({
      type: "source_unreadable",
      message: expect.stringContaining("time limit"),
    });
    const saved = records.findLast(({ type }) => type === "cursor");
    expect(saved).toMatchObject({ cursor: 11, verified: true });
    expect(eventRows().map(({ type }) => type)).toEqual(["event_wait"]);
  } finally {
    clock.mockRestore();
    detail.resolve(closed);
    await wake;
  }

  expect(eventRows()).toHaveLength(1);
  const resumed = await runWake(runtime);
  expect(resumed.cursor).toBe(14);
  expect(calls.join(" ")).toBe(
    "questions deployments events:10 questions questions deployments events:11 questions"
  );
  expect(eventRows().slice(1)).toMatchObject([
    { type: "owner_answer", closure_read: closed.closureRead },
    { type: "handled", closure_read: closed.closureRead },
  ]);
});

test.each(["waiting_read", "event"] as const)(
  "a blocked %s discovery append allows another waiting read",
  async (path) => {
    const { runtime, records, calls, questions } = fixture();
    records.push({ ...start, event_cursor: 10 }, previousWake);
    const waiting = { ...question, revision: path === "event" ? 0 : question.revision };
    questions.waiting = async () => ({ ok: true, count: 1, items: [waiting] });
    if (path === "event" && runtime.dispatch) {
      let minute = 1;
      runtime.clock = () => new Date(`2026-12-29T10:0${minute}:00.000Z`);
      runtime.dispatch.events = async () => [{ id: 11, type: "ask.edited", kind: "question" }];
      questions.fromEvent = async () => {
        minute = 3;
        return { id: 11, at: "2026-12-29T10:02:00.000Z", item: question, state: "waiting" };
      };
    } else {
      runtime.dispatch = undefined;
    }
    runtime.sources = [questions, deploymentReader(calls)];
    const entered = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const append = runtime.append;
    runtime.append = async (fields) => {
      if (fields.type === "found" && fields.found_by === path && fields.item === question.item) {
        entered.resolve();
        await release.promise;
      }
      return append(fields);
    };
    const wake = runWake(runtime);
    try {
      await entered.promise;
      await nextTurn();
      expect(calls).toContain("deployments");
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
  }
);
