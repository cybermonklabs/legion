import { expect, test } from "bun:test";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import {
  configuredShadowDispatchFallback,
  type ShadowDispatchFallback,
  shadowDispatchFallback,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/shadow-compat.ts";
import {
  createDispatchKindSources,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const origin = "https://dispatch.example.org";
const email = "owner@example.org";
const config = {
  owner: { email, github: "owner" },
  kinds: {
    approvals: "shadow",
    questions: "shadow",
    code_owner_reviews: "off",
    deployments: "off",
  },
  projects: {},
} as ProxyConfig;
const id = "3fb428e2-f3d7-481d-a0b3-112793c84b83";
const at = "2026-12-29T10:00:00Z";
const inbox = "/api/v2/asks?state=open&waiting_on=me&limit=200";
const page = "/api/v2/events?after=40&limit=1000";
const ask = { id, kind: "question", issue_key: "LIVE-1", created_at: at, edited_at: null };
const liveAsk = { ...ask, state: "open", waiting_on: "human", waiting_on_person: email };
const opened = { id: 41, type: "ask.opened", project: "LIVE", created_at: at, payload: liveAsk };

function inboxPage(items: readonly unknown[]) {
  return { items, total: items.length, limit: 200, offset: 0 };
}

function eventPage(items: readonly unknown[]) {
  return { items, next: null };
}

function legacy(receipts: unknown[] = [], baseUrl = origin) {
  return shadowDispatchFallback(
    origin,
    baseUrl,
    () => undefined,
    async (receipt) => {
      receipts.push(receipt);
    }
  );
}

test("the shadow event read keeps only the owner's human turns beside the scoped Inbox", async () => {
  const receipts: unknown[] = [];
  const calls: string[] = [];
  const fallback = legacy(receipts);
  const read = async (_config: ProxyConfig, route: string) => {
    calls.push(route);
    if (route === inbox) return inboxPage([{ ...liveAsk, last_reply: null }]);
    if (route === page) {
      return eventPage([
        opened,
        { ...opened, id: 42, payload: { ...liveAsk, waiting_on: "agent" } },
        { ...opened, id: 43, payload: { ...liveAsk, waiting_on_person: "someone@example.org" } },
      ]);
    }
    throw new Error(`Unexpected route ${route}`);
  };
  const [, questions] = createDispatchKindSources(read);
  const scope = { config, dispatchFallback: fallback };
  expect(await questions.readWaiting(scope)).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: `dispatch://LIVE-1/ask/${id}` }],
  });
  const [opening, agentTurn, otherOwner] = await readDispatchEventIndex(config, 40, read, fallback);
  if (!opening || !agentTurn || !otherOwner) throw new Error("Missing events");
  expect(await questions.fromEvents?.(opening, scope)).toMatchObject({ id: 41, state: "waiting" });
  expect(await questions.fromEvents?.(agentTurn, scope)).toBeNull();
  expect(await questions.fromEvents?.(otherOwner, scope)).toBeNull();
  expect(calls).toEqual([inbox, page]);
  expect(receipts).toMatchObject([
    { origin, route: page, filters: ["owner", "human turn", "kind", "project"] },
  ]);
});

test("the final Inbox skips excluded projects without issuing a shadow receipt", async () => {
  const receipts: unknown[] = [];
  const fallback = legacy(receipts);
  let requests = 0;
  const [, questions] = createDispatchKindSources(async (_, route) => {
    expect(route).toBe(inbox);
    requests++;
    return inboxPage([
      { ...liveAsk, last_reply: null },
      {
        ...liveAsk,
        id: "3fb428e2-f3d7-481d-a0b3-112793c84b84",
        issue_key: "OFF-1",
        last_reply: null,
      },
    ]);
  });
  const scope = { config, excludeProjects: ["OFF"], dispatchFallback: fallback };
  expect(await questions.readWaiting(scope)).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: `dispatch://LIVE-1/ask/${id}` }],
  });
  expect(requests).toBe(1);
  expect(receipts).toEqual([]);
});

