import { afterEach, expect, test } from "bun:test";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import {
  keepJudgement,
  verdictFor,
} from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { judgeInStages } from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { githubWakeReads } from "./fixtures/github-wake-reads.ts";
import {
  assertGitHubWireRequests,
  recordGitHubFault,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repository = "example/managed";
const requested = "2026-12-01T00:19:00Z";
const url = (n: number) => `https://github.com/${repository}/pull/${n}`;
const searchMatch = (n: number) => ({ number: n, pull_request: { html_url: url(n) } });
const page = (total: number, members: number[]) => ({
  total_count: total,
  incomplete_results: false,
  items: members.map(searchMatch),
});
const team = { slug: "reviewers", organization: { login: "example" } };
const scope = {
  config: {
    owner: { github: "reviewer" },
    github: { orgs: ["example"], teams: ["example/reviewers"] },
  } as ProxyConfig,
  projects: ["EXAMPLE"],
  mode: () => "shadow" as const,
};
const reviewSource = (read: GitHubRead, remainingMs?: () => number) =>
  createReviewSource({
    read,
    projects: async () => new Map([[repository, "EXAMPLE"]]),
    records: async () => [],
    remainingMs,
  });
const pull = (n: number, active = true) => ({
  number: n,
  html_url: url(n),
  state: active ? "open" : "closed",
  head: { sha: "a".repeat(40) },
  requested_reviewers: [],
  requested_teams: [team],
});
const arrival = [{ event: "review_requested", requested_team: team, created_at: requested }];
const kind = "code_owner_reviews";
const cannotRead = "Decision search could not be read: HTTP 503";
const refusal = { verdict: "cannot_judge" as const, cannot_judge_reason: cannotRead, evidence: [] };
const approval = {
  verdict: "act" as const,
  action: "approve",
  act_text: "Approve",
  evidence: [{ link: url(23), quote: "reviewed change" }],
};
const facts = { subject: url(23), evidence: [] };
const unreadHistory = JSON.stringify({
  name: "dispatch_decision_support",
  value: { records: [], limits: [cannotRead] },
});

test("initial GitHub review approval cannot bypass unreadable decision history", () => {
  expect(verdictFor(kind, facts, approval, [], unreadHistory)).toEqual(refusal);
});

test("a compatibility argument cannot replace a GitHub review refusal while decision history is unreadable", async () => {
  const fact = "The new client is compatible.";
  const result = await judgeInStages({
    initial: async () => refusal,
    persistBefore: async () => {},
    initialReads: () => unreadHistory,
    readArgument: async () => fact,
    final: async (_argument, before) =>
      keepJudgement(kind, before)
        ? { verdict: before }
        : {
            verdict: verdictFor(kind, facts, approval, []),
            new_fact: fact,
            new_fact_span: fact,
          },
    verifyNewFact: async () => ({
      span: fact,
      supported: true,
      novel: true,
      explains_revision: true,
    }),
  });
  expect(result.verdict).toEqual(refusal);
});

test("a six-page GitHub search resumes at page six after the four-minute cutoff", async () => {
  let elapsed = 0;
  const reads: number[] = [];
  const reader: GitHubRead = recordGitHubRead(async (_config, _bound, path) => {
    const request = new URL(path, "https://api.github.com");
    if (request.pathname === "/search/issues") {
      if (!request.searchParams.get("q")?.includes("team-review-requested:"))
        return Response.json(page(0, []));
      const n = Number(request.searchParams.get("page") ?? 1);
      reads.push(n);
      if (reads.length === 5) {
        recordGitHubFault(path, "cutoff");
        elapsed = 4 * 60_000;
      }
      if (n < 6) request.searchParams.set("page", String(n + 1));
      const headers = n < 6 ? { Link: `<${request.href}>; rel="next"` } : undefined;
      return Response.json(
        page(
          600,
          Array.from({ length: 100 }, (_, i) => (n - 1) * 100 + i + 1)
        ),
        { headers }
      );
    }
    const n = Number(path.match(/\/(?:pulls|issues)\/(\d+)/)?.[1]);
    if (path.includes("/pulls/") && n > 0) return Response.json(pull(n, n === 1 || n === 600));
    if (path.includes("/events?") && (n === 1 || n === 600)) return Response.json(arrival);
    throw new Error(`Unexpected GitHub request ${path}`);
  });
  const source = reviewSource(reader, () => 4 * 60_000 - elapsed);
  const before = await source.readWaiting(scope);
  expect(before).toMatchObject({ ok: true, partial: { unread: expect.any(Array) } });
  if (!before.ok) throw new Error(before.error);
  expect(reads).toEqual([1, 2, 3, 4, 5]);
  expect(before.items.map(({ item }) => item)).toEqual([url(1)]);
  reads.length = 0;
  elapsed = 0;
  const after = await source.readWaiting(scope, before.partial?.continuation);
  expect(reads).toEqual([6]);
  expect(after.ok).toBe(true);
  if (!after.ok) throw new Error(after.error);
  expect(after.items.map(({ item }) => item)).toEqual([url(600)]);
});

function independentSearches({
  failQuery = false,
  unknownArrival = false,
  failPull = false,
  teamPull = 23,
} = {}): GitHubRead {
  return recordGitHubRead(async (_config, _bound, path) => {
    const request = new URL(path, "https://api.github.com");
    if (request.pathname === "/search/issues") {
      const isTeam = request.searchParams.get("q")?.includes("team-review-requested:");
      if (!isTeam && failQuery) return new Response(null, { status: 503 });
      return Response.json(isTeam ? page(1, [teamPull]) : failPull ? page(1, [24]) : page(0, []));
    }
    if (request.pathname === `/repos/${repository}/pulls/${teamPull}`)
      return Response.json(pull(teamPull));
    if (failPull && request.pathname === `/repos/${repository}/pulls/24`)
      return new Response(null, { status: 503 });
    if (request.pathname === `/repos/${repository}/issues/${teamPull}/events`)
      return Response.json(unknownArrival ? [] : arrival);
    throw new Error(`Unexpected GitHub request ${path}`);
  });
}

test("a healthy team search delivers its review when the independent direct search fails", async () => {
  const result = await reviewSource(independentSearches({ failQuery: true })).readWaiting(scope);
  expect(result).toMatchObject({ ok: true, count: 1, items: [{ item: url(23) }] });
  expect(result).toHaveProperty(
    "partial.unread",
    expect.arrayContaining([expect.stringContaining("HTTP 503")])
  );
  if (!result.ok) throw new Error(result.error);
  const next = await reviewSource(
    independentSearches({ failQuery: true, teamPull: 27 })
  ).readWaiting(scope, result.partial?.continuation);
  expect(next).toMatchObject({ ok: true, count: 1, items: [{ item: url(27) }] });
});

test("a known waiting review reaches the wake with an unknown arrival when request history is missing", async () => {
  const result = await reviewSource(independentSearches({ unknownArrival: true })).readWaiting(
    scope
  );
  expect(result).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: url(23), arrived: null, observed_at: expect.any(String) }],
  });
});

