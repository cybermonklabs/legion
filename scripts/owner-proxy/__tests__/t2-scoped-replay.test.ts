import { expect, spyOn, test } from "bun:test";
import { setImmediate as nextTurn } from "node:timers/promises";
import { shadowDispatchFallback } from "../../../skills/owner-proxy/scripts/kinds/dispatch/shadow-compat.ts";
import {
  createDispatchKindSources,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import { sourceScopeForMode } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  effectiveMode,
  type Mode,
  type ProxyConfig,
} from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const origin = "https://dispatch.example.org";
const at = "2026-12-29T10:00:00.000Z";
const ask11 = "a2f7166e-8605-4159-8103-915832754011";
const ask12 = "a2f7166e-8605-4159-8103-915832754012";
const artifact = "a2f7166e-8605-4159-8103-915832754001";
const question = {
  id: ask12,
  kind: "question",
  project: "LIVE",
  issue_key: "LIVE-2",
  created_at: at,
};
const approvalInbox = "/api/v2/asks?state=open&waiting_on=me&kind=approval&limit=200";
const questionInbox = "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200";
const inboxQuestion = { ...question, last_reply: null };

function inboxPage(items: readonly unknown[] = []) {
  return { items, total: items.length, limit: 200, offset: 0 };
}

function eventPage(
  url: URL,
  rows: readonly { id: number; type: string | null; project: string; payload: unknown }[],
  pageSize = 1000
) {
  const after = Number(url.searchParams.get("after"));
  expect(`${url.pathname}${url.search}`).toBe(`/api/v2/events?after=${after}&limit=1000`);
  return {
    items: rows.filter(({ id }) => id > after).slice(0, pageSize),
    next: null,
  };
}

function fixtureConfig(approvals: Mode, questions: Mode, projects: ProxyConfig["projects"] = {}) {
  return {
    owner: { email: "owner@example.org", github: "owner" },
    kinds: { approvals, questions, code_owner_reviews: "off", deployments: "off" },
    projects,
    graph: { mode: "off" },
  } as ProxyConfig;
}

const legacyCases = [
  { name: "approvals off", config: fixtureConfig("off", "shadow"), live: "questions" },
  { name: "questions off", config: fixtureConfig("shadow", "off"), live: "approvals" },
  {
    name: "project excluded",
    config: fixtureConfig("shadow", "shadow", { OFF: { kinds: { questions: "off" } } }),
    live: "questions",
  },
] as const;

for (const { name, config, live } of legacyCases) {
  test(`the Inbox filters eligible work and the shadow event guard holds with ${name}`, async () => {
    const calls: string[] = [];
    const inbox = live === "approvals" ? approvalInbox : questionInbox;
    const fallback = shadowDispatchFallback(
      origin,
      origin,
      () => undefined,
      async () => {}
    );
    const read: DispatchRead = async (_config, path) => {
      calls.push(path);
      if (path === inbox) {
        return inboxPage(
          [
            { ...inboxQuestion, state: "open", waiting_on: "human" },
            {
              ...inboxQuestion,
              id: ask11,
              kind: "approval",
              artifact_id: artifact,
              approval: { documents: [{ artifact_id: artifact, requested_version: 1 }] },
              state: "open",
              waiting_on: "human",
            },
            {
              ...inboxQuestion,
              id: "a2f7166e-8605-4159-8103-915832754013",
              project: "OFF",
              issue_key: "OFF-1",
              state: "open",
              waiting_on: "human",
            },
          ].filter(({ kind }) => kind === (live === "approvals" ? "approval" : "question"))
        );
      }
      throw new Error(`Unexpected request ${path}`);
    };
    const source = createDispatchKindSources(read)[live === "approvals" ? 0 : 1];
    const scope = {
      ...sourceScopeForMode(config, (project) => effectiveMode(config, [], live, project)),
      dispatchFallback: fallback,
    };
    const waiting = await source.readWaiting(scope);
    const full = await source.readFull(scope);
    const events = await readDispatchEventIndex(config, 10, read, fallback).catch(String);
    expect(calls).toEqual([inbox, inbox]);
    const items =
      live === "approvals"
        ? [`dispatch://LIVE-2/ask/${ask11}`]
        : [
            `dispatch://LIVE-2/ask/${ask12}`,
            ...(name === "approvals off"
              ? ["dispatch://OFF-1/ask/a2f7166e-8605-4159-8103-915832754013"]
              : []),
          ];
    for (const result of [waiting, full]) {
      expect(result).toMatchObject({ ok: true, count: items.length });
      if (!result.ok) throw new Error(result.error);
      expect(result.items.map(({ item }) => item)).toEqual(items);
    }
    expect(events).toContain("requires scoped reads");
  });
}