test("the default event read uses scoped detail even with an admitted shadow origin", async () => {
  const fallback = legacy();
  const routes: string[] = [];
  const read = async (_config: ProxyConfig, route: string) => {
    routes.push(route);
    if (route === inbox) {
      return inboxPage([{ ...ask, project: "LIVE", revision: 1, last_reply: null }]);
    }
    if (route === page) return eventPage([opened]);
    if (route === "/api/v2/events/41?assignee=me&kind=ask") return opened;
    throw new Error(`Unexpected route ${route}`);
  };
  const [, questions] = createDispatchKindSources(read);
  const scope = { config, dispatchFallback: fallback };
  expect(await questions.readWaiting(scope)).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: `dispatch://LIVE-1/ask/${id}` }],
  });
  const [opening] = await readDispatchEventIndex(config, 40, read);
  if (!opening) throw new Error("Missing event");
  expect(await questions.fromEvents?.(opening, scope)).toMatchObject({ id: 41, state: "waiting" });
  expect(routes).toEqual([inbox, page, "/api/v2/events/41?assignee=me&kind=ask"]);
});

test("the configured shadow event guard refuses inherited decide", async () => {
  const inherited = {
    ...config,
    changed_at: at,
    kinds: { approvals: "off", questions: "decide", code_owner_reviews: "off", deployments: "off" },
    projects: {},
    shadow_minimum_answers: { questions: 20 },
    credentials: { dispatch: { read: "READER", write: "WRITER" } },
    graph: { mode: "off" },
  } as ProxyConfig;
  const record = (type: string, fields: Record<string, unknown>) =>
    newEntry({ actor: email, session: "fixture", kind: "questions", type, at, ...fields });
  const round = record("round", {
    measurement: "shadow",
    state: "met",
    owner_answers: 20,
    report: "dispatch://LIVE/artifact/round-md@v1",
    at: "2026-06-01T00:00:00Z",
  });
  const start = record("start", { kind: "proxy" });
  const reportedAt = "2026-06-02T00:00:00Z";
  const records = [
    record("round", { measurement: "historical", state: "met", at: "2026-05-31T00:00:00Z" }),
    round,
    record("shadow_report", {
      round_id: round.id,
      report: round.report,
      at: reportedAt,
      answered_at: reportedAt,
    }),
    start,
    record("grant_status", {
      kind: "proxy",
      start_id: start.id,
      config_at: at,
      write_holds: {},
      write_grants: { WRITER: "grant" },
      write_grant_expiries: { WRITER: null },
    }),
  ];
  expect(effectiveMode(inherited, records, "questions")).toBe("decide");
  expect(effectiveMode(inherited, records, "questions", "LIVE")).toBe("decide");

  const keys = ["OWNER_PROXY_SHADOW_DISPATCH_ORIGIN", "DISPATCH_URL"] as const;
  const restore = captureEnvironment(keys);
  let fallback: ShadowDispatchFallback | undefined;
  try {
    for (const key of keys) process.env[key] = origin;
    fallback = configuredShadowDispatchFallback(
      inherited,
      () => records,
      async (receipt) => record(receipt.type, receipt)
    );
  } finally {
    restore();
  }
  const reads: string[] = [];
  const read: DispatchRead = async (_config, route) => {
    reads.push(route);
    return inboxPage([]);
  };
  const [, questions] = createDispatchKindSources(read);
  const waiting = await questions.readWaiting({ config: inherited, dispatchFallback: fallback });
  const events = await readDispatchEventIndex(inherited, 40, read, fallback).catch(String);
  expect(reads).toEqual([inbox]);
  const required = "/api/v2/events/{id} before questions can decide";
  expect(waiting).toMatchObject({ ok: true, count: 0, emptyConfirmed: true });
  expect(events).toContain(required);
});

test("the shadow event guard requires the declared origin", () => {
  expect(() => legacy([], "https://elsewhere.example.org")).toThrow("origin");
});

