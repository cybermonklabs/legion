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
import { effectiveMode, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const origin = "https://dispatch.example.org";
const email = "owner@example.org";
const config = { owner: { email, github: "owner" } } as ProxyConfig;
const id = "3fb428e2-f3d7-481d-a0b3-112793c84b83";
const at = "2026-12-29T10:00:00Z";
const inbox = "/api/v1/inbox?assignee=me";
const page = "/api/v1/events/log?after=40&limit=1000";
const ask = { id, kind: "question", issue_key: "LIVE-1", created_at: at, edited_at: null };
const liveAsk = { ...ask, state: "open", waiting_on: "human", waiting_on_person: email };
const opened = { id: 41, type: "ask.opened", project: "LIVE", created_at: at, payload: liveAsk };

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

test("legacy reads queue only owner human turns in scope", async () => {
  const receipts: unknown[] = [];
  const calls: string[] = [];
  const fallback = legacy(receipts);
  const read = async (_config: ProxyConfig, route: string) => {
    calls.push(route);
    if (route === inbox)
      return [
        liveAsk,
        { ...liveAsk, waiting_on: "agent", issue_key: "LIVE-2" },
        { ...liveAsk, waiting_on_person: "someone@example.org", issue_key: "LIVE-3" },
        { ...liveAsk, kind: "approval", issue_key: "LIVE-4" },
        { ...liveAsk, issue_key: "OFF-1" },
      ];
    if (route === page) return [opened, { ...opened, id: 42, project: "OFF" }];
    throw new Error(`Unexpected route ${route}`);
  };
  const [, questions] = createDispatchKindSources(read);
  const scope = { config, excludeProjects: ["OFF"], dispatchFallback: fallback };
  expect(await questions.readWaiting(scope)).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: `dispatch://LIVE-1/ask/${id}` }],
  });
  const [opening, excluded] = await readDispatchEventIndex(config, 40, read, fallback);
  if (!opening || !excluded) throw new Error("Missing events");
  expect(await questions.fromEvents?.(opening, scope)).toMatchObject({ id: 41, state: "waiting" });
  expect(await questions.fromEvents?.(excluded, scope)).toBeNull();
  expect(calls).toEqual([inbox, page]);
  expect(receipts).toMatchObject([
    {
      origin,
      route: inbox,
      filters: ["owner", "human turn", "kind:question", "exclude projects:OFF"],
    },
    { origin, route: page, filters: ["owner", "human turn", "kind", "project"] },
  ]);
});

test("configured v1 guard refuses inherited decide", async () => {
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
  let reads = 0;
  const read = async () => {
    reads++;
    return [];
  };
  const [, questions] = createDispatchKindSources(read);
  const waiting = await questions.readWaiting({ config: inherited, dispatchFallback: fallback });
  const events = await readDispatchEventIndex(inherited, 40, read, fallback).catch(String);
  expect(reads).toBe(0);
  const required = "/api/v2/events/{id} before questions can decide";
  expect(waiting).toMatchObject({ ok: false, error: expect.stringContaining(required) });
  expect(events).toContain(required);
});

test("v1 requires the declared origin", () => {
  expect(() => legacy([], "https://elsewhere.example.org")).toThrow("origin");
});

test("v1 replay recovers a native closure from the preceding microsecond", async () => {
  const receipts: unknown[] = [];
  const fallback = legacy(receipts, `${origin}/dispatch/`);
  const closedAt = "2026-12-29T10:00:01.226276Z";
  const cut = "2026-12-29T10:00:01.226275Z";
  const proof = `/api/v1/asks/${id}?as_of=2026-12-29T10%3A00%3A01.226275Z`;
  const answer = { at: closedAt, user: email, text: "The second check" };
  const closed = {
    ...opened,
    id: 44,
    type: "ask.answered",
    created_at: closedAt,
    actor: { kind: "user", id: email },
    payload: { ...ask, state: "answered", answer },
  };
  const otherId = "6b3f61d6-2c84-42be-9ca9-be9c8deda1c5";
  const unproven = { ...closed, id: 45, payload: { ...closed.payload, id: otherId } };
  const read = async (_config: ProxyConfig, route: string, asOf?: string) => {
    if (route === page) return [opened, closed, unproven];
    if (asOf === cut && (route === proof || route === proof.replace(id, otherId)))
      return { ask: liveAsk };
  };
  const [, questions] = createDispatchKindSources(read);
  const [opening, first, second] = await readDispatchEventIndex(config, 40, read, fallback);
  if (!opening || !first || !second) throw new Error("Missing events");
  const scope = { config, dispatchFallback: fallback };
  expect(await questions.fromEvents?.(opening, scope)).toMatchObject({ id: 41, state: "waiting" });
  expect(await questions.fromEvents?.(first, scope)).toMatchObject({
    id: 44,
    state: "closed",
    ownerAnswer: answer,
    answer: { receipt: `${origin}/dispatch${page}`, outcome: "answered" },
    closureRead: {
      event_url: `${origin}/dispatch${page}`,
      event_id: 44,
      pre_close_url: `${origin}/dispatch${proof}`,
    },
  });
  expect(await questions.fromEvents?.(second, scope)).toBeNull();
  expect(receipts).toHaveLength(4);
  expect(receipts.at(-1)).toMatchObject({ state: "unknown", origin, event_id: 45 });
  expect(JSON.stringify(receipts)).not.toContain(answer.text);
});

test("scoped misses and payloads never select v1", async () => {
  const calls: string[] = [];
  const [, questions] = createDispatchKindSources(async (_conf, route) => {
    calls.push(route);
    return undefined;
  });
  expect(await questions.fromEvents?.({ ...opened, kind: "question" }, { config })).toBeNull();
  expect(calls).toEqual(["/api/v2/events/41?assignee=me&kind=ask"]);
  const widened = readDispatchEventIndex(config, 40, async () => [opened]);
  await expect(widened).rejects.toThrow("full events");
});