function replayFixture(read: DispatchRead, mode: (project?: string) => Mode = () => "shadow") {
  const config = fixtureConfig("off", "shadow");
  const [, questions] = createDispatchKindSources(read);
  const scope = { config };
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at, event_cursor: 10 },
    { type: "wake", kind: "proxy", id: "previous", at, full: true },
  ];
  const execute = (deadlineMs?: number) => {
    const runtime: WakeRuntime = {
      now: new Date(at),
      deadlineMs,
      records: [...records],
      sources: [
        {
          kind: "questions",
          mode,
          waiting: () => questions.readWaiting(scope),
          full: () => questions.readFull(scope),
          fromEvent: (row) => questions.fromEvents?.(row, scope) ?? Promise.resolve(null),
        },
      ],
      dispatch: {
        pageSize: 2,
        head: async () => 12,
        events: (cursor) => readDispatchEventIndex(config, cursor, read),
      },
      append: async (fields) => {
        const entry = { ...fields, id: String(records.length), at };
        records.push(entry);
        return entry;
      },
      report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
      alwaysAsk: [],
    };
    return runWake(runtime);
  };
  return { execute, records };
}

test.each([
  { issue: "LIVE-2", document: null, item: `dispatch://LIVE-2/ask/${ask12}` },
  { issue: null, document: artifact, item: `dispatch://LIVE/artifact/${artifact}/ask/${ask12}` },
])(
  "a quiet wake queues the same-version approval hand-back for $item from the latest Inbox reply",
  async ({ issue, document, item }) => {
    const config = fixtureConfig("shadow", "off");
    const original = "2026-12-29T09:45:00.000001Z";
    const renewed = "2026-12-29T09:59:00.000042Z";
    const completed = "2026-12-29T09:50:00.000Z";
    const documents = [{ artifact_id: artifact, version: 2 }];
    const requests: string[] = [];
    const [approvals] = createDispatchKindSources(async (_config, path) => {
      requests.push(path);
      if (path !== approvalInbox) throw new Error(`Unexpected request ${path}`);
      return inboxPage([
        {
          id: ask12,
          kind: "approval",
          project: "LIVE",
          issue_key: issue,
          artifact_id: document,
          created_at: original,
          edited_at: null,
          revision: 0,
          approval: {
            artifact_id: artifact,
            documents: [{ artifact_id: artifact, requested_version: 2 }],
          },
          last_reply: { id: ask11, created_at: renewed, text: "The owner replied" },
        },
      ]);
    });
    const scope = { config };
    const records: WakeEntry[] = [
      { type: "start", kind: "proxy", id: "start", at: original, event_cursor: 220 },
      { type: "wake", kind: "proxy", id: "previous", at: completed, full: true },
      {
        type: "verdict",
        kind: "approvals",
        id: "completed",
        at: completed,
        item,
        project: "LIVE",
        revision: { documents },
        arrived: original,
        revision_arrived: original,
        request_seq: 41,
      },
    ];
    const result = await runWake({
      now: new Date(at),
      records: [...records],
      sources: [
        {
          kind: "approvals",
          mode: () => "shadow",
          waiting: () => approvals.readWaiting(scope),
          full: () => approvals.readFull(scope),
          fromEvent: (row) => approvals.fromEvents?.(row, scope) ?? Promise.resolve(null),
        },
      ],
      dispatch: { pageSize: 2, head: async () => 220, events: async () => [] },
      append: async (fields) => {
        const entry = { ...fields, id: String(records.length), at };
        records.push(entry);
        return entry;
      },
      report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
      alwaysAsk: [],
    });
    expect(requests).toEqual([approvalInbox]);
    expect(records.filter((entry) => entry.type === "found")).toHaveLength(1);
    expect(result.work).toMatchObject([
      {
        item,
        arrived: original,
        revision: { documents },
        last_reply_at: renewed,
      },
    ]);
  }
);

