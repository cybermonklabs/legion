import { expect, test } from "bun:test";
import {
  createGitHubFollow,
  type GitHubFollow,
} from "../../../skills/owner-proxy/scripts/kinds/follow/github.ts";
import { AgentGitHub } from "../../../skills/owner-proxy/scripts/kinds/follow/github-agent.ts";
import type { CommandResult } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const config = {
  owner: { github: "owner", email: "owner@example.test" },
  github: { orgs: ["example"], teams: [], deploy_repositories: ["example/deploy"] },
  projects: {},
  kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "shadow" },
} as Partial<ProxyConfig> as ProxyConfig;
const repository = "example/deploy";
const runPath = "/repos/example/deploy/actions/runs/42";
const pendingPath = `${runPath}/pending_deployments`;
const historyPath = `${runPath}/approvals?per_page=100`;
const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const arrived = "2026-03-02T19:50:00.000Z";
const lower = "2026-03-02T20:00:00.125Z";
const upper = "2026-03-02T20:04:00.875Z";
const auditAt = "2026-03-02T20:01:36.384Z";
const environment = { id: 8, name: "production" };
const entry = {
  kind: "deployments",
  item: "https://github.com/example/deploy/actions/runs/42#environment-8",
  project: "EXAMPLE",
  revision: {
    run_id: 42,
    run_attempt: 2,
    environment_id: 8,
    environment: "production",
    head,
  },
  arrived,
};
const priorReview = {
  state: "approved",
  environments: [environment],
  user: { login: "Release-Reviewer", id: 16 },
  comment: "Looks good.\n proceed.",
};
const auditRow = {
  action: "workflows.approve_workflow_job",
  actor: "release-reviewer",
  repo: "example/deploy",
  workflow_run_id: 42,
  "@timestamp": 1772481696384,
  _document_id: "audit-event",
};
function auditResponse(...pages: (readonly unknown[])[]): CommandResult {
  return { code: 0, stdout: JSON.stringify(pages), stderr: "", timedOut: false };
}

function fixture(audit?: CommandResult) {
  let clock = arrived;
  let runReads = 0;
  const state = {
    waiting: true,
    invalidPending: [] as unknown[],
    history: [priorReview],
    finalRun: { run_attempt: 2, head_sha: head },
  };
  const auditCalls: { url: URL; repository?: string }[] = [];
  const adapter = createGitHubFollow(
    async (_config, repo, path) => {
      expect(repo).toBe(repository);
      if (path === runPath) {
        const last = ++runReads % 2 === 0;
        if (last) clock = "2026-03-02T20:06:00.000Z";
        return Response.json({
          id: 42,
          run_number: 18,
          workflow_id: 7,
          path: ".github/workflows/deploy.yml",
          created_at: arrived,
          run_started_at: arrived,
          status: state.waiting ? "waiting" : "in_progress",
          ...(last ? state.finalRun : { run_attempt: 2, head_sha: head }),
        });
      }
      if (path === historyPath) {
        clock = state.waiting ? lower : upper;
        return Response.json(state.history);
      }
      if (path === pendingPath) {
        clock = state.waiting ? "2026-03-02T20:00:08.000Z" : "2026-03-02T20:04:08.000Z";
        return Response.json([
          ...state.invalidPending,
          ...(state.waiting
            ? [
                {
                  environment,
                  current_user_can_approve: true,
                  reviewers: [{ type: "User", reviewer: { id: 123, login: "owner" } }],
                },
              ]
            : []),
        ]);
      }
      throw new Error(`Unexpected GitHub read: ${path}`);
    },
    async (cmd, options) => {
      const endpoint = cmd.find((arg) => arg.startsWith("orgs/"));
      if (cmd[0] !== "gh" || cmd[1] !== "api" || !endpoint || !audit)
        throw new Error(`Unexpected command: ${cmd.join(" ")}`);
      expect(cmd).toContain("GET");
      expect(cmd).toContain("--paginate");
      expect(cmd).toContain("--slurp");
      auditCalls.push({
        url: new URL(endpoint, "https://api.github.com/"),
        repository: options.env?.GH_REPO,
      });
      return audit;
    },
    () => new Date(clock),
    async () => new Map([[repository, "EXAMPLE"]])
  );
  return { adapter, auditCalls, state };
}

async function pending(adapter: GitHubFollow) {
  const result = await adapter.probeDeploymentDecision(entry, config);
  expect(result.state).toBe("pending");
  if (result.state !== "pending") throw new Error("Expected pending observation");
  expect(result.observation.at).toBe(lower);
  expect(result.observation.read_at).toBe("2026-03-02T20:00:08.000Z");
  expect(result.observation.receipt).toBe(`https://api.github.com${pendingPath}`);
  return result.observation;
}

test.each([9, 8])(
  "an unreadable pending environment %s only blocks its own decision",
  async (id) => {
    const { adapter, state } = fixture();
    state.invalidPending = [{ environment: { id } }];
    const result = await adapter.probeDeploymentDecision(entry, config);
    expect(result).toMatchObject(
      id === 8
        ? { state: "unknown", reason: expect.stringContaining("invalid deployment environment") }
        : { state: "pending" }
    );
  }
);

