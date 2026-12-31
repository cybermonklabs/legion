import { expect, test } from "bun:test";
import { runDispatchCli } from "../../../packages/envoy-client/src/dispatch-cli.ts";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type {
  SourceResult,
  SourceScope,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  newEntry,
  parseEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readMarkedEntries } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const arrived = "2026-12-29T09:00:00Z";
const sourceTime = "2026-12-29T09:01:02.123456Z";
const workerStart = "2026-12-29T09:02:00.000Z";
const workerFinish = "2026-12-29T09:03:00.000Z";
const whoami = { kind: "user", login: "owner@example.org" };
const config = { owner: { email: whoami.login } } as SourceScope["config"];
const ask = {
  id: "dd644a53-7d4d-44ed-bf53-6dee0a80bcd0",
  kind: "question",
  project: "TEST",
  issue_key: "TEST-1",
  created_at: arrived,
  edited_at: null,
  revision: 1,
};
const inbox = "/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=TEST";
const waiting = `${inbox}&view=keys&confirm_empty=true`;
const full = `${inbox}&confirm_empty=true`;
const empty: SourceResult = { ok: true, count: 0, items: [], emptyConfirmed: true };

async function wake(options: Pick<WakeRuntime, "sources" | "githubDelivery">) {
  let clock = new Date(workerStart);
  const advance = () => {
    clock = new Date(workerFinish);
  };
  const records: WakeEntry[] = [{ kind: "proxy", type: "start", id: "start", at: arrived }];
  const result = await runWake({
    ...options,
    sources: options.sources.map((source) => ({
      ...source,
      waiting: async () => {
        const result = await source.waiting();
        advance();
        return result;
      },
      readGitHubEvent:
        source.readGitHubEvent &&
        (async (delivery) => {
          const result = await source.readGitHubEvent?.(delivery);
          advance();
          return result ?? { item: null };
        }),
    })),
    now: new Date(workerStart),
    clock: () => clock,
    records,
    append: async (fields) => {
      const stamped = { ...fields, at: clock.toISOString(), actor: "fixture", session: "fixture" };
      if (fields.type !== "found") {
        const entry = { ...stamped, id: String(records.length) };
        records.push(entry);
        return entry;
      }
      const entry = newEntry(stamped);
      const markdown = `## ${entry.kind}\n\n${renderEntry(entry)}\n`;
      const decoded = readMarkedEntries(markdown, entry.kind, parseEntry);
      expect(decoded.bad).toEqual([]);
      expect(decoded.entries).toHaveLength(1);
      const [saved] = decoded.entries;
      if (!saved) throw new Error("Ledger did not reload the entry");
      records.push(saved);
      return saved;
    },
    report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
    alwaysAsk: [],
  });
  return { result, records };
}

test("the scoped Dispatch Inbox read preserves its precise timestamp through the found row and WorkItem", async () => {
  const [, source] = createDispatchKindSources(async (_config, path, _cut, onObservedAt) => {
    if (path !== waiting && path !== full) throw new Error(`Unexpected Dispatch read ${path}`);
    onObservedAt?.(path === waiting ? sourceTime : "2026-12-29T09:02:59.654321Z");
    return [ask];
  });
  const scope = { config, projects: ["TEST"] };
  const { result, records } = await wake({
    sources: [
      {
        kind: source.kind,
        mode: () => "shadow",
        waiting: () => source.readWaiting(scope),
        full: () => source.readFull(scope),
      },
    ],
  });
  expect(result.sources.questions?.at).toBe(workerFinish);
  expect(result.work).toHaveLength(1);
  expect(result.work[0]?.source_observed_at).toBe(sourceTime);
  expect(records.find(({ type }) => type === "found")).toMatchObject({
    at: workerFinish,
    found_at: workerFinish,
    arrived,
    source_observed_at: sourceTime,
  });
});

