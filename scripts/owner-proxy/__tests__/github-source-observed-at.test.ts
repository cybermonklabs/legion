import { beforeAll, expect, setSystemTime, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { reviewScopeKey } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/scope.ts";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repository = "example/service";
const project = "EXAMPLE";
const base = `/repos/${repository}`;
const head = "a".repeat(40);
const origin = `https://github.com/${repository}`;
const pullItem = `${origin}/pull/23`;
const gateItem = `${origin}/actions/runs/42#environment-8`;
const arrived = "2026-01-06T09:00:00Z";
const listingDate = "Wed, 07 Jan 2026 12:00:00 GMT";
const listingTime = "2026-01-07T12:00:00.000Z";
const detailDate = "Thu, 08 Jan 2026 12:00:00 GMT";
const directory = temporaryDirectory("github-source-date");
const configPath = join(directory, "owner-proxy.yaml");
let scope: SourceScope;
beforeAll(() => {
  writeFileSync(
    configPath,
    JSON.stringify({
      owner: { email: "reviewer@example.com", github: "reviewer" },
      ledger: "ledger.md",
      report_to: `file:${join(directory, "reports.md")}`,
      model: "fixture",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "shadow",
        deployments: "shadow",
      },
      github: { orgs: ["example"], teams: [], deploy_repositories: [repository] },
    })
  );
  const config = loadConfig(configPath);
  scope = { config, projects: [project], mode: () => "shadow" };
});
const projects = async () => new Map([[repository, project]]);
const search = `/search/issues?${new URLSearchParams({
  q: `is:pr is:open repo:${repository} review-requested:reviewer`,
  per_page: "100",
})}`;
const secondSearch = `${search}&page=2`;
const pullPath = (number: number) => `${base}/pulls/${number}`;
const eventsPath = (number: number) => `${base}/issues/${number}/events?per_page=100`;
const pending = `${base}/actions/runs/42/pending_deployments`;

function reply(
  body: unknown,
  date: string | null = detailDate,
  headers: Record<string, string> = {}
) {
  return Response.json(body, { headers: { ...headers, ...(date === null ? {} : { Date: date }) } });
}

function routed(routes: Record<string, Response>, calls?: string[]): GitHubRead {
  return async (_config, _repository, path) => {
    calls?.push(path);
    if (!Object.hasOwn(routes, path)) throw new Error(`Unexpected GitHub read ${path}`);
    return routes[path].clone();
  };
}

function reviewPage(count: number, ...numbers: number[]) {
  return {
    total_count: count,
    incomplete_results: false,
    items: numbers.map((number) => ({
      number,
      pull_request: { html_url: `${origin}/pull/${number}` },
    })),
  };
}

function requestEvent(created_at: string, event = "review_requested") {
  return { event, requested_reviewer: { login: "reviewer" }, created_at };
}

function pullRoutes(
  number: number,
  date: string | null = detailDate,
  revision = head,
  history = [requestEvent(arrived)],
  historyDate = "Tue, 13 Jan 2026 12:00:00 GMT"
) {
  return {
    [pullPath(number)]: reply(
      {
        number,
        html_url: `${origin}/pull/${number}`,
        state: "open",
        head: { sha: revision },
        base: { sha: "b".repeat(40) },
        requested_reviewers: [{ login: "reviewer" }],
        requested_teams: [],
      },
      date
    ),
    [eventsPath(number)]: reply(history, historyDate),
  };
}

function reviews(date: string | null) {
  const read = routed({
    [search]: reply(reviewPage(1, 23), date),
    ...pullRoutes(23),
  });
  return createReviewSource({ read, projects, records: async () => [] });
}

function deployments(date: string | null) {
  const read = routed({
    [`${base}/actions/runs?status=waiting&per_page=100`]: reply({
      total_count: 1,
      workflow_runs: [
        {
          id: 42,
          run_attempt: 1,
          run_number: 5,
          workflow_id: 94,
          status: "waiting",
          head_sha: head,
          path: ".github/workflows/test.yml",
          created_at: arrived,
        },
      ],
    }),
    [pending]: reply(
      [
        {
          environment: { id: 8, name: "test" },
          wait_timer_started_at: arrived,
          current_user_can_approve: true,
          reviewers: [{ type: "User", reviewer: { login: "reviewer" } }],
        },
      ],
      date
    ),
    [`${base}/deployments?sha=${head}&environment=test&per_page=100`]: reply([]),
  });
  return createDeploymentSource(read, projects);
}

