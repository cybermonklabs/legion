import { expect, test } from "bun:test";
import {
  base,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  packets,
  pending,
  pinnedPreview,
  preview,
  prHead,
  reviewPatch,
  runHead,
  workflow,
  zip,
} from "./github-deployment-packet-fixture.ts";
import { addPriorMerge, comparison, routes } from "./github-deployment-packet-routes.ts";

test("does not credit a reviewed line removed by a later approved merge", async () => {
  const first = "d".repeat(40);
  const table = routes(zip(`base-commit: ${olderHead}\n${preview}`));
  const finalPatch = "@@ -1 +1 @@\n-reviewed\n+current";
  addPriorMerge(table, first, finalPatch);
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    act_text: expect.stringContaining("service.txt:1 +reviewed"),
  });
});

test("credits changes from both approved merges in one preview", async () => {
  const first = "d".repeat(40);
  const finalPatch = "@@ -1,1 +1,2 @@\n reviewed\n+current";
  const netPatch = "@@ -1 +1,2 @@\n-before\n+reviewed\n+current";
  const table = routes(zip(`base-commit: ${olderHead}\n${preview.replace(reviewPatch, netPatch)}`));
  addPriorMerge(table, first, finalPatch, netPatch);
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({ verdict: "act", action: "approve" });
  expect(verdict.evidence).toContainEqual({
    link: `${origin}/pull/5#pullrequestreview-78`,
    quote: "service.txt:1 -before",
  });
  expect(verdict.evidence).toContainEqual({
    link: `${origin}/pull/4#pullrequestreview-77`,
    quote: "service.txt:2 +current",
  });
});

test("uses the latest successful deployment of the exact workflow job and environment", async () => {
  const table = routes(zip(preview));
  const deployments = [
    { id: 12, run: 22, name: job, head: olderHead, completed: "2026-12-01T00:12:00Z" },
    { id: 10, run: 20, name: job, head: prHead, completed: "2026-12-01T00:10:00Z" },
    { id: 14, run: 24, name: "Deploy docs", head: prHead, completed: "2026-12-01T00:17:00Z" },
  ];
  table[`${base}/deployments?environment=sandbox&per_page=100`] = [
    { id: 15, sha: prHead, environment: "staging", created_at: "2026-12-01T00:00:00Z" },
    ...deployments.map(({ id, head }) => ({
      id,
      sha: head,
      environment: "sandbox",
      created_at: "2026-12-01T00:00:00Z",
    })),
  ];
  for (const { id, run, head, name, completed } of deployments) {
    table[`${base}/deployments/${id}/statuses?per_page=100`] = [
      {
        state: "success",
        environment: "sandbox",
        created_at: completed,
        creator: { login: "github-actions[bot]", type: "Bot" },
        log_url: `${origin}/actions/runs/${run}/job/${id + 900}`,
      },
    ];
    table[`${base}/actions/runs/${run}`] = {
      ...originalRun,
      id: run,
      run_number: id,
      head_sha: head,
      status: "completed",
      created_at: "2026-12-01T00:00:00Z",
    };
    table[`${base}/actions/jobs/${id + 900}`] = {
      id: id + 900,
      run_id: run,
      run_attempt: 1,
      head_sha: head,
      name,
      status: "completed",
      conclusion: "success",
      completed_at: completed,
    };
  }
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({ verdict: "act", action: "approve" });
  expect(verdict.evidence).toContainEqual({
    link: `${origin}/actions/runs/22/job/912`,
    quote: `Last successful deployment of Deploy service to sandbox: ${olderHead}`,
  });
});

test("refuses incomplete commit coverage even if GitHub returns the net file patch", async () => {
  const table = routes();
  table[`${base}/compare/${olderHead}...${runHead}?per_page=100`] = {
    ...comparison(olderHead, [{ sha: runHead, parents: [{ sha: olderHead }] }], reviewPatch),
    commits: [],
  };
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("complete commit comparison"),
  });
});

test("leaves a readable unmerged run to the owner when no clause applies", async () => {
  const table = routes(zip(preview));
  table[`${base}/branches/main`] = { name: "main", commit: { sha: olderHead } };
  table[`${base}/compare/${runHead}...${olderHead}?per_page=1`] = {
    status: "diverged",
    merge_base_commit: { sha: "1".repeat(40) },
  };
  table[`${base}/commits/${runHead}/pulls?per_page=100`] = [];
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: "rule with no clause",
  });
});

test.each([true, false])(
  "requires a proven range before a newer waiting run can replace an older one (pinned=%s)",
  async (pinned) => {
    const table = routes();
    const nextHead = "f".repeat(40);
    const next = {
      ...originalRun,
      id: 41,
      run_number: 10,
      head_sha: nextHead,
      created_at: "2026-12-01T00:21:00Z",
    };
    table[`${base}/branches/main`] = { name: "main", commit: { sha: nextHead } };
    table[`${base}/compare/${runHead}...${nextHead}?per_page=1`] = {
      status: "ahead",
      merge_base_commit: { sha: runHead },
    };
    table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
      total_count: 2,
      workflow_runs: [originalRun, next],
    };
    Object.assign(table, jobProof(41, 851, nextHead));
    table[`${base}/actions/runs/41`] = next;
    table[`${base}/actions/runs/41/pending_deployments`] = pending;
    table[`${base}/actions/runs/41/artifacts?name=release-diff&per_page=100`] = {
      total_count: 1,
      artifacts: [
        {
          id: 62,
          expired: false,
          name: "release-diff",
          workflow_run: { id: 41, head_sha: nextHead },
          created_at: "2026-12-01T00:22:00Z",
        },
      ],
    };
    table[`${base}/actions/artifacts/62/zip`] = zip(pinned ? pinnedPreview : preview);
    table[`${base}/deployments?environment=sandbox&per_page=100`] = [];
    table[`${base}/compare/${olderHead}...${nextHead}?per_page=100`] = comparison(
      olderHead,
      [
        { sha: runHead, parents: [{ sha: olderHead }] },
        { sha: nextHead, parents: [{ sha: runHead }] },
      ],
      reviewPatch
    );
    table[`${base}/commits/${nextHead}/pulls?per_page=100`] = [];
    table[`${base}/compare/${runHead}...${nextHead}?per_page=100`] = {
      ...comparison(runHead, [{ sha: nextHead, parents: [{ sha: runHead }] }], reviewPatch),
      files: [],
    };
    const { verdict } = await packets(table);
    if (pinned) {
      expect(verdict).toMatchObject({
        verdict: "act",
        action: "reject",
        depends_on: {
          item: `${origin}/actions/runs/41#environment-5`,
          revision: {
            run_id: 41,
            run_attempt: 1,
            head: nextHead,
            environment_id: 5,
            environment: "sandbox",
            workflow_file: workflow,
            job_id: 851,
            job_name: job,
          },
        },
      });
      expect(verdict.evidence).toContainEqual({
        link: `${origin}/actions/runs/41/artifacts/62`,
        quote: `Explicit preview base ${olderHead}`,
      });
    } else {
      expect(verdict).toMatchObject({
        verdict: "cannot_judge",
        cannot_judge_reason: expect.stringContaining(
          "no immutable preview base or confirmed successful deployment"
        ),
      });
      expect("depends_on" in verdict).toBe(false);
    }
  }
);