test("scoped Dispatch event detail uses the response time instead of the event time", async () => {
  const [, source] = createDispatchKindSources(async (_config, path, _cut, onObservedAt) => {
    expect(path).toBe("/api/v2/events/42?assignee=me&kind=ask&project=TEST");
    onObservedAt?.(sourceTime);
    return {
      id: 42,
      type: "ask.opened",
      project: "TEST",
      created_at: arrived,
      payload: { ...ask, state: "open", waiting_on: "human" },
    };
  });
  const event = await source.fromEvents?.(
    { id: 42, project: "TEST", type: "ask.opened", kind: "question" },
    { config, projects: ["TEST"] }
  );
  expect(event).toMatchObject({ at: arrived, item: { source_observed_at: sourceTime } });
});

test.each([
  ["response Date", "Tue, 29 Dec 2026 09:01:02 GMT", "2026-12-29T09:01:02.000Z"],
  ["legacy fixtures", undefined, undefined],
] as const)(
  "the scoped GitHub delivery preserves source time for %s",
  async (_, date, expected) => {
    const delivery = {
      repository: "example/queue",
      number: 7,
      at: arrived,
      action: "review_requested",
    };
    const { result, records } = await wake({
      githubDelivery: delivery,
      sources: [
        {
          kind: "code_owner_reviews",
          mode: () => "shadow",
          waiting: async () => empty,
          full: async () => empty,
          async readGitHubEvent(event) {
            expect(event).toEqual(delivery);
            const response = new Response(null, { headers: date ? { Date: date } : {} });
            const sourceDate = response.headers.get("Date");
            return {
              item: {
                item: "https://github.com/example/queue/pull/7",
                project: "TEST",
                revision: "12345",
                arrived,
                ...(sourceDate && { source_observed_at: new Date(sourceDate).toISOString() }),
              },
            };
          },
        },
      ],
    });
    expect(result.work).toHaveLength(1);
    const found = records.find(({ type }) => type === "found");
    expect(found).toMatchObject({ at: workerFinish, found_at: workerFinish, arrived });
    for (const row of [result.work[0], found]) {
      expect(row?.source_observed_at).toBe(expected);
      expect(Object.hasOwn(row ?? {}, "source_observed_at")).toBe(expected !== undefined);
    }
  }
);

test.each([
  [
    "prefers Dispatch-As-Of",
    { "Dispatch-As-Of": sourceTime, Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    sourceTime,
    true,
  ],
  [
    "uses response Date",
    { Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    "2026-12-29T09:01:02.000Z",
    true,
  ],
  ["keeps absent metadata absent", {}, undefined, true],
  [
    "keeps default CLI output unchanged",
    { Date: "Tue, 29 Dec 2026 09:01:02 GMT" },
    undefined,
    false,
  ],
] as const)("the Dispatch API source receipt %s", async (_, headers, timestamp, optIn) => {
  let stdout = "";
  let stderr = "";
  const requested: string[] = [];
  const code = await runDispatchCli(
    ["api", "--expect-owner", whoami.login, "--path", waiting],
    {
      DISPATCH_URL: "https://dispatch.invalid",
      DISPATCH_TOKEN: "fixture-token",
      ...(optIn && { DISPATCH_API_RESPONSE_TIME: "1" }),
    },
    {
      cwd: process.cwd(),
      readText: (path) => {
        throw new Error(`Unexpected file read ${path}`);
      },
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      nearestAncestorNamed: () => undefined,
      fetchImpl: (async (input, init) => {
        const target = new URL(new Request(input, init).url);
        const path = `${target.pathname}${target.search}`;
        requested.push(path);
        if (path === "/auth/whoami") {
          return Response.json(whoami, { headers: { Date: "Tue, 29 Dec 2026 09:00:00 GMT" } });
        }
        if (path === waiting) return Response.json([ask], { headers });
        throw new Error(`Unexpected request ${path}`);
      }) as typeof fetch,
    }
  );
  expect(code, stdout + stderr).toBe(0);
  expect(requested).toEqual(["/auth/whoami", waiting]);
  expect(JSON.parse(stdout)).toEqual([ask]);
  expect(stderr.split("\n").filter((line) => line.startsWith("Dispatch response time: "))).toEqual(
    timestamp ? [`Dispatch response time: ${timestamp}`] : []
  );
});