for (const [kind, source, route, item] of [
  ["review search", reviews, search, pullItem],
  ["pending deployment list", deployments, pending, gateItem],
] as const) {
  test(`${kind} carries its response Date when the worker clock moves`, async () => {
    try {
      const discover = source(listingDate);
      for (const clock of ["2026-02-03T00:00:00Z", "2026-03-04T00:00:00Z"]) {
        setSystemTime(new Date(clock));
        expect(await discover.readWaiting(scope)).toMatchObject({
          ok: true,
          items: [{ item, arrived, source_observed_at: listingTime }],
        });
      }
    } finally {
      setSystemTime();
    }
  });

  test(`${kind} cannot discover an item without a response Date`, async () => {
    const failures: string[] = [];
    const result = await source(null).readWaiting({
      ...scope,
      observeGitHubRead: ({ path, error }) => {
        if (path === route && error) failures.push(error);
      },
    });
    expect(result.ok ? result.items : []).toEqual([]);
    expect(failures.some((error) => error.includes("Date"))).toBe(true);
  });
}

test("named review records the Date of the numbered pull response", async () => {
  expect(
    await reviews(null).readGitHubEvent(scope, {
      repository,
      number: 23,
      action: "review_requested",
      at: arrived,
    })
  ).toMatchObject({ item: { item: pullItem, source_observed_at: "2026-01-08T12:00:00.000Z" } });
});

function pagedReviewRoutes() {
  return {
    [search]: reply(reviewPage(2, 23), listingDate, {
      Link: `<https://api.github.com${secondSearch}>; rel="next"`,
    }),
    [secondSearch]: reply(reviewPage(2, 24), "Fri, 09 Jan 2026 12:00:00 GMT"),
    ...pullRoutes(23, "Sun, 11 Jan 2026 12:00:00 GMT"),
    ...pullRoutes(24, "Sun, 11 Jan 2026 12:00:00 GMT"),
  };
}

test("each review search page supplies its own response Date", async () => {
  const read = routed(pagedReviewRoutes());
  const source = createReviewSource({ read, projects, records: async () => [] });
  expect(await source.readWaiting(scope)).toMatchObject({
    ok: true,
    items: [
      { item: pullItem, source_observed_at: "2026-01-07T12:00:00.000Z" },
      { item: `${origin}/pull/24`, source_observed_at: "2026-01-09T12:00:00.000Z" },
    ],
  });
});

test("a review search page resumed in a later wake supplies its own response Date", async () => {
  const calls: string[] = [];
  let firstWake = true;
  const source = createReviewSource({
    read: routed(pagedReviewRoutes(), calls),
    projects,
    records: async () => [],
    remainingMs: () => (firstWake && calls.length >= 3 ? 0 : Infinity),
  });
  const first = await source.readWaiting(scope);
  if (!first.ok) throw new Error(first.error);
  expect(first.items).toMatchObject([
    { item: pullItem, source_observed_at: "2026-01-07T12:00:00.000Z" },
  ]);
  expect(calls).toEqual([search, pullPath(23), eventsPath(23)]);
  expect(first.partial?.continuation).toBeDefined();

  firstWake = false;
  calls.length = 0;
  expect(await source.readWaiting(scope, first.partial?.continuation)).toMatchObject({
    ok: true,
    items: [{ item: `${origin}/pull/24`, source_observed_at: "2026-01-09T12:00:00.000Z" }],
  });
  expect(calls).toEqual([secondSearch, pullPath(24), eventsPath(24)]);
});

test("a named review is unreadable when its numbered pull response lacks Date", async () => {
  const failures: string[] = [];
  const source = createReviewSource({
    read: routed(pullRoutes(23, null)),
    projects,
    records: async () => [],
  });
  await expect(
    source.readGitHubEvent(
      {
        ...scope,
        observeGitHubRead: ({ path, error }) => {
          if (path === pullPath(23) && error) failures.push(error);
        },
      },
      { repository, number: 23, action: "review_requested", at: arrived }
    )
  ).rejects.toThrow(/Date/);
  expect(failures).toEqual([expect.stringContaining("Date")]);
});

