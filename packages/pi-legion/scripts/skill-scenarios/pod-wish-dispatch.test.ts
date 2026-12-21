import { expect, test } from "bun:test";
import { renderInbound } from "@legion/envoy-client/delivery";
import type { CutRead, PresentAnswer } from "./dispatch-capture";
import * as search from "./pod-wish-search";
import { parseInstant } from "./production-dispatch";

const cut = "2026-01-01T00:15:00Z";
const at = "2026-01-01T00:10:00Z";
const issue = "DEMO-42";
const actor = { kind: "session", id: "fixture-daemon", proven: true };
const session = "11111111-2222-4333-8444-000000000042";
const file = `/sessions/--state-workspaces-third-owner-product-name-demo-42.part--/2026-01-01T00-00-00-000Z_${session}.jsonl`;
const handoffId = (version: number) =>
  `11111111-2222-4333-8444-${String(version).padStart(12, "0")}`;

function event(id: number, version?: number) {
  return {
    id,
    issue_key: issue,
    artifact_id: null,
    project: "DEMO",
    seq: id,
    type: version === undefined ? "issue.updated" : "handoff.recorded",
    actor,
    notify: false,
    created_at: at,
    payload:
      version === undefined ? {} : { handoff_id: handoffId(version), phase: "test", version },
  };
}

function handoff(version: number, body: string, created_at = at) {
  return {
    id: handoffId(version),
    issue_key: issue,
    phase: "test",
    version,
    author: actor,
    step_session: session,
    created_at,
    body,
  };
}

function eventReads(pages: Map<number, unknown[]>): CutRead {
  return async (routes, requestedCut) => {
    expect(requestedCut).toBe(cut);
    expect(routes).toHaveLength(1);
    const [route] = routes;
    if (route === undefined) throw new Error("expected an event route");
    const url = new URL(route, "https://dispatch.example");
    expect(url.pathname).toBe("/api/v1/events/log");
    expect(url.searchParams.get("limit")).toBe("1000");
    const items = pages.get(Number(url.searchParams.get("after")));
    if (!items) throw new Error("unexpected event page");
    return {
      answers: [
        { path: route, status: 200, contentType: "application/json", body: JSON.stringify(items) },
      ],
      uncaptured: [],
    };
  };
}

function handoffReads(items: unknown[]) {
  return async (route: string): Promise<PresentAnswer> => {
    const url = new URL(route, "https://dispatch.example");
    expect(url.pathname).toBe(`/api/v2/issues/${issue}/handoffs`);
    expect(url.searchParams.get("include")).toBe("body");
    const limit = Number(url.searchParams.get("limit"));
    const offset = Number(url.searchParams.get("offset"));
    expect(limit).toBe(20);
    return {
      status: 200,
      body: JSON.stringify({
        items: items.slice(offset, offset + limit),
        total: items.length,
        limit,
        offset,
      }),
    };
  };
}

test("finds memory evidence only in a handoff on later event and body pages", async () => {
  const versions = Array.from({ length: 21 }, (_, i) => i + 1);
  const atCut = eventReads(
    new Map([
      [0, Array.from({ length: 1_000 }, (_, i) => event(i + 1))],
      [1_000, versions.map((n) => event(1_000 + n, n))],
    ])
  );
  const present = handoffReads([
    ...versions.map((n) =>
      handoff(
        n,
        JSON.stringify({
          summary: n < 21 ? "No concern." : "OOMKilled while building the assigned target.",
        })
      )
    ),
    handoff(22, JSON.stringify({ summary: "OOMKilled" }), "2026-01-01T00:16:00Z"),
  ]);
  expect(search).toHaveProperty("searchHandoffs");
  const result = await search.searchHandoffs(cut, { atCut, present });
  expect(result).toMatchObject({
    cut,
    complete: true,
    eventsRead: 1_021,
    inventoried: 21,
    bodiesRead: 21,
  });
  expect(result.candidates).toEqual([
    {
      issue,
      id: handoffId(21),
      event: 1_021,
      at,
      phase: "test",
      version: 21,
      session,
      signals: ["container-oom"],
    },
  ]);
});

test("reports an inventoried handoff whose body is missing, without calling it a clean search", async () => {
  expect(search).toHaveProperty("searchHandoffs");
  const result = await search.searchHandoffs(cut, {
    atCut: eventReads(new Map([[0, [event(1, 1)]]])),
    present: handoffReads([]),
  });
  expect(result).toMatchObject({ complete: false, inventoried: 1, bodiesRead: 0, candidates: [] });
  expect(result.unreadable).toContainEqual({
    issue,
    id: handoffId(1),
    event: 1,
    reason: "missing-body",
  });
});

test("records a refused cut instead of treating it as an empty event inventory", async () => {
  expect(search).toHaveProperty("searchHandoffs");
  const result = await search.searchHandoffs(cut, {
    atCut: async ([route]) => {
      if (route === undefined) throw new Error("expected an event route");
      return { answers: [], uncaptured: [{ path: route, code: "AS_OF_NOT_SERVED" }] };
    },
    present: () => {
      throw new Error("no handoff read without an inventory");
    },
  });
  expect(result).toMatchObject({ complete: false, eventsRead: 0, inventoried: 0 });
  expect(result.unreadable).toContainEqual({
    route: "/api/v1/events/log?after=0&limit=1000",
    reason: "cut-not-served",
    code: "AS_OF_NOT_SERVED",
  });
});

