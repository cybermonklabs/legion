import { expect, test } from "bun:test";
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
  test(`admitting the legacy origin cannot read out of scope with ${name}`, async () => {
    const calls: string[] = [];
    const fallback = shadowDispatchFallback(
      origin,
      origin,
      () => undefined,
      async () => {}
    );
    const read: DispatchRead = async (_config, path) => {
      const url = new URL(path, origin);
      calls.push(url.pathname);
      if (url.pathname === "/api/v1/inbox") {
        return [
          {
            ...question,
            state: "open",
            waiting_on: "human",
            waiting_on_person: config.owner.email,
          },
          {
            ...question,
            id: ask11,
            kind: "approval",
            artifact_id: artifact,
            approval: { artifact_id: artifact, version: 1 },
            state: "open",
            waiting_on: "human",
            waiting_on_person: config.owner.email,
          },
          {
            ...question,
            project: "OFF",
            issue_key: "OFF-1",
            state: "open",
            waiting_on: "human",
            waiting_on_person: config.owner.email,
          },
        ];
      }
      if (url.pathname === "/api/v1/events/log")
        return [{ id: 11, type: "ask.opened", project: "OFF", payload: question }];
      throw new Error(`Legacy Dispatch does not advertise scoped reads at ${url.pathname}`);
    };
    const source = createDispatchKindSources(read)[live === "approvals" ? 0 : 1];
    const scope = {
      ...sourceScopeForMode(config, (project) => effectiveMode(config, [], live, project)),
      dispatchFallback: fallback,
    };
    const waiting = await source.readWaiting(scope);
    const full = await source.readFull(scope);
    const events = await readDispatchEventIndex(config, 10, read, fallback).catch(String);
    expect(
      calls.filter((path) => path === "/api/v1/inbox" || path === "/api/v1/events/log")
    ).toEqual([]);
    const error = expect.stringContaining("requires scoped reads");
    expect(waiting).toMatchObject({ ok: false, error });
    expect(full).toMatchObject({ ok: false, error });
    expect(events).toContain("requires scoped reads");
  });
}

function replayFixture(read: DispatchRead) {
  const config = fixtureConfig("off", "shadow");
  const [, questions] = createDispatchKindSources(read);
  const scope = { config };
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at, event_cursor: 10 },
    { type: "wake", kind: "proxy", id: "previous", at, full: true },
  ];
  const execute = () => {
    const runtime: WakeRuntime = {
      now: new Date(at),
      records: [...records],
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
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

test("a malformed Inbox row is reported with its valid sibling still queued", async () => {
  const { execute } = replayFixture(async (_config, path) => {
    if (path.startsWith("/api/v1/events/log?view=ids&")) return [];
    if (
      path === "/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&view=keys&confirm_empty=true"
    ) {
      return [{ ...question, id: ask11, created_at: null }, question];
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
      if (url.pathname === "/api/v1/inbox") return { status: "none_waiting" };
      if (url.pathname === "/api/v1/events/log") {
        expect(url.searchParams.get("view")).toBe("ids");
        const after = Number(url.searchParams.get("after"));
        indexReads.push(after);
        const type = "ask.answered";
        return [
          {
            id: 11,
            project: "LIVE",
            kind: "question",
            type: fault === "malformed index row" && !repaired ? null : type,
          },
          { id: 12, project: "LIVE", kind: "question", type },
        ].filter(({ id }) => id > after);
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

for (const newerIsClosed of [true, false]) {
  const newerState = newerIsClosed ? "answered" : "open";
  test(`recovered older replay leaves the newer ${newerState} state of the same ask`, async () => {
    let repaired = false;
    const olderAt = "2026-12-29T09:59:00.000Z";
    const rows = [
      { id: 11, type: newerIsClosed ? "ask.opened" : "ask.answered" },
      { id: 12, type: newerIsClosed ? "ask.answered" : "ask.edited" },
    ].map((row) => ({ ...row, kind: "question", project: "LIVE" }));
    const { execute, records } = replayFixture(async (config, path) => {
      const url = new URL(path, origin);
      if (url.pathname === "/api/v1/inbox") return { status: "none_waiting" };
      if (url.pathname === "/api/v1/events/log") {
        return rows.filter(({ id }) => id > Number(url.searchParams.get("after")));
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
  const read: DispatchRead = async () => [
    { id: null, type: "ask.answered", project: "LIVE", kind: "question" },
    { id: 12, type: "ask.answered", project: "LIVE", kind: "question" },
  ];
  await expect(readDispatchEventIndex(fixtureConfig("off", "shadow"), 10, read)).rejects.toThrow(
    "event ID"
  );
});