test("a malformed Inbox row is reported with its valid sibling still queued", async () => {
  const { execute } = replayFixture(async (_config, path) => {
    if (path === "/api/v2/events?after=10&limit=1000") {
      return eventPage(new URL(path, origin), []);
    }
    if (path === questionInbox) {
      return inboxPage([{ ...inboxQuestion, id: ask11, created_at: null }, inboxQuestion]);
    }
    throw new Error(`Unexpected request ${path}`);
  });
  const result = await execute();
  expect(result.work.map(({ item }) => item)).toEqual([`dispatch://LIVE-2/ask/${ask12}`]);
  expect(result.reports).toContainEqual(
    expect.objectContaining({
      kind: "questions",
      type: "source_unreadable",
      message: expect.stringContaining("ask arrival"),
    })
  );
});

for (const fault of ["HTTP 503", "malformed index row"] as const) {
  test(`${fault} on event 11 leaves it pending while recording closed event 12`, async () => {
    let repaired = false;
    const detailReads: number[] = [];
    const indexReads: number[] = [];
    const { execute, records } = replayFixture(async (config, path) => {
      const url = new URL(path, origin);
      if (path === questionInbox) return inboxPage();
      if (url.pathname === "/api/v2/events") {
        const after = Number(url.searchParams.get("after"));
        indexReads.push(after);
        const type = "ask.answered";
        return eventPage(url, [
          {
            id: 11,
            project: "LIVE",
            payload: question,
            type: fault === "malformed index row" && !repaired ? null : type,
          },
          { id: 12, project: "LIVE", payload: question, type },
        ]);
      }
      if (
        path === "/api/v2/events/11?assignee=me&kind=ask" ||
        path === "/api/v2/events/12?assignee=me&kind=ask"
      ) {
        const id = Number(url.pathname.split("/").at(-1));
        detailReads.push(id);
        if (id === 11 && !repaired) throw new Error("HTTP 503 from Dispatch event detail");
        return {
          id,
          project: "LIVE",
          type: "ask.answered",
          created_at: at,
          actor: { kind: "user", id: config.owner.email },
          payload: {
            ...question,
            id: id === 11 ? ask11 : ask12,
            state: "answered",
            answer: { user: config.owner.email, at, text: "The owner answered" },
          },
        };
      }
      throw new Error(`Unexpected request ${path}`);
    });

    const first = await execute();
    expect(
      records.filter(({ type }) => type === "handled").map(({ event_id }) => event_id)
    ).toEqual([12]);
    expect(first.cursor).toBe(10);
    expect(indexReads).toEqual([10, 12]);
    expect(detailReads).toEqual(fault === "HTTP 503" ? [11, 12] : [12]);
    expect(records).toContainEqual(expect.objectContaining({ type: "event_wait", event_id: 11 }));
    expect(first.reports).toContainEqual(
      expect.objectContaining({
        type: "source_unreadable",
        message: expect.stringContaining("11"),
      })
    );
    expect(records).toContainEqual(expect.objectContaining({ type: "owner_answer", event_id: 12 }));

    repaired = true;
    expect((await execute()).cursor).toBe(12);
    expect(detailReads).toEqual(fault === "HTTP 503" ? [11, 12, 11] : [12, 11]);
    expect(
      records.filter(({ type }) => type === "handled").map(({ event_id }) => event_id)
    ).toEqual([12, 11]);
  });
}

