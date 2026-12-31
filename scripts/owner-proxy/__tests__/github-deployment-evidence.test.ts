import { afterEach, expect, test } from "bun:test";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import { verdictFor } from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, parseEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  base,
  date,
  environment,
  item,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  packets,
  pending,
  pinnedPreview,
  repo,
  runHead,
  workflow,
} from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const timestamp = "2026-12-01T00:24:00Z";
const approved = {
  ...originalRun,
  id: 41,
  run_number: 10,
  status: "completed",
  head_sha: olderHead,
  created_at: "2026-12-01T00:21:00Z",
};
const approvedLink = `${origin}/actions/runs/41#environment-5`;
const eventsPath = `${base}/actions/runs?${new URLSearchParams({ created: `>=${date}`, per_page: "100" })}`;
const reviewer = "fixture-approver";

function approvedRoutes(other?: Record<string, unknown>) {
  const table = routes();
  table[eventsPath] = {
    workflow_runs: [originalRun, approved, ...(other ? [other] : [])],
    total_count: other ? 3 : 2,
  };
  table[`${base}/actions/runs/41/approvals?per_page=100`] = [
    {
      state: "approved",
      environments: [environment],
      user: { id: 901, login: reviewer },
      submitted_at: timestamp,
    },
  ];
  Object.assign(table, jobProof(41, 851, olderHead, "completed"));
  return table;
}

test("a failed later pending-gate read leaves an earlier valid deployment available", async () => {
  const failed = { ...originalRun, id: 42, run_number: 11, head_sha: "f".repeat(40) };
  const table = {
    ...jobProof(40, 850, runHead),
    [`${base}/actions/runs?status=waiting&per_page=100`]: {
      workflow_runs: [originalRun, failed],
      total_count: 2,
    },
    [`${base}/actions/runs/40/pending_deployments`]: pending,
    [`${base}/actions/runs/42/pending_deployments`]: new Response(null, { status: 503 }),
  } as Record<string, unknown>;
  const read: GitHubRead = recordGitHubRead(async (_config, _repository, path) => {
    if (!Object.hasOwn(table, path)) throw new Error(`Unexpected GitHub request ${path}`);
    const value = table[path];
    return value instanceof Response ? value.clone() : Response.json(value);
  });
  const config = {
    owner: { github: "owner" },
    github: { deploy_repositories: [repo] },
  } as ProxyConfig;
  const source = createDeploymentSource(read, async () => new Map([[repo, "EXAMPLE"]]));
  const result = await source.readWaiting({ config, projects: ["EXAMPLE"], mode: () => "shadow" });
  expect(result).toMatchObject({
    ok: true,
    count: 1,
    items: [{ item: item.item, revision: { job_id: 850 } }],
  });
  expect(result).toHaveProperty(
    "partial.unread",
    expect.arrayContaining([expect.stringMatching(/42.*503/)])
  );
});

test("a malformed newer run attempt cannot hide an independent approved replacement", async () => {
  const { verdict } = await packets(
    approvedRoutes({ ...approved, id: 42, run_number: 11, run_attempt: null })
  );
  expect(verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    supersession: expect.arrayContaining([
      expect.objectContaining({
        item: approvedLink,
        confirmation: "approved",
        revision: expect.objectContaining({
          run_id: 41,
          run_attempt: 1,
          job_id: 851,
          environment_id: 5,
        }),
      }),
      expect.objectContaining({
        item: `${origin}/actions/runs/42#environment-5`,
        confirmation: "unknown",
        reason: expect.stringMatching(/attempt|metadata/),
      }),
    ]),
  });
});

test("the newer-approved decision retains its approver, decision time and exact run binding", async () => {
  const { verdict } = await packets(approvedRoutes());
  expect(verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    supersession: [
      expect.objectContaining({
        item: approvedLink,
        confirmation: "approved",
        revision: expect.objectContaining({
          run_id: 41,
          run_attempt: 1,
          job_id: 851,
          environment_id: 5,
        }),
        evidence: [
          expect.objectContaining({
            link: `https://api.github.com${base}/actions/runs/41/approvals?per_page=100`,
            quote: expect.stringMatching(new RegExp(`${reviewer}.*${timestamp}`)),
          }),
        ],
      }),
    ],
  });
});

test("approval without a decision timestamp records when GitHub was read", async () => {
  const table = approvedRoutes();
  table[`${base}/actions/runs/41/approvals?per_page=100`] = [
    { state: "approved", environments: [environment], user: { id: 901, login: reviewer } },
  ];
  const before = Date.now();
  const { verdict } = await packets(table);
  if (!("supersession" in verdict) || !Array.isArray(verdict.supersession))
    throw new Error("The verdict did not include its supersession record");
  const quote = verdict.supersession[0]?.evidence?.[0]?.quote ?? "";
  expect(quote).toContain(`${reviewer} (decision time unavailable, observed at `);
  const observed = Date.parse(/observed at ([^)]*)/.exec(quote)?.[1] ?? "");
  expect(observed).toBeGreaterThanOrEqual(before);
  expect(observed).toBeLessThanOrEqual(Date.now());
});

test("a deployment refusal records the exact job identified while gathering facts", () => {
  const reason = "Decision search could not be read: HTTP 503";
  const judgedJob = {
    workflow_file: workflow,
    environment_id: 5,
    environment: "sandbox",
    job_id: 850,
    job_name: job,
  };
  const sourceRevision = { run_id: 40, run_attempt: 1, environment_id: 5, head: runHead };
  const facts = {
    subject: item.item,
    evidence: [],
    cannotRead: reason,
    deploymentFacts: {
      subject: { item: item.item, revision: sourceRevision },
      judgedJob,
      preview: {
        status: "readable",
        artifact: "release-diff",
        link: item.item,
        text: pinnedPreview,
      },
      comparison: { status: "covered", evidence: [] },
      order: { status: "newest" },
    },
  };
  const verdict = verdictFor(
    "deployments",
    facts,
    { verdict: "cannot_judge", cannot_judge_reason: reason, evidence: [] },
    []
  );
  const row = newEntry({
    ...item,
    revision: sourceRevision,
    ...verdict,
    type: "verdict",
    state: "final",
    session: "fixture",
    actor: "fixture",
  });
  expect(parseEntry(JSON.parse(JSON.stringify(row)))).toMatchObject({
    verdict: "cannot_judge",
    revision: sourceRevision,
    judged_job: judgedJob,
  });
});