test("a legacy pending review without a saved Date needs the numbered pull response Date", async () => {
  const failures: string[] = [];
  const read = routed({
    [search]: reply(reviewPage(0), listingDate),
    ...pullRoutes(23, null),
  });
  const source = createReviewSource({ read, projects, records: async () => [] });
  const result = await source.readWaiting(
    {
      ...scope,
      observeGitHubRead: ({ path, error }) => {
        if (path === pullPath(23) && error) failures.push(error);
      },
    },
    {
      version: 1,
      scope: reviewScopeKey(scope, await projects(), {}),
      pending: [pullItem],
      checked: [],
    }
  );
  expect(result).toMatchObject({
    ok: true,
    items: [],
    partial: { unread: [expect.stringContaining("Date")], continuation: { pending: [pullItem] } },
  });
  expect(failures).toEqual([expect.stringContaining("Date")]);
});

async function savedReview() {
  const routes: Record<string, Response> = {
    [search]: reply(reviewPage(1, 23), listingDate),
    [pullPath(23)]: new Response(null, { status: 503 }),
  };
  const source = createReviewSource({ read: routed(routes), projects, records: async () => [] });
  const first = await source.readWaiting(scope);
  if (!first.ok) throw new Error(first.error);
  expect(first.items).toEqual([]);
  expect(first.partial?.continuation).toMatchObject({
    pending: [pullItem],
    pending_observations: { [pullItem]: "2026-01-07T12:00:00.000Z" },
  });

  return { routes, source, continuation: first.partial?.continuation };
}

function renewedPullRoutes(date: string | null, renewedAt: string) {
  return pullRoutes(
    23,
    date,
    "c".repeat(40),
    [
      requestEvent(arrived),
      requestEvent("2026-01-07T11:00:00Z", "review_request_removed"),
      requestEvent(renewedAt),
    ],
    "Tue, 20 Jan 2026 12:00:01 GMT"
  );
}

async function resumeRenewedReview(date: string | null, renewedAt: string) {
  const { routes, source, continuation } = await savedReview();
  Object.assign(routes, renewedPullRoutes(date, renewedAt));
  return source.readWaiting(scope, continuation);
}

test("a renewed request after its saved listing uses the numbered pull response Date", async () => {
  expect(
    await resumeRenewedReview("Tue, 20 Jan 2026 12:00:00 GMT", "2026-01-15T09:00:00Z")
  ).toMatchObject({
    ok: true,
    items: [
      {
        item: pullItem,
        revision: "c".repeat(40),
        arrived: "2026-01-15T09:00:00Z",
        source_observed_at: "2026-01-20T12:00:00.000Z",
      },
    ],
  });
});

test("a renewed request a microsecond after its saved listing uses the numbered pull Date", async () => {
  expect(
    await resumeRenewedReview("Tue, 20 Jan 2026 12:00:00 GMT", "2026-01-07T12:00:00.000001Z")
  ).toMatchObject({
    ok: true,
    items: [
      {
        item: pullItem,
        arrived: "2026-01-07T12:00:00.000001Z",
        source_observed_at: "2026-01-20T12:00:00.000Z",
      },
    ],
  });
});

test.each([
  ["missing", null],
  ["invalid", "not a date"],
  ["earlier than arrival", "Thu, 15 Jan 2026 09:00:00 GMT"],
] as const)("a renewed request stays unread when its numbered pull Date is %s", async (_, date) => {
  expect(await resumeRenewedReview(date, "2026-01-15T09:00:00.000001Z")).toMatchObject({
    ok: true,
    items: [],
    partial: { unread: [expect.stringContaining("Date")], continuation: { pending: [pullItem] } },
  });
});

test("a renewed review keeps the first numbered pull Date through interrupted history", async () => {
  const renewedAt = "2026-01-15T09:00:00Z";
  const { routes, source, continuation } = await savedReview();
  Object.assign(routes, renewedPullRoutes("Tue, 20 Jan 2026 12:00:00 GMT", renewedAt), {
    [eventsPath(23)]: new Response(null, { status: 503 }),
  });
  const interrupted = await source.readWaiting(scope, continuation);
  if (!interrupted.ok) throw new Error(interrupted.error);
  expect(interrupted.items).toMatchObject([
    { item: pullItem, revision: "c".repeat(40), arrived: null },
  ]);
  expect(interrupted.items[0]).not.toHaveProperty("source_observed_at");
  expect(interrupted.partial?.continuation).toBeDefined();

  Object.assign(routes, renewedPullRoutes("Wed, 21 Jan 2026 12:00:00 GMT", renewedAt));
  expect(await source.readWaiting(scope, interrupted.partial?.continuation)).toMatchObject({
    ok: true,
    items: [
      {
        item: pullItem,
        revision: "c".repeat(40),
        arrived: "2026-01-15T09:00:00Z",
        source_observed_at: "2026-01-20T12:00:00.000Z",
      },
    ],
  });
});
