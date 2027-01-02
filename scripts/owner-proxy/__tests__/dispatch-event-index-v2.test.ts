import { expect, test } from "bun:test";
import { readDispatchEventIndex } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  decodeEventPage,
  eventListPath,
  readEventPage,
  walkDispatchEvents,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-events.ts";

const config = { owner: { email: "ada@example.org", github: "ada" } } as ProxyConfig;
const at = "2026-12-29T10:00:00Z";
const actor = { kind: "user", id: "ada@example.org", proven: true };
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const artifactId = "843b4aec-2804-42a5-9459-c60603000002";

function event(id: number, type: string, project: string, payload: unknown) {
  return {
    id,
    issue_key: project ? `${project}-3` : null,
    artifact_id: null,
    project,
    seq: 7,
    type,
    actor,
    notify: false,
    created_at: at,
    payload,
  };
}

function page(items: readonly unknown[]) {
  return { items, next: null };
}

const question = {
  id: askId,
  kind: "question",
  issue_key: "LIVE-3",
  artifact_id: null,
  block_id: null,
  anchor: null,
  author: actor,
  state: "open",
  question: "Can May's report go out?",
  options: [],
  answer: null,
  multiple: false,
  urgency: "med",
  opened_event_id: 44,
  created_at: at,
  edited_at: null,
  revision: 1,
};

test("the event index reads one v2 page and keeps the scope of ask lifecycle events", async () => {
  const paths: string[] = [];
  const rows = await readDispatchEventIndex(config, 40, async (_, path) => {
    paths.push(path);
    expect(path).toBe("/api/v2/events?after=40&limit=1000");
    return page([
      event(42, "issue.created", "LIVE", { key: "LIVE-3", title: "May's report" }),
      event(44, "ask.opened", "LIVE", question),
      event(45, "ask.follower_added", "LIVE", { ask_id: askId, by: actor, session_id: askId }),
      event(48, "ask.edited", "OFF", {
        ...question,
        id: "843b4aec-2804-42a5-9459-c60603000003",
        kind: "approval",
        issue_key: "OFF-3",
        opened_event_id: 39,
        edited_at: at,
        revision: 2,
        approval: { artifact_id: artifactId, name: "spec.md", version: 4, requested_version: 4 },
      }),
    ]);
  });
  expect(paths).toEqual(["/api/v2/events?after=40&limit=1000"]);
  expect(rows).toEqual([
    { id: 42, type: "issue.created" },
    { id: 44, type: "ask.opened", project: "LIVE", kind: "question" },
    { id: 45, type: "ask.follower_added" },
    { id: 48, type: "ask.edited", project: "OFF", kind: "approval" },
  ]);
});

test("an empty event page returns no rows at the supplied cursor", async () => {
  const rows = await readDispatchEventIndex(config, 48, async (_, path) => {
    expect(path).toBe("/api/v2/events?after=48&limit=1000");
    return page([]);
  });
  expect(rows).toEqual([]);
});

test("a failed v2 event read surfaces the failure after one request", async () => {
  const paths: string[] = [];
  await expect(
    readDispatchEventIndex(config, 40, async (_, path) => {
      paths.push(path);
      throw new Error("Dispatch returned HTTP 503");
    })
  ).rejects.toThrow("HTTP 503");
  expect(paths).toEqual(["/api/v2/events?after=40&limit=1000"]);
});

test("malformed rows with known IDs stay in the index so replay can record failures", async () => {
  const rows = await readDispatchEventIndex(config, 40, async () =>
    page([
      { ...event(41, "ask.opened", "LIVE", { kind: "approval" }), type: null },
      event(42, "ask.opened", "LIVE", null),
      { ...event(43, "ask.opened", "LIVE", question), project: null },
      event(44, "ask.opened", "", question),
    ])
  );
  expect(rows).toEqual([
    {
      id: 41,
      type: "",
      kind: "approval",
      project: "LIVE",
      decodeError: "Dispatch event 41 has no valid type",
    },
    {
      id: 42,
      type: "ask.opened",
      project: "LIVE",
      decodeError: "Dispatch event 42 has invalid scope metadata",
    },
    {
      id: 43,
      type: "ask.opened",
      kind: "question",
      decodeError: "Dispatch event 43 has invalid scope metadata",
    },
    { id: 44, type: "ask.opened", kind: "question" },
  ]);
});

test("the event index rejects a projected v1 array", async () => {
  await expect(
    readDispatchEventIndex(config, 40, async () => [{ id: 41, type: "issue.created" }])
  ).rejects.toThrow("page");
});

test("the event index rejects a cursorless v2 page", async () => {
  await expect(
    readDispatchEventIndex(config, 40, async () => ({
      items: [],
      total: null,
      limit: 1000,
      offset: 0,
    }))
  ).rejects.toThrow("continuation");
});

test("the event index follows continuations across empty and short pages", async () => {
  const first = "/api/v2/events?after=40&limit=1000";
  const second = "/api/v2/events?after=42&limit=1000";
  const third = "/api/v2/events?after=44&limit=1000";
  const pages = new Map([
    [first, { items: [], next: second }],
    [second, { items: [event(44, "ask.opened", "LIVE", question)], next: third }],
    [third, { items: [event(47, "issue.updated", "LIVE", {})], next: null }],
  ]);
  const paths: string[] = [];
  const items = await readDispatchEventIndex(config, 40, async (_, path) => {
    paths.push(path);
    return pages.get(path);
  });
  expect(paths).toEqual([first, second, third]);
  expect(items).toEqual([
    { id: 44, type: "ask.opened", kind: "question", project: "LIVE" },
    { id: 47, type: "issue.updated" },
  ]);
});