test.each(["missing cut", "different ask", "unknown turn"] as const)(
  "shadow replay retries the closure after an unverifiable historical read (%s)",
  async (fault) => {
    const receipts: unknown[] = [];
    const fallback = legacy(receipts, `${origin}/dispatch/`);
    const closedAt = "2026-12-29T10:00:01.226276Z";
    const cut = "2026-12-29T10:00:01.226275Z";
    const proof = `/api/v1/asks/${id}?as_of=2026-12-29T10%3A00%3A01.226275Z`;
    const answer = { at: closedAt, user: email, text: "The second check" };
    const closed = {
      ...opened,
      id: 42,
      type: "ask.answered",
      created_at: closedAt,
      actor: { kind: "user", id: email },
      payload: { ...ask, state: "answered", answer },
    };
    const afterClosure = { id: 43, type: "issue.updated" };
    const pageAfterOpening = "/api/v2/events?after=41&limit=1000";
    let repair = false;
    const read = async (_config: ProxyConfig, route: string, asOf?: string) => {
      if (route === page) return eventPage([opened, closed, afterClosure]);
      if (route === pageAfterOpening) return eventPage([closed, afterClosure]);
      if (route === proof && asOf === cut) {
        if (repair) return { ask: liveAsk };
        if (fault === "different ask")
          return { ask: { ...liveAsk, id: "6b3f61d6-2c84-42be-9ca9-be9c8deda1c5" } };
        if (fault === "unknown turn") return { ask: { ...liveAsk, waiting_on: null } };
        return undefined;
      }
      throw new Error(`Unexpected route ${route}`);
    };
    const [, questions] = createDispatchKindSources(read);
    const scope = { config, dispatchFallback: fallback };
    const records: WakeEntry[] = [
      { type: "start", kind: "proxy", id: "start", at, event_cursor: 40 },
    ];
    const empty = async () => ({ ok: true as const, count: 0, items: [] });
    const now = new Date("2026-12-29T10:01:00Z");
    const runtime: WakeRuntime = {
      now,
      records,
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: empty,
          full: empty,
          fromEvent: (event) => questions.fromEvents?.(event, scope) ?? Promise.resolve(null),
        },
      ],
      dispatch: {
        head: async () => 43,
        events: (cursor) => readDispatchEventIndex(config, cursor, read, fallback),
      },
      append: async (fields) => {
        const entry = { ...fields, at: now.toISOString(), id: String(records.length) };
        records.push(entry);
        return entry;
      },
      report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
      alwaysAsk: [],
    };

    const first = await runWake(runtime);
    expect(receipts.at(-1)).toMatchObject({ state: "unknown", origin, event_id: 42 });
    expect(first.cursor).toBe(41);
    expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
      cursor: 41,
      verified: true,
    });
    expect(records.filter(({ event_id }) => event_id === 42)).toMatchObject([
      { type: "event_wait" },
    ]);
    expect(first.reports).toContainEqual(
      expect.objectContaining({ type: "source_unreadable", message: expect.stringContaining("42") })
    );

    repair = true;
    expect((await runWake(runtime)).cursor).toBe(43);
    expect(records.filter(({ event_id }) => event_id === 42).map(({ type }) => type)).toEqual([
      "event_wait",
      "owner_answer",
      "handled",
    ]);
    expect(
      records.find((entry) => entry.type === "handled" && entry.event_id === 42)
    ).toMatchObject({
      state: "closed",
      closure_read: {
        event_url: `${origin}/dispatch${pageAfterOpening}`,
        event_id: 42,
        pre_close_url: `${origin}/dispatch${proof}`,
      },
    });
    expect(JSON.stringify(receipts)).not.toContain(answer.text);
  }
);

test("a scoped detail miss stays empty when the v2 event list has a payload", async () => {
  const calls: string[] = [];
  const read: DispatchRead = async (_conf, route) => {
    calls.push(route);
    if (route === page) return eventPage([opened]);
    return undefined;
  };
  const [, questions] = createDispatchKindSources(read);
  const [opening] = await readDispatchEventIndex(config, 40, read);
  if (!opening) throw new Error("Missing event");
  expect(await questions.fromEvents?.(opening, { config })).toBeNull();
  expect(calls).toEqual([page, "/api/v2/events/41?assignee=me&kind=ask"]);
});