test.each([
  { name: "with a document ID", documentId: "event?a/b", suffix: "#event%3Fa%2Fb" },
  { name: "without a document ID", documentId: undefined, suffix: "" },
])("finds the unique audit time of a repeat approval $name", async ({ documentId, suffix }) => {
  const { adapter, auditCalls, state } = fixture(
    auditResponse(
      [
        { ...auditRow, workflow_run_id: 43 },
        { ...auditRow, actor: "someone-else" },
        { ...auditRow, action: "workflows.reject_workflow_job" },
        { ...auditRow, repo: "example/other" },
        { ...auditRow, "@timestamp": 1772481600124 },
      ],
      [{ ...auditRow, _document_id: documentId }]
    )
  );
  const observation = await pending(adapter);
  state.waiting = false;
  state.history.push({ ...priorReview });
  const result = await adapter.probeDeploymentDecision(entry, config, observation);
  const query = auditCalls[0]?.url;
  expect(auditCalls).toHaveLength(1);
  expect(auditCalls[0]?.repository).toBe(repository);
  expect(query?.pathname).toBe("/orgs/example/audit-log");
  expect(query?.searchParams.get("phrase")).toBe(
    "repo:example/deploy action:workflows.approve_workflow_job created:2026-03-02T20:00:00Z..2026-03-02T20:04:01Z"
  );
  expect(result).toEqual({
    state: "decided",
    decision: {
      kind: "deployments",
      item: entry.item,
      project: "EXAMPLE",
      revision: entry.revision,
      at: auditAt,
      outcome: "approved",
      receipt: "https://github.com/example/deploy/actions/runs/42/attempts/2#environment-8",
      reviewer: "Release-Reviewer",
      body: "Looks good.\n proceed.",
      audit_receipt: `${query?.href}${suffix}`,
    },
  });
});

test("uses observed bounds when the organization refuses the audit read", async () => {
  const { adapter, auditCalls, state } = fixture({
    code: 1,
    stdout: "",
    stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
    timedOut: false,
  });
  const observation = await pending(adapter);
  state.waiting = false;
  state.history.push({ ...priorReview, state: "rejected", comment: "Different result" });
  const result = await adapter.probeDeploymentDecision(entry, config, observation);
  expect(auditCalls[0]?.url.searchParams.get("phrase")).toContain(
    "action:workflows.reject_workflow_job"
  );
  expect(result).toMatchObject({
    state: "decided",
    audit: { scope: "example/deploy", status: 403 },
    decision: {
      at: lower,
      outcome: "rejected",
      interval: {
        lower,
        upper,
        pending_read_at: "2026-03-02T20:00:08.000Z",
        reviewed_read_at: upper,
        pending_receipt:
          "https://api.github.com/repos/example/deploy/actions/runs/42/pending_deployments",
        reviewed_receipt:
          "https://api.github.com/repos/example/deploy/actions/runs/42/approvals?per_page=100",
      },
    },
  });
});

test.each([
  { name: "empty", rows: [] },
  { name: "ambiguous", rows: [auditRow, auditRow] },
  { name: "unrelated", rows: [{ ...auditRow, workflow_run_id: 43 }] },
])("keeps the measured interval when the audit response is $name", async ({ rows }) => {
  const { adapter, state } = fixture(auditResponse(rows));
  const observation = await pending(adapter);
  state.waiting = false;
  state.history.push({ ...priorReview });
  const result = await adapter.probeDeploymentDecision(entry, config, observation);
  expect(result).toMatchObject({
    state: "decided",
    decision: { at: lower, interval: { lower, upper } },
  });
  if (result.state === "decided") expect(result.decision.audit_receipt).toBeUndefined();
});

test("cannot reuse a review already present while this attempt was pending", async () => {
  const { adapter, auditCalls, state } = fixture(auditResponse([auditRow]));
  const observation = await pending(adapter);
  state.waiting = false;
  expect(await adapter.probeDeploymentDecision(entry, config, observation)).toMatchObject({
    state: "unknown",
  });
  expect(auditCalls).toEqual([]);
});

test.each([
  { run_attempt: 3, head_sha: head },
  { run_attempt: 2, head_sha: "b".repeat(40) },
])("refuses to join history when the attempt or head moves during the reads (%j)", async (run) => {
  const { adapter, auditCalls, state } = fixture(auditResponse([auditRow]));
  const observation = await pending(adapter);
  state.waiting = false;
  state.history.push({ ...priorReview });
  state.finalRun = run;
  expect(await adapter.probeDeploymentDecision(entry, config, observation)).toMatchObject({
    state: "unknown",
    reason: expect.stringMatching(/attempt|head/),
  });
  expect(auditCalls).toEqual([]);
});

test("uses the target repository credential for the agent identity read and POST", async () => {
  const agent = new AgentGitHub(repository, "owner", async (cmd, options) => {
    const scoped = options.env?.GH_REPO === repository;
    const isGraphQL = cmd[2] === "graphql";
    const body = isGraphQL
      ? {
          data: {
            viewer: { login: scoped ? "deployment-agent[bot]" : "owner" },
            repository: { nameWithOwner: repository, viewerPermission: "WRITE" },
          },
        }
      : { scoped };
    return { code: 0, stdout: JSON.stringify(body), stderr: "", timedOut: false };
  });
  expect(await agent.writer("actions")).toBe("deployment-agent[bot]");
  expect(await agent.post("/actions/jobs/55/rerun")).toEqual({ scoped: true });
});