type RunWithClock = <T>(execute: () => Promise<T>) => Promise<T>;
type ReplayDelay = (milliseconds: number) => Promise<void>;

async function withReplayClock(check: (run: RunWithClock, delay: ReplayDelay) => Promise<void>) {
  let now = 0;
  let timerId = 0;
  const timers = new Map<number, { at: number; fire(): void }>();
  const enqueue = (delay: number, fire: () => void) => {
    const id = ++timerId;
    timers.set(id, { at: now + delay, fire });
    return id;
  };
  const delay: ReplayDelay = (milliseconds) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    enqueue(milliseconds, resolve);
    return promise;
  };
  const clock = spyOn(performance, "now").mockImplementation(() => now);
  const schedule = spyOn(globalThis, "setTimeout").mockImplementation(
    new Proxy(setTimeout, {
      apply(_target, _receiver, [callback, delay = 0, ...args]) {
        return enqueue(delay, () => Reflect.apply(callback, undefined, args));
      },
    })
  );
  const cancel = spyOn(globalThis, "clearTimeout").mockImplementation((id) => {
    timers.delete(Number(id));
  });
  try {
    await check(async (execute) => {
      let finished = false;
      const running = execute().finally(() => {
        finished = true;
      });
      void running.catch(() => {});
      while (!finished) {
        await nextTurn();
        if (finished) break;
        const next = [...timers].sort(([, a], [, b]) => a.at - b.at)[0];
        if (!next) throw new Error("The wake is still running without a scheduled timer");
        const [id, timer] = next;
        now = timer.at;
        timers.delete(id);
        timer.fire();
      }
      return await running;
    }, delay);
  } finally {
    cancel.mockRestore();
    schedule.mockRestore();
    clock.mockRestore();
  }
}

function slowReplayFixture(lastId: number, delay: ReplayDelay, deadlineMs?: number) {
  const rows = Array.from({ length: lastId - 10 }, (_, index) => ({
    id: index + 11,
    type: "ask.answered",
    payload: question,
    project: "LIVE",
  }));
  const detailReads: number[] = [];
  let recovered = false;
  const { execute, records } = replayFixture(async (config, path) => {
    const url = new URL(path, origin);
    if (path === questionInbox) return inboxPage();
    if (url.pathname === "/api/v2/events") {
      return eventPage(url, rows, 2);
    }
    const row = rows.find(({ id }) => path === `/api/v2/events/${id}?assignee=me&kind=ask`);
    if (!row) throw new Error(`Unexpected request ${path}`);
    const { id } = row;
    detailReads.push(id);
    const fails = id !== lastId && !recovered;
    await delay(fails ? 60_000 : 40_000);
    if (fails) throw new Error("Dispatch owner read timed out");
    return {
      ...row,
      created_at: at,
      actor: { kind: "user", id: config.owner.email },
      payload: {
        ...question,
        id: id === lastId ? ask12 : ask11,
        state: "answered",
        answer: { user: config.owner.email, at, text: "The owner answered" },
      },
    };
  });
  records.push({ type: "cursor", kind: "proxy", id: "legacy", at, cursor: 10, verified: true });
  return {
    execute: () => execute(deadlineMs),
    records,
    detailReads,
    recover: () => {
      recovered = true;
    },
  };
}