test("the event index resumes after the last returned ID when a page crosses the batch bound", async () => {
  const first = "/api/v2/events?after=40&limit=1000";
  const second = "/api/v2/events?after=1039&limit=1000";
  const third = "/api/v2/events?after=1040&limit=1000";
  const firstItems = Array.from({ length: 999 }, (_, i) =>
    event(41 + i, "issue.updated", "LIVE", {})
  );
  const overflow = event(1041, "issue.updated", "LIVE", {});
  const pages = new Map([
    [first, { items: firstItems, next: second }],
    [second, { items: [event(1040, "issue.updated", "LIVE", {}), overflow], next: null }],
    [third, { items: [overflow], next: null }],
  ]);
  const paths: string[] = [];
  const read = async (_: ProxyConfig, path: string) => {
    paths.push(path);
    return pages.get(path);
  };
  const items = await readDispatchEventIndex(config, 40, read);
  expect(items).toHaveLength(1000);
  const last = items.at(-1);
  if (!last) throw new Error("Missing the last event");
  expect(last.id).toBe(1040);
  expect(await readDispatchEventIndex(config, last.id, read)).toEqual([
    { id: 1041, type: "issue.updated" },
  ]);
  expect(paths).toEqual([first, second, third]);
});

test("the event index rejects a page whose IDs do not advance", async () => {
  await expect(
    readDispatchEventIndex(config, 40, async () =>
      page([event(44, "issue.created", "LIVE", {}), event(42, "issue.updated", "LIVE", {})])
    )
  ).rejects.toThrow("invalid or out of order");
});

test("the event walker follows scoped links through an empty descending page", async () => {
  const first = "/api/v2/events?issue=LIVE-3&sort=-id&limit=2";
  const second = "/api/v2/events?issue=LIVE-3&before=48&sort=-id&limit=2";
  const third = "/api/v2/events?issue=LIVE-3&before=45&sort=-id&limit=2";
  const answers = new Map([
    [first, { items: [event(48, "issue.updated", "LIVE", {})], next: second }],
    [second, { items: [], next: third }],
    [third, { items: [event(44, "issue.updated", "LIVE", {})], next: null }],
  ]);
  const paths: string[] = [];
  const rows: unknown[] = [];
  for await (const { items } of walkDispatchEvents(
    async (path) => {
      paths.push(path);
      return { body: answers.get(path), headers: new Headers() };
    },
    { issue: "LIVE-3", sort: "-id", limit: 2 },
    { through: 45, decode: ({ id, seq }) => ({ id, seq }) }
  )) {
    rows.push(...items);
  }
  expect(paths).toEqual([first, second, third]);
  expect(rows).toEqual([{ id: 44, seq: 7 }]);
});

test("an event list continuation cannot change the requested artifact", async () => {
  const paths: string[] = [];
  const read = async () => {
    for await (const { path } of walkDispatchEvents(
      async (path) => {
        paths.push(path);
        return {
          body: { items: [], next: "/api/v2/events?artifact=OTHER&after=45" },
          headers: new Headers(),
        };
      },
      { artifact: artifactId }
    )) {
      expect(path).toContain(artifactId);
    }
  };
  await expect(read()).rejects.toThrow("continuation");
  expect(paths).toEqual([`/api/v2/events?artifact=${artifactId}`]);
});

test("typed event reads reject a string sequence for a scoped event", async () => {
  await expect(
    readEventPage(
      async () => ({
        body: { items: [{ ...event(44, "issue.updated", "LIVE", {}), seq: "7" }], next: null },
        headers: new Headers(),
      }),
      { issue: "LIVE-3", afterSeq: 4 }
    )
  ).rejects.toThrow("sequence");
});

test("event evidence uses the final whole-log ID filter", () => {
  expect(eventListPath({ ids: [44] })).toBe("/api/v2/events?ids=44");
});

test("the persisted event decoder checks the limit in the request it is decoding", () => {
  expect(() =>
    decodeEventPage(
      {
        items: [event(44, "issue.updated", "LIVE", {}), event(45, "issue.updated", "LIVE", {})],
        next: null,
      },
      "/api/v2/events?issue=LIVE-3&after=43&limit=1",
      { issue: "LIVE-3", limit: 2 }
    )
  ).toThrow("oversized event page");
});

test("the persisted event decoder rejects cycles across successfully decoded empty pages", () => {
  const first = "/api/v2/events?issue=LIVE-3&after=40";
  const second = "/api/v2/events?issue=LIVE-3&after=48";
  const query = { issue: "LIVE-3", after: 40 };
  const seen = new Set<string>();
  expect(decodeEventPage({ items: [], next: second }, first, query, undefined, { seen })).toEqual({
    items: [],
    next: second,
  });
  expect([...seen]).toEqual([first]);
  expect(() =>
    decodeEventPage({ items: [], next: first }, second, query, undefined, { seen })
  ).toThrow("continuation");
  expect([...seen]).toEqual([first]);
});