test("a partial review result reports the unread pull request and retains the healthy one in the wake", async () => {
  const source = reviewSource(independentSearches({ failPull: true }));
  const records: WakeEntry[] = [{ type: "start", kind: "proxy", id: "start", at: requested }];
  const now = new Date("2026-12-01T00:20:00Z");
  const result = await runWake({
    now,
    records,
    alwaysAsk: [],
    sources: [
      {
        kind,
        mode: () => "shadow",
        fullFromWaiting: source.fullFromWaiting,
        ...githubWakeReads(source, scope),
      },
    ],
    async append(fields) {
      const row = { ...fields, id: String(records.length), at: now.toISOString() } as WakeEntry;
      records.push(row);
      return row;
    },
    async report() {
      return { ownerDelivered: true, errors: [], pending: [] };
    },
  });
  expect(result.sources[kind]).toMatchObject({ ok: true, count: 1 });
  expect(result.work).toMatchObject([{ item: url(23) }]);
  expect(result.reports.filter(({ type }) => type === "source_unreadable")).toEqual([
    expect.objectContaining({
      type: "source_unreadable",
      message: expect.stringContaining("example/managed#24"),
    }),
  ]);
});

test("a named review keeps the GitHub URL spelling and reports its unread history once", async () => {
  const item = "https://github.com/Example/Managed/pull/23";
  const read: GitHubRead = recordGitHubRead(async (_config, _repository, path) => {
    if (path === `/repos/${repository}/pulls/23`)
      return Response.json({ ...pull(23), html_url: item });
    if (path === `/repos/${repository}/issues/23/events?per_page=100`)
      return new Response(null, { status: 503 });
    throw new Error(`Unexpected GitHub request ${path}`);
  });
  const source = reviewSource(read);
  const records: WakeEntry[] = [{ type: "start", kind: "proxy", id: "start", at: requested }];
  const now = new Date("2026-12-01T00:20:00Z");
  const result = await runWake({
    now,
    records,
    alwaysAsk: [],
    githubDelivery: { repository, number: 23, at: requested, action: "review_requested" },
    sources: [{ kind, mode: () => "shadow", ...githubWakeReads(source, scope) }],
    async append(fields) {
      const row = { ...fields, id: String(records.length), at: now.toISOString() } as WakeEntry;
      records.push(row);
      return row;
    },
    async report() {
      return { ownerDelivered: true, errors: [], pending: [] };
    },
  });
  expect(result.work).toMatchObject([{ item, arrived: null }]);
  expect(result.reports.filter(({ type }) => type === "source_unreadable")).toEqual([
    expect.objectContaining({
      item: url(23),
      message: expect.stringContaining(`/repos/${repository}/issues/23/events?per_page=100`),
    }),
  ]);
});