test("slow Dispatch event replay records a closed answer beside a timed-out detail", async () => {
  await withReplayClock(async (run, delay) => {
    const { execute, records, detailReads, recover } = slowReplayFixture(12, delay);
    const first = await run(execute);
    expect(records.filter(({ type }) => type === "handled")).toMatchObject([
      { event_id: 12, state: "closed", item: `dispatch://LIVE-2/ask/${ask12}` },
    ]);
    expect(records).toContainEqual(expect.objectContaining({ type: "owner_answer", event_id: 12 }));
    expect(records).toContainEqual(expect.objectContaining({ type: "event_wait", event_id: 11 }));
    expect(first.cursor).toBe(10);
    expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
      cursor: 10,
      scan_after: 12,
      pending_events: [11],
    });
    expect(first.sources.questions).toMatchObject({ ok: true, count: 0 });
    expect(first.work).toEqual([]);
    expect(first.reports).toContainEqual(
      expect.objectContaining({
        type: "source_unreadable",
        message: expect.stringContaining("Dispatch event 11"),
      })
    );
    expect(detailReads).toEqual([11, 12]);
    recover();
    expect((await run(execute)).cursor).toBe(12);
    expect(records.findLast(({ type }) => type === "cursor")).not.toHaveProperty("pending_events");
    expect(detailReads).toEqual([11, 12, 11]);
    expect(
      records.filter(({ type }) => type === "handled").map(({ event_id }) => event_id)
    ).toEqual([12, 11]);
  });
});

test("slow Dispatch event replay reaches a closure beyond multiple pages of timeouts", async () => {
  const lastId = 29;
  await withReplayClock(async (run, delay) => {
    const { execute, records, detailReads } = slowReplayFixture(lastId, delay);
    const handled = () => records.filter(({ type }) => type === "handled");
    for (let wake = 0; wake < lastId - 10 && handled().length === 0; wake++) {
      const result = await run(execute);
      expect(result.cursor).toBe(10);
      expect(result.sources.questions).toMatchObject({ ok: true, count: 0 });
      expect(result.work).toEqual([]);
    }
    expect(handled()).toMatchObject([{ event_id: lastId, state: "closed" }]);
    expect(detailReads.filter((id) => id === lastId)).toHaveLength(1);
    expect(detailReads).toHaveLength(28);
    expect(new Set(detailReads).size).toBe(lastId - 10);
    expect(records.filter(({ type }) => type === "event_wait")).toHaveLength(lastId - 11);
    expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
      cursor: 10,
      scan_after: lastId,
      pending_events: Array.from({ length: lastId - 11 }, (_, index) => index + 11),
    });
  });
});

test("slow Dispatch event replay starts no later batch at the shared wake deadline", async () => {
  await withReplayClock(async (run, delay) => {
    const { execute, records, detailReads } = slowReplayFixture(15, delay, 60_000);
    expect(await run(execute)).toMatchObject({ cursor: 10, deadline_exceeded: true });
    expect(detailReads).toEqual([11, 12]);
    expect(records.filter(({ type }) => type === "event_wait" || type === "handled")).toEqual([]);
  });
});

for (const newerIsClosed of [true, false]) {
  const newerState = newerIsClosed ? "answered" : "open";
  test(`recovered older replay leaves the newer ${newerState} state of the same ask`, async () => {
    let repaired = false;
    const olderAt = "2026-12-29T09:59:00.000Z";
    const rows = [
      { id: 11, type: newerIsClosed ? "ask.opened" : "ask.answered" },
      { id: 12, type: newerIsClosed ? "ask.answered" : "ask.edited" },
    ].map((row) => ({ ...row, payload: question, project: "LIVE" }));
    const { execute, records } = replayFixture(async (config, path) => {
      const url = new URL(path, origin);
      if (path === questionInbox) return inboxPage();
      if (url.pathname === "/api/v2/events") {
        return eventPage(url, rows);
      }
      const row = rows.find(({ id }) => url.pathname === `/api/v2/events/${id}`);
      if (!row) throw new Error(`Unexpected request ${path}`);
      if (row.id === 11 && !repaired) throw new Error("HTTP 503 from older event");
      const editedAt = row.id === 11 ? olderAt : at;
      const closed = row.type === "ask.answered";
      return {
        ...row,
        created_at: editedAt,
        actor: { kind: "user", id: config.owner.email },
        payload: {
          ...question,
          created_at: "2026-12-29T09:58:00.000Z",
          edited_at: editedAt,
          state: closed ? "answered" : "open",
          ...(closed && { answer: { user: config.owner.email, at: editedAt, text: "Answer" } }),
        },
      };
    });
    const activeRevisions = newerIsClosed ? [] : [at];
    expect((await execute()).work.map(({ revision }) => revision)).toEqual(activeRevisions);
    repaired = true;
    const resumed = await execute();
    expect(resumed.cursor).toBe(12);
    expect(resumed.work.map(({ revision }) => revision)).toEqual(activeRevisions);
    expect(records).toContainEqual(
      expect.objectContaining({
        type: "handled",
        historical_event: true,
        event_id: 11,
      })
    );
  });
}

