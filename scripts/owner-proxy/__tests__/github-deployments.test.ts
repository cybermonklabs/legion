import { afterEach, expect, test } from "bun:test";
import { deploymentVerdict } from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repo = "example/service";
const base = `/repos/${repo}`;
const origin = `https://github.com/${repo}`;
const head = "a".repeat(40);
const older = `${origin}/actions/runs/41#environment-8`;
const newer = `${origin}/actions/runs/42#environment-8`;
const gateTime = "2026-12-01T00:19:00Z";
const observedTime = "2026-12-01T00:21:00.000Z";
const patch =
  "diff --git a/service.txt b/service.txt\n--- a/service.txt\n+++ b/service.txt\n@@ -1 +1 @@\n-before\n+after\n";
const newerRevision = { run_id: 42, run_attempt: 1, environment_id: 8, environment: "test", head };
const config = {
  owner: { github: "example-owner" },
  github: { deploy_repositories: [repo, "example/disabled"] },
} as ProxyConfig;

function github(routes: Record<string, unknown>): GitHubRead {
  return recordGitHubRead(async (_config, repository, path) => {
    expect(repository).toBe(repo);
    const route = routes[path];
    if (route === undefined) throw new Error(`Unexpected GitHub request ${path}`);
    return route instanceof Response ? route : Response.json(route);
  });
}

function pending(id: number, name: string, login: string, type = "User") {
  return {
    environment: { id, node_id: `EN_${id}`, name, url: `${base}/environments/${name}` },
    wait_timer: 0,
    wait_timer_started_at: null,
    current_user_can_approve: type === "User" && login === "Example-Owner",
    reviewers: [{ type, reviewer: { id: 27, ...(type === "Team" ? { slug: login } : { login }) } }],
  };
}

test("lists each owner-reviewed environment at its gate time and binds only jobs proven by GitHub", async () => {
  const source = createDeploymentSource(
    github({
      [`${base}/actions/runs?status=waiting&per_page=100`]: {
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
            created_at: "2026-12-01T00:00:00Z",
            updated_at: "2026-12-01T00:34:00Z",
          },
        ],
      },
      [`${base}/actions/runs/42/pending_deployments`]: [
        pending(8, "test", "Example-Owner"),
        pending(9, "stage", "Example-Owner"),
        pending(10, "ignored", "someone"),
        pending(11, "team", "Example-Owner", "Team"),
      ],
      [`${base}/deployments?sha=${head}&environment=test&per_page=100`]: [
        { id: 302, environment: "test", sha: head, created_at: gateTime },
      ],
      [`${base}/deployments/302/statuses?per_page=100`]: [
        {
          id: 3,
          state: "waiting",
          environment: "test",
          created_at: gateTime,
          creator: { login: "github-actions[bot]", type: "Bot" },
          log_url: `${origin}/actions/runs/42/job/822`,
        },
      ],
      [`${base}/deployments?sha=${head}&environment=stage&per_page=100`]: [
        { id: 303, environment: "stage", sha: head, created_at: gateTime },
      ],
      [`${base}/deployments/303/statuses?per_page=100`]: [
        {
          id: 4,
          state: "waiting",
          environment: "stage",
          created_at: gateTime,
          creator: { login: "another-user", type: "User" },
          log_url: `${origin}/actions/runs/42/job/822`,
        },
      ],
      [`${base}/actions/runs/42/attempts/1/jobs?per_page=100`]: {
        total_count: 2,
        jobs: [
          {
            id: 822,
            run_id: 42,
            run_attempt: 1,
            head_sha: head,
            name: "Deploy",
            status: "waiting",
          },
          {
            id: 823,
            run_id: 42,
            run_attempt: 1,
            head_sha: head,
            name: "Build",
            status: "completed",
          },
        ],
      },
    }),
    async () =>
      new Map([
        [repo, "EXAMPLE"],
        ["example/disabled", "DISABLED"],
      ]),
    () => new Date(observedTime)
  );
  expect<unknown>(
    await source.readWaiting({ config, projects: ["EXAMPLE"], mode: () => "shadow" })
  ).toEqual({
    ok: true,
    count: 2,
    items: [
      {
        item: newer,
        project: "EXAMPLE",
        arrived: gateTime,
        source_observed_at: "2026-12-31T12:00:00.000Z",
        revision: {
          ...newerRevision,
          workflow_file: ".github/workflows/test.yml",
          job_id: 822,
          job_name: "Deploy",
        },
      },
      {
        item: `${origin}/actions/runs/42#environment-9`,
        project: "EXAMPLE",
        arrived: null,
        source_observed_at: "2026-12-31T12:00:00.000Z",
        observed_at: observedTime,
        observation_source: "/actions/runs/42/pending_deployments",
        revision: { ...newerRevision, environment_id: 9, environment: "stage" },
      },
    ],
  });
});