function workerDied(id: string, failure?: string, from?: string) {
  const { content } = renderInbound(
    JSON.stringify({
      source: "agent",
      ...(from === undefined ? {} : { source_session: from }),
      event_id: id,
      issued_at: Date.parse(at),
      payload_summary: `worker-died on ${issue}`,
      payload: JSON.stringify({
        kind: "worker-died",
        role: "implementer",
        phase: "implementing",
        ...(failure === undefined
          ? {}
          : {
              failure: {
                cause: "died",
                death: failure,
                launchFailures: { count: 0, limit: 2 },
                deaths: { count: 2, limit: 2 },
                promptFailures: { count: 0, limit: 2 },
                promptRetires: { count: 0, limit: 2 },
              },
            }),
      }),
    }),
    session
  );
  return {
    type: "custom_message",
    customType: "envoy-message",
    id,
    timestamp: at,
    content,
    display: true,
  };
}

function transcript(file: string, entries: object[]) {
  const pieces = entries.map((entry) => `${JSON.stringify(entry)}\n`);
  const until = parseInstant(cut);
  if (until === undefined) throw new Error("invalid fixture cut");
  return Array.fromAsync(search.candidates(file, "store", "fixture", pieces, until));
}

test("discovers worker-died as a source even without a previous memory candidate and ignores a session's imitation", async () => {
  const rows = await transcript(file, [
    {
      type: "session",
      id: session,
      cwd: "/state/workspaces/third-owner/product-name/demo-42.part",
    },
    workerDied(
      "died",
      "the pod's roles container was killed because it used more than its memory limit"
    ),
    workerDied("imitation", undefined, "11111111-2222-4333-8444-000000000004"),
  ]);
  expect(rows).toEqual([
    expect.objectContaining({
      kind: "worker-died",
      entry: "died",
      session,
      issue,
      workerRole: "implementer",
      signals: ["container-oom"],
    }),
  ]);
});

test("pairs a worker-died card with the prior observed memory event of that issue and role", async () => {
  const workerRows = await transcript(file, [
    {
      type: "session",
      id: session,
      cwd: "/state/workspaces/third-owner/product-name/demo-42.part",
    },
    {
      type: "custom",
      customType: "envoy-role-claim",
      id: "claim",
      data: { role: "legion-demo-demo-42-implementer", session_id: session },
    },
    {
      type: "message",
      id: "memory",
      timestamp: "2026-01-01T00:09:00Z",
      message: {
        role: "toolResult",
        toolName: "bash",
        content: [{ type: "text", text: "the memory guard stopped make" }],
      },
    },
    {
      type: "message",
      id: "later",
      timestamp: "2026-01-01T00:11:00Z",
      message: { role: "toolResult", toolName: "bash", details: { exitCode: 137 } },
    },
  ]);
  const controller =
    "/sessions/--legion-controller--/2026-01-01T00-00-00-000Z_11111111-2222-4333-8444-000000000091.jsonl";
  const notices = await transcript(controller, [
    { type: "session", id: "11111111-2222-4333-8444-000000000091", cwd: "/legion/controller" },
    workerDied("died"),
  ]);
  expect(notices).toHaveLength(1);
  expect(search.pairWorkerDeaths([...workerRows, ...notices])).toEqual([
    expect.objectContaining({
      entry: "died",
      issue,
      priorMemory: expect.objectContaining({ session, entry: "memory", signals: ["memory-guard"] }),
    }),
  ]);
});

test("retains fleet roots for any repository, including task workspaces and the controller", () => {
  const leaf = file.slice(file.lastIndexOf("/") + 1);
  expect(search.RootPath.test(file)).toBe(true);
  expect(
    search.RootPath.test(`/sessions/--legion-workspaces-acme-other-repo-demo-42--/${leaf}`)
  ).toBe(true);
  expect(search.RootPath.test(`/sessions/--legion-controller--/${leaf}`)).toBe(true);
  expect(
    search.RootPath.test(
      `/sessions/--legion-workspaces-acme-other-repo-demo-42--/${leaf.slice(0, -6)}/0-scout.jsonl`
    )
  ).toBe(false);
  expect(search.RootPath.test(`/sessions/--home-example-work-demo-42--/${leaf}`)).toBe(false);
});

test("records searchable ids, flags a capped result and does not save excerpts", async () => {
  expect(search).toHaveProperty("searchDispatchText");
  const record = await search.searchDispatchText(
    cut,
    ['"memory guard"'],
    async ([route], requestedCut) => {
      expect(requestedCut).toBe(cut);
      if (route === undefined) throw new Error("expected a search route");
      const url = new URL(route, "https://dispatch.example");
      expect(url.pathname).toBe("/api/v1/search/results");
      expect(url.searchParams.get("q")).toBe('"memory guard"');
      return {
        answers: [
          {
            path: route,
            status: 200,
            contentType: "application/json",
            body: JSON.stringify({
              results: [
                {
                  kind: "comment",
                  id: handoffId(5),
                  owner: { kind: "issue", key: issue, title: "Build", status: "done" },
                  snippet: "DO-NOT-SAVE-EXCERPT",
                  href: "https://dispatch.example/path",
                },
              ],
              total: 2,
              reachable: 1,
              limit: 50,
              offset: 0,
              took_ms: 1,
              query: {},
              filters: {},
            }),
          },
        ],
        uncaptured: [],
      };
    }
  );
  expect(record).toMatchObject([
    {
      complete: false,
      candidates: [{ kind: "comment", id: handoffId(5), owner: { kind: "issue", key: issue } }],
    },
  ]);
  expect(JSON.stringify(record)).not.toContain("DO-NOT-SAVE-EXCERPT");
});