test("an unorderable ID rejects the whole event page", async () => {
  const read: DispatchRead = async () => ({
    items: [
      { id: null, type: "ask.answered", project: "LIVE", payload: question },
      { id: 12, type: "ask.answered", project: "LIVE", payload: question },
    ],
    next: null,
  });
  await expect(readDispatchEventIndex(fixtureConfig("off", "shadow"), 10, read)).rejects.toThrow(
    "event ID"
  );
});

test("bad event metadata only holds replay when event eligibility is undecidable", async () => {
  const details: number[] = [];
  const { execute, records } = replayFixture(
    async (config, path) => {
      const url = new URL(path, origin);
      if (path === questionInbox) return inboxPage();
      if (url.pathname === "/api/v2/events") {
        return eventPage(
          url,
          [
            { id: 11, type: null, project: "LIVE", payload: { kind: "approval" } },
            { id: 12, type: "ask.answered", project: "OFF", payload: { kind: 2 } },
            { id: 13, type: "ask.answered", project: "LIVE", payload: { kind: 2 } },
            { id: 14, type: "ask.answered", project: "LIVE", payload: question },
          ],
          2
        );
      }
      const id = Number(url.pathname.split("/").at(-1));
      details.push(id);
      if (id !== 14) throw new Error("The fixture read an ineligible event");
      return {
        id,
        project: "LIVE",
        type: "ask.answered",
        created_at: at,
        actor: { kind: "user", id: config.owner.email },
        payload: {
          ...question,
          state: "answered",
          answer: { user: config.owner.email, at, text: "The owner answered" },
        },
      };
    },
    (project) => (project === "OFF" ? "off" : "shadow")
  );
  expect((await execute()).cursor).toBe(12);
  expect(details).toEqual([14]);
  expect(
    records.filter(({ type }) => type === "event_wait").map(({ event_id }) => event_id)
  ).toEqual([13]);
  expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
    cursor: 12,
    scan_after: 14,
    pending_events: [13],
  });
  expect(records).toContainEqual(expect.objectContaining({ type: "handled", event_id: 14 }));
});

test("an ask with an omitted payload kind stays pending after an ordinary event", async () => {
  const details: string[] = [];
  const { execute, records } = replayFixture(async (_config, path) => {
    const url = new URL(path, origin);
    if (path === questionInbox) return inboxPage();
    if (url.pathname === "/api/v2/events") {
      return eventPage(url, [
        { id: 11, type: "issue.created", project: "LIVE", payload: { key: "LIVE-3" } },
        { id: 12, type: "ask.answered", project: "LIVE", payload: {} },
      ]);
    }
    details.push(path);
    throw new Error(`Unexpected request ${path}`);
  });

  const result = await execute();
  expect(
    records.filter(({ type }) => type === "event_wait").map(({ event_id }) => event_id)
  ).toEqual([12]);
  expect(result.cursor).toBe(11);
  expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
    cursor: 11,
    scan_after: 12,
    pending_events: [12],
  });
  expect(details).toEqual([]);
});