const facts = {
  subject: { item: older, revision: { ...newerRevision, run_id: 41 } },
  preview: { status: "readable", artifact: "preview", link: older, text: patch },
  comparison: {
    status: "covered",
    evidence: [{ link: `${origin}/pull/4`, quote: "service.txt:1 +after" }],
  },
  order: { status: "newest" },
} as const;

test("approves the newest eligible run using reviewed lines as evidence", async () => {
  expect(deploymentVerdict(facts)).toMatchObject({
    verdict: "act",
    action: "approve",
    evidence: [{ link: `${origin}/pull/4`, quote: "service.txt:1 +after" }],
  });
});

test("binds an older run's rejection to confirmation of the newer waiting gate", async () => {
  expect(
    deploymentVerdict({
      ...facts,
      order: {
        status: "newer",
        replacement: { item: newer, revision: newerRevision, confirmation: "waiting" },
      },
    })
  ).toMatchObject({
    verdict: "act",
    action: "reject",
    depends_on: { item: newer, revision: newerRevision },
  });
});

test("rejects an older run replaced by an approved newer gate without a new dependency", async () => {
  const result = deploymentVerdict({
    ...facts,
    order: {
      status: "newer",
      replacement: { item: newer, revision: newerRevision, confirmation: "approved" },
    },
  });
  expect(result).toMatchObject({ verdict: "act", action: "reject" });
  expect("depends_on" in result).toBe(false);
  expect(result.evidence.some(({ link }) => link === newer)).toBe(true);
});

test("rejects a concrete preview line outside reviewed coverage", async () => {
  const evidence = [{ link: older, quote: "service.txt:9 +unexpected" }];
  expect(
    deploymentVerdict({ ...facts, comparison: { status: "unreviewed", evidence } })
  ).toMatchObject({
    verdict: "act",
    action: "reject",
    evidence,
    act_text: expect.stringContaining("service.txt:9 +unexpected"),
  });
});

test("cannot judge a missing preview even when a newer approval exists", async () => {
  expect(
    deploymentVerdict({
      ...facts,
      preview: {
        status: "unreadable",
        artifact: "preview",
        link: older,
        reason: "artifact is missing",
      },
      order: {
        status: "newer",
        replacement: { item: newer, revision: newerRevision, confirmation: "approved" },
      },
    })
  ).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("unreadable preview"),
  });
});

test("records a readable, unmerged run separately from an unreadable preview", async () => {
  expect(
    deploymentVerdict({ ...facts, comparison: { status: "not_merged", evidence: [] } })
  ).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: "rule with no clause",
  });
});

test("reports unreadable replacement order for an unmerged run", () => {
  expect(
    deploymentVerdict({
      ...facts,
      comparison: { status: "not_merged", evidence: [] },
      order: { status: "unknown", reason: "could not read newer runs" },
    })
  ).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: "could not read newer runs",
  });
});

test("an incomplete older comparison still allows rejection when a newer gate is confirmed", async () => {
  expect(
    deploymentVerdict({
      ...facts,
      comparison: {
        status: "incomplete",
        evidence: [],
        reason: "pull request file patch is truncated",
      },
      order: {
        status: "newer",
        replacement: { item: newer, revision: newerRevision, confirmation: "approved" },
      },
    })
  ).toMatchObject({
    verdict: "act",
    action: "reject",
    evidence: [{ link: newer, quote: "The newer run is approved" }],
  });
});

test("an incomplete older comparison names the exact waiting run without directing rejection", () => {
  const verdict = deploymentVerdict({
    ...facts,
    comparison: {
      status: "incomplete",
      evidence: [],
      reason: "pull request file patch is truncated",
    },
    order: {
      status: "newer",
      replacement: { item: newer, revision: newerRevision, confirmation: "waiting" },
    },
  });
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: "pull request file patch is truncated",
    evidence: expect.arrayContaining([
      { link: newer, quote: expect.stringContaining("confirmed approved") },
    ]),
  });
  expect("depends_on" in verdict).toBe(false);
});
