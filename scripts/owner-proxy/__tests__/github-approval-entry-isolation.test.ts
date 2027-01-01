import { expect, test } from "bun:test";
import {
  base,
  environment,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  packets,
  pending,
} from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";

const approvals = `${base}/actions/runs/41/approvals?per_page=100`;
const approvalLink = `https://api.github.com${approvals}`;
const newerItem = `${origin}/actions/runs/41#environment-5`;
const newer = {
  ...originalRun,
  id: 41,
  run_number: 10,
  status: "completed",
  head_sha: olderHead,
  created_at: "2026-12-01T00:21:00Z",
};
const approved = {
  state: "approved",
  user: { login: "reviewer", id: 42 },
  comment: "Approved",
  environments: [environment],
};

function approvalRoutes(history: unknown, attempt = 1) {
  const table = routes();
  table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
    total_count: 2,
    workflow_runs: [originalRun, { ...newer, run_attempt: attempt }],
  };
  table[approvals] = history;
  Object.assign(table, jobProof(41, 851, olderHead, "completed"));
  if (attempt !== 1) {
    delete table[`${base}/actions/runs/41/attempts/1/jobs?per_page=100`];
    table[`${base}/actions/runs/41/attempts/${attempt}/jobs?per_page=100`] = {
      total_count: 1,
      jobs: [
        {
          id: 851,
          run_id: 41,
          run_attempt: attempt,
          head_sha: olderHead,
          name: job,
          status: "completed",
        },
      ],
    };
  }
  return table;
}

test.each([
  ["in another review", [approved, { ...approved, environments: [{ id: 6 }] }]],
  ["in the same review", [{ ...approved, environments: [environment, { id: 6 }] }]],
  [
    "with an invalid decision",
    [approved, { ...approved, state: null, environments: [{ id: 6, name: "production" }] }],
  ],
])(
  "rejects the older run and reports the malformed approval for environment 6 %s",
  async (_label, history) => {
    const { facts, rawFacts, verdict } = await packets(approvalRoutes(history));
    const diagnostic = expect.stringContaining("environment 6");
    expect(verdict).toMatchObject({
      verdict: "act",
      action: "reject",
      act_text: expect.stringContaining(newerItem),
    });
    expect(facts.deploymentFacts.order).toMatchObject({
      status: "newer",
      replacement: {
        item: newerItem,
        revision: { run_id: 41, run_attempt: 1, environment_id: 5, job_id: 851 },
        confirmation: "approved",
        evidence: [
          {
            link: approvalLink,
            quote: expect.stringContaining("run 41, attempt 1, environment 5"),
          },
        ],
      },
      unread: [diagnostic],
    });
    expect(JSON.parse(rawFacts).facts.readErrors).toContainEqual(diagnostic);
  }
);

test.each([
  ["a malformed review entry", null, "invalid deployment review"],
  ["a missing environment list", { ...approved, environments: null }, "review environments"],
  [
    "an unreadable environment ID",
    { ...approved, environments: [{ id: "6", name: "production" }] },
    "invalid deployment environment",
  ],
  [
    "a missing target name",
    { ...approved, environments: [environment, { id: 5 }] },
    "invalid deployment environment",
  ],
  [
    "a mismatched target name",
    { ...approved, environments: [{ id: 5, name: "production" }] },
    "environment name",
  ],
  ["an invalid target decision", { ...approved, state: null }, "approval decision"],
] as const)("leaves the order unknown with %s", async (_label, malformed, reason) => {
  const { facts, rawFacts, verdict } = await packets(approvalRoutes([approved, malformed]));
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "unknown",
    candidates: [{ item: newerItem, reason: expect.stringContaining(reason) }],
  });
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining(reason),
  });
  expect(JSON.parse(rawFacts).facts.readErrors).toContainEqual(expect.stringContaining(reason));
});

test("keeps conflicting target decisions across approval pages ambiguous", async () => {
  const table = approvalRoutes(
    Response.json([approved], {
      headers: { link: `<${approvalLink}&page=2>; rel="next"` },
    })
  );
  table[`${approvals}&page=2`] = [{ ...approved, state: "rejected" }];
  const { facts, verdict } = await packets(table);
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "unknown",
    candidates: [{ item: newerItem }],
  });
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("conflicting approval decisions"),
  });
});

test("a run-level approval cannot prove a replacement on a later attempt", async () => {
  const { facts, verdict } = await packets(approvalRoutes([approved], 2));
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "unknown",
    candidates: [{ item: newerItem, revision: { run_attempt: 2, job_id: 851 } }],
  });
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("did not bind approval to the newer run attempt"),
  });
});

test("keeps the older run newest when a malformed review names only environment 6", async () => {
  const table = approvalRoutes([{ ...approved, environments: [{ id: 6 }] }]);
  delete table[`${base}/deployments?sha=${olderHead}&environment=sandbox&per_page=100`];
  const { facts, rawFacts, verdict } = await packets(table);
  const diagnostic = expect.stringContaining("environment 6");
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "newest",
    unread: [diagnostic],
  });
  expect(verdict).toMatchObject({ verdict: "act", action: "approve" });
  expect(JSON.parse(rawFacts).facts.readErrors).toContainEqual(diagnostic);
});

function waitingReplacementRoutes() {
  const table = routes();
  table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
    total_count: 2,
    workflow_runs: [originalRun, { ...newer, status: "waiting" }],
  };
  table[`${base}/actions/runs/41/pending_deployments`] = pending;
  Object.assign(table, jobProof(41, 851, olderHead));
  return table;
}

test("keeps a readable waiting replacement beside a malformed pending environment", async () => {
  const table = waitingReplacementRoutes();
  table[`${base}/actions/runs/41/pending_deployments`] = [
    { environment: { id: 6 }, reviewers: [] },
    { ...pending[0], current_user_can_approve: false },
  ];
  const { facts, rawFacts } = await packets(table);
  const diagnostic = expect.stringContaining("pending environment 6");
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "newer",
    replacement: { item: newerItem, confirmation: "unconfirmed" },
    unread: [diagnostic],
  });
  expect(JSON.parse(rawFacts).facts.readErrors).toContainEqual(diagnostic);
});

test("includes an unreadable replacement preview in the packet read failures", async () => {
  const table = waitingReplacementRoutes();
  const artifacts = `${base}/actions/runs/41/artifacts?name=release-diff&per_page=100`;
  table[artifacts] = {
    total_count: 1,
    artifacts: [{ name: null }],
  };
  const { facts, rawFacts } = await packets(table);
  const diagnostic = expect.stringContaining(
    `${artifacts}: did not identify a candidate artifact name`
  );
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "newer",
    replacement: { item: newerItem, confirmation: "unconfirmed", reason: diagnostic },
    unread: [diagnostic],
  });
  expect(JSON.parse(rawFacts).facts.readErrors).toContainEqual(diagnostic);
});
