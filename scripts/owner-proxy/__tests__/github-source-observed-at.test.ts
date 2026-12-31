import { expect, setSystemTime, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
const config = (() => {
  const directory = mkdtempSync(join(tmpdir(), "github-source-date-"));
  try {
    const path = join(directory, "owner-proxy.yaml");
    writeFileSync(
      path,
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
    return loadConfig(path);
  } finally {
    rmSync(directory, { recursive: true });
  }
})();
const scope: SourceScope = { config, projects: [project], mode: () => "shadow" };
const projects = async () => new Map([[repository, project]]);
const search = `/search/issues?${new URLSearchParams({
  q: `is:pr is:open repo:${repository} review-requested:reviewer`,
  per_page: "100",
})}`;
const pending = `${base}/actions/runs/42/pending_deployments`;

function reply(body: unknown, date: string | null = detailDate) {
  return Response.json(body, date === null ? undefined : { headers: { Date: date } });
}

function routed(routes: Record<string, Response>): GitHubRead {
  return async (_config, _repository, path) => {
    if (!Object.hasOwn(routes, path)) throw new Error(`Unexpected GitHub read ${path}`);
    return routes[path].clone();
  };
}

function reviews(date: string | null) {
  const read = routed({
    [search]: reply(
      {
        total_count: 1,
        incomplete_results: false,
        items: [{ number: 23, pull_request: { html_url: pullItem } }],
      },
      date
    ),
    [`${base}/pulls/23`]: reply({
      number: 23,
      html_url: pullItem,
      state: "open",
      head: { sha: head },
      base: { sha: "b".repeat(40) },
      requested_reviewers: [{ login: "reviewer" }],
      requested_teams: [],
    }),
    [`${base}/issues/23/events?per_page=100`]: reply([
      { event: "review_requested", requested_reviewer: { login: "reviewer" }, created_at: arrived },
    ]),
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
