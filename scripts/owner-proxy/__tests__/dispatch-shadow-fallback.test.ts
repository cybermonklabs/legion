import { expect, test } from "bun:test";
import { shadowDispatchFallback } from "../../../skills/owner-proxy/scripts/kinds/dispatch/shadow-compat.ts";
import {
  createDispatchKindSources,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const origin = "https://dispatch.example.org";
const email = "owner@example.org";
const config = { owner: { email, github: "owner" } } as ProxyConfig;
const id = "3fb428e2-f3d7-481d-a0b3-112793c84b83";
const at = "2026-12-29T10:00:00Z";
const liveAsk = {
  id,
  kind: "question",
  issue_key: "LIVE-1",
  state: "open",
  waiting_on: "human",
  waiting_on_person: email,
  created_at: at,
  edited_at: null,
  question: "Which check?",
};

test("the declared legacy origin records widened reads and only queues the owner's live human turns", async () => {
  const receipts: unknown[] = [];
  const calls: string[] = [];
  const fallback = shadowDispatchFallback(
    origin,
    origin,
    () => undefined,
    async (receipt) => {
      receipts.push(receipt);
    }
  );
  const read = async (_config: ProxyConfig, route: string) => {
    calls.push(route);
    if (route === "/api/v1/inbox?assignee=me")
      return [
        liveAsk,
        { ...liveAsk, waiting_on: "agent", issue_key: "LIVE-2" },
        { ...liveAsk, waiting_on_person: "someone@example.org", issue_key: "LIVE-3" },
        { ...liveAsk, kind: "approval", issue_key: "LIVE-4" },
        { ...liveAsk, issue_key: "OFF-1" },
      ];
    if (route === "/api/v1/events/log?after=40&limit=1000")
      return [
        { id: 41, type: "ask.opened", project: "LIVE", created_at: at, payload: liveAsk },
        {
          id: 42,
          type: "ask.opened",
          project: "OFF",
          created_at: at,
          payload: { ...liveAsk, issue_key: "OFF-1" },
        },
      ];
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
  if (!opening || !excluded) throw new Error("The opening and excluded events must be read");
  expect(await questions.fromEvents?.(opening, scope)).toMatchObject({
    id: 41,
    state: "waiting",
  });
  expect(await questions.fromEvents?.(excluded, scope)).toBeNull();
  expect(calls).toEqual(["/api/v1/inbox?assignee=me", "/api/v1/events/log?after=40&limit=1000"]);
  expect(receipts).toEqual([
    expect.objectContaining({
      origin,
      route: calls[0],
      filters: expect.arrayContaining([
        "owner",
        "human turn",
        "kind:question",
        "exclude projects:OFF",
      ]),
    }),
    expect.objectContaining({
      origin,
      route: calls[1],
      filters: expect.arrayContaining(["owner", "human turn", "kind", "project"]),
    }),
  ]);
});

test("the same declared route makes zero reads when a live project is in decide", async () => {
  const fallback = shadowDispatchFallback(
    origin,
    origin,
    () => "questions in LIVE",
    async () => {
      throw new Error("The refused read did not run");
    }
  );
  let reads = 0;
  const read = async () => {
    reads++;
    return [liveAsk];
  };
  const [, questions] = createDispatchKindSources(read);
  expect(await questions.readWaiting({ config, dispatchFallback: fallback })).toMatchObject({
    ok: false,
    error: expect.stringContaining(origin),
  });
  await expect(readDispatchEventIndex(config, 40, read, fallback)).rejects.toThrow(
    "/api/v2/events/{id}"
  );
  expect(reads).toBe(0);
});

test("the declared legacy origin must be the actual Dispatch origin", () => {
  expect(() =>
    shadowDispatchFallback(
      origin,
      "https://elsewhere.example.org",
      () => undefined,
      async () => {}
    )
  ).toThrow("origin");
});

test("v1 replay handles a verified closure and records an unknown historical recipient", async () => {
  const receipts: unknown[] = [];
  const fallback = shadowDispatchFallback(
    origin,
    origin,
    () => undefined,
    async (receipt) => {
      receipts.push(receipt);
    }
  );
  const closed = {
    ...liveAsk,
    state: "answered",
    waiting_on: undefined,
    waiting_on_person: undefined,
    answer: { at, user: email, text: "The second check" },
  };
  const unknown = { ...closed, id: "6b3f61d6-2c84-42be-9ca9-be9c8deda1c5" };
  const event = {
    type: "ask.answered",
    project: "LIVE",
    created_at: at,
    actor: { kind: "user", id: email },
  };
  const read = async (_config: ProxyConfig, route: string, asOf?: string) => {
    if (route === "/api/v1/events/log?after=43&limit=1000") {
      return [
        { ...event, id: 44, payload: closed },
        { ...event, id: 45, payload: unknown },
      ];
    }
    expect(asOf).toBe(at);
    if (route.startsWith(`/api/v1/asks/${id}?as_of=`)) {
      return { ask: { ...closed, waiting_on_person: email, waiting_on: "human" } };
    }
    if (route.startsWith(`/api/v1/asks/${unknown.id}?as_of=`)) return { ask: unknown };
    throw new Error(`Unexpected route ${route}`);
  };
  const [, questions] = createDispatchKindSources(read);
  const [first, second] = await readDispatchEventIndex(config, 43, read, fallback);
  if (!first || !second) throw new Error("Both historical events must be read");
  const scope = { config, dispatchFallback: fallback };
  expect(await questions.fromEvents?.(first, scope)).toMatchObject({
    id: 44,
    state: "closed",
    ownerAnswer: closed.answer,
    answer: { receipt: "/api/v1/events/log?after=43&limit=1", outcome: "answered" },
  });
  expect(await questions.fromEvents?.(second, scope)).toBeNull();
  expect(receipts).toHaveLength(4);
  expect(receipts.at(-1)).toMatchObject({ state: "unknown", origin, event_id: 45 });
  expect(JSON.stringify(receipts)).not.toContain(closed.answer.text);
});

test("a scoped miss never opens the v1 history, and a v1 payload cannot pass as scoped metadata", async () => {
  const calls: string[] = [];
  const [, questions] = createDispatchKindSources(async (_conf, route) => {
    calls.push(route);
    return undefined;
  });
  expect(
    await questions.fromEvents?.(
      { id: 42, type: "ask.opened", project: "LIVE", kind: "question" },
      { config }
    )
  ).toBeNull();
  expect(calls).toEqual(["/api/v2/events/42?assignee=me&kind=ask"]);
  await expect(
    readDispatchEventIndex(config, 41, async () => [
      { id: 42, type: "ask.opened", project: "LIVE", payload: liveAsk },
    ])
  ).rejects.toThrow("full events");
});
