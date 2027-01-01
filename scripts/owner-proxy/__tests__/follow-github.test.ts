import { expect, test } from "bun:test";
import { createGitHubFollow } from "../../../skills/owner-proxy/scripts/kinds/follow/github.ts";
import type { FollowDue } from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import { prepareFollowWork } from "../../../skills/owner-proxy/scripts/kinds/follow/wake.ts";
import { dueFields } from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const config = {
  owner: { github: "reviewer", email: "reviewer@example.test" },
  github: { orgs: ["example"], teams: [], deploy_repositories: ["example/deploy"] },
  projects: {},
  kinds: {
    approvals: "off",
    questions: "off",
    code_owner_reviews: "shadow",
    deployments: "shadow",
  },
  due: {
    approval: 14_400_000,
    answer: 14_400_000,
    code_owner_review: 21_600_000,
    deployment: 7_200_000,
  },
} as Partial<ProxyConfig> as ProxyConfig;
const arrived = "2026-03-02T19:00:00Z";
const decided = "2026-03-02T20:00:00Z";
const completed = "2026-03-02T20:05:00Z";
const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
const otherHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
const pull = "https://github.com/example/deploy/pull/9";
const runUrl = "https://github.com/example/deploy/actions/runs/42";
const jobUrl = "https://github.com/example/deploy/actions/runs/42/job/55";
const runPath = "/repos/example/deploy/actions/runs/42";
const jobsPath = "/repos/example/deploy/actions/runs/42/attempts/1/jobs?per_page=100";
const commitCommentsPath = `/repos/example/deploy/commits/${head}/comments`;

function fixture(
  responses: Record<string, unknown>,
  commands?: (cmd: string[]) => string | undefined,
  aliases: string | readonly string[] = "EXAMPLE"
) {
  return createGitHubFollow(
    async (_config, repo, path) => {
      expect(repo).toBe("example/deploy");
      if (!(path in responses)) throw new Error(`Unexpected GitHub read: ${path}`);
      const response = responses[path];
      return response instanceof Response ? response.clone() : Response.json(response);
    },
    async (cmd, { beforeSpawn }) => {
      await beforeSpawn?.();
      const stdout = commands?.(cmd);
      if (stdout === undefined) throw new Error(`Unexpected gh command: ${cmd.join(" ")}`);
      return { stdout, stderr: "", code: 0, timedOut: false };
    },
    undefined,
    async () => new Map([["example/deploy", aliases]])
  );
}

function review(id: number, login: string, commit: string, state: string) {
  return {
    id,
    user: { login },
    body: "Review text",
    state,
    commit_id: commit,
    submitted_at: decided,
    html_url: `https://github.com/example/deploy/pull/9#pullrequestreview-${id}`,
  };
}

test("finds an eligible request for changes at the observed head and follows the author's reply", async () => {
  const adapter = fixture({
    "/repos/example/deploy/pulls/9/reviews?per_page=100": [
      review(60, "reviewer", head, "CHANGES_REQUESTED"),
      review(61, "reviewer", otherHead, "APPROVED"),
      review(62, "bystander", head, "APPROVED"),
    ],
    "/repos/example/deploy/pulls/9": {
      number: 9,
      head: { sha: head },
      user: { login: "author" },
      merged_at: null,
      closed_at: null,
    },
    "/repos/example/deploy/issues/9/comments?per_page=100": [
      { id: 70, user: { login: "bystander" }, created_at: "2026-03-02T20:04:00Z", body: "FYI" },
      { id: 71, user: { login: "author" }, created_at: completed, body: "I can make that change." },
    ],
  });
  const [decision] = await adapter.discoverGitHubReviews(
    {
      kind: "code_owner_reviews",
      item: pull,
      project: "EXAMPLE",
      revision: head,
      arrived,
    },
    config
  );
  expect(decision).toEqual({
    kind: "code_owner_reviews",
    item: "https://github.com/example/deploy/pull/9",
    project: "EXAMPLE",
    revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    at: "2026-03-02T20:00:00Z",
    outcome: "changes_requested",
    receipt: "https://github.com/example/deploy/pull/9#pullrequestreview-60",
  });
  if (!decision) throw new Error("Missing decision");
  expect(
    await adapter.inspectGitHub(
      {
        decision,
        step: "review_changes",
        since: decided,
        due: "2026-03-03T02:00:00Z",
        stalls: 0,
      },
      "follow-27",
      config
    )
  ).toEqual({
    progress: {
      at: "2026-03-02T20:05:00Z",
      ref: "https://github.com/example/deploy/pull/9#issuecomment-71",
    },
  });
});

const deploymentDue: FollowDue = {
  decision: {
    kind: "deployments",
    item: `${runUrl}#environment-8`,
    project: "EXAMPLE",
    revision: {
      run_id: 42,
      run_attempt: 1,
      environment_id: 8,
      environment: "production",
      head,
      job_id: 55,
      job_name: "Deploy",
    },
    at: decided,
    outcome: "approved",
    receipt: `${runUrl}#environment-8`,
  },
  step: "deployment_success",
  since: decided,
  due: "2026-03-02T22:00:00Z",
  stalls: 0,
};

function run(runAttempt: number, status: string, conclusion: string | null = null) {
  return {
    id: 42,
    run_attempt: runAttempt,
    run_number: 18,
    head_sha: head,
    workflow_id: 7,
    path: ".github/workflows/deploy.yml",
    actor: { login: "deployer" },
    triggering_actor: { login: "deployer" },
    created_at: arrived,
    run_started_at: arrived,
    status,
    conclusion,
  };
}

function job(id: number, attempt: number, conclusion: string | null) {
  return {
    id,
    run_id: 42,
    run_attempt: attempt,
    head_sha: head,
    name: "Deploy",
    status: conclusion ? "completed" : "in_progress",
    conclusion,
    started_at: decided,
    completed_at: conclusion ? completed : null,
  };
}

function identity(
  cmd: string[],
  login: string,
  viewerPermission: string | null = "WRITE",
  nameWithOwner = "example/deploy"
) {
  if (cmd[2] !== "graphql" || !cmd.includes("owner=example") || !cmd.includes("name=deploy"))
    return;
  return JSON.stringify({
    data: {
      viewer: { login },
      repository: { nameWithOwner, viewerPermission },
    },
  });
}

test("restarts only the failed deployment job under the checked session login and keeps its attempt receipt", async () => {
  const posts: string[][] = [];
  const responses = {
    [runPath]: run(1, "completed", "failure"),
    [jobsPath]: { total_count: 1, jobs: [job(55, 1, "failure")] },
  };
  const adapter = fixture(responses, (cmd) => {
    if (!cmd.includes("POST")) return identity(cmd, "deployment-agent[bot]", null);
    posts.push(cmd);
    responses[runPath] = {
      ...run(2, "queued"),
      triggering_actor: { login: "deployment-agent[bot]" },
    };
    return "";
  });
  const inspection = await adapter.inspectGitHub(deploymentDue, "follow-27", config);
  expect(inspection.cause).toEqual({
    reason: "failed_job",
    evidence: "https://github.com/example/deploy/actions/runs/42/job/55",
  });
  expect(inspection.action?.type).toBe("restart");
  expect(posts).toEqual([]);
  expect(await inspection.action?.send("follow-27")).toBe(
    "https://github.com/example/deploy/actions/runs/42/attempts/2"
  );
  expect(posts).toEqual([
    [
      "gh",
      "api",
      "--hostname",
      "github.com",
      "--method",
      "POST",
      "repos/example/deploy/actions/jobs/55/rerun",
    ],
  ]);
});

test.each([
  { login: "unscoped-human", repository: "example/deploy" },
  { login: "foreign-app[bot]", repository: "example/unrelated" },
])("a null role grants no write path to $login for $repository", async ({ login, repository }) => {
  const adapter = fixture(
    {
      [runPath]: run(1, "completed", "failure"),
      [jobsPath]: { total_count: 1, jobs: [job(55, 1, "failure")] },
      [`${commitCommentsPath}?per_page=100`]: [],
    },
    (cmd) => identity(cmd, login, null, repository)
  );
  const result = await adapter.inspectGitHub(deploymentDue, "follow-27", config);
  expect(result.cause?.reason).toBe("failed_job");
  expect(result.action).toBeUndefined();
});

test.each([
  ["in_progress", null],
  ["completed", "failure"],
] as const)(
  "a deployment approval with a %s job does not complete follow-through",
  async (status, conclusion) => {
    const adapter = fixture({
      [runPath]: run(1, status, conclusion),
      [jobsPath]: { total_count: 1, jobs: [job(55, 1, conclusion)] },
    });
    expect(await adapter.inspectGitHub(deploymentDue, "follow-27", config, true)).toEqual({});
  }
);

test("the original rejected run is not its own successor", async () => {
  const adapter = fixture({
    [runPath]: { ...run(1, "completed", "failure"), pull_requests: [] },
    [`${commitCommentsPath}?per_page=100`]: [],
    "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
      { total_count: 0, workflow_runs: [] },
  });
  const due: FollowDue = {
    ...deploymentDue,
    step: "replacement_or_reply",
    decision: { ...deploymentDue.decision, outcome: "rejected" },
  };
  expect((await adapter.inspectGitHub(due, "follow-27", config, true)).progress).toBeUndefined();
});

test("an overdue approved deployment without a pull request reminds the run owner on its commit", async () => {
  const adapter = fixture(
    {
      [runPath]: { ...run(1, "in_progress"), pull_requests: [] },
      [jobsPath]: { total_count: 1, jobs: [job(55, 1, null)] },
      [`${commitCommentsPath}?per_page=100`]: [],
    },
    (cmd) => identity(cmd, "agent")
  );
  const inspection = await adapter.inspectGitHub(deploymentDue, "follow-27", config);
  expect(inspection.action?.target).toBe(
    `https://github.com/example/deploy/commit/${head} @deployer`
  );
});

test.each(["receipt", "pull reply", "commit reply", "unreadable pull", "unreadable workflow"])(
  "a rejected deployment preserves cross-thread GitHub evidence after pull requests are linked (%s)",
  async (kind) => {
    const related = (number: number) => ({
      number,
      base: { repo: { url: "https://api.github.com/repos/example/deploy" } },
    });
    const ownerReply = {
      id: 74,
      user: { login: "deployer" },
      created_at: completed,
      body: `I will check ${runUrl}#environment-8`,
    };
    const adapter = fixture(
      {
        [runPath]: {
          ...run(1, "completed", "failure"),
          pull_requests: kind === "pull reply" ? [related(9), related(10)] : [related(9)],
        },
        [`${commitCommentsPath}?per_page=100`]: [
          {
            id: 73,
            commit_id: head,
            user: { login: "agent" },
            created_at: completed,
            body: `@deployer Could you share the next step for [this deployment](${runUrl}#environment-8)?\n\n<!-- follow-27 -->`,
          },
          ...(kind === "commit reply" ? [{ ...ownerReply, commit_id: head }] : []),
        ],
        "/repos/example/deploy/pulls/9": { number: 9, user: { login: "deployer" } },
        "/repos/example/deploy/pulls/10": { number: 10, user: { login: "other" } },
        ...(kind === "unreadable pull"
          ? {}
          : { "/repos/example/deploy/issues/9/comments?per_page=100": [] }),
        "/repos/example/deploy/issues/10/comments?per_page=100": [ownerReply],
        "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
          kind === "unreadable workflow"
            ? { total_count: 1, workflow_runs: [null] }
            : { total_count: 0, workflow_runs: [] },
      },
      (cmd) => identity(cmd, "agent")
    );
    const due: FollowDue = {
      ...deploymentDue,
      step: "replacement_or_reply",
      decision: { ...deploymentDue.decision, outcome: "rejected" },
    };
    const inspection = await adapter.inspectGitHub(due, "follow-27", config);
    if (kind === "unreadable pull" || kind === "unreadable workflow") {
      expect(inspection).toMatchObject({
        delivered: `https://github.com/example/deploy/commit/${head}#commitcomment-73`,
        readFailure: { error: expect.any(Error) },
      });
      expect(inspection.action).toBeUndefined();
      return;
    }
    expect(inspection).toEqual(
      kind === "pull reply"
        ? {
            progress: {
              at: completed,
              ref: "https://github.com/example/deploy/pull/10#issuecomment-74",
            },
          }
        : kind === "commit reply"
          ? {
              progress: {
                at: completed,
                ref: `https://github.com/example/deploy/commit/${head}#commitcomment-74`,
              },
            }
          : { delivered: `https://github.com/example/deploy/commit/${head}#commitcomment-73` }
    );
  }
);

test.each([
  { related: [], writer: "agent" },
  { related: [{ number: 9 }, { number: 10 }], writer: "agent" },
  { related: [], writer: "deployer" },
  { related: [], writer: "agent", unbound: true },
])(
  "a rejected deployment without a unique pull request reminds its owner ($writer, $related, unbound: $unbound)",
  async ({ related, writer, unbound }) => {
    const shaUrl = `https://github.com/example/deploy/commit/${head}`;
    const comments: unknown[] = [];
    if (writer === "deployer") {
      comments.push({
        id: 72,
        commit_id: head,
        user: { login: writer },
        created_at: completed,
        body: `@deployer Could you share the next step for [this deployment](${runUrl}#environment-8)?\n\n<!-- follow-older -->`,
      });
    }
    const posts: string[] = [];
    const responses = {
      [runPath]: { ...run(1, "completed", "failure"), pull_requests: related },
      [`${commitCommentsPath}?per_page=100`]: comments,
      [`/repos/example/deploy/deployments?sha=${head}&environment=production&per_page=100`]: [],
      "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
        { total_count: 0, workflow_runs: [] },
    };
    const adapter = fixture(responses, (cmd) => {
      if (!cmd.includes("POST")) return identity(cmd, writer);
      expect(cmd).toContain(commitCommentsPath.slice(1));
      const body = cmd.find((arg) => arg.startsWith("body="))?.slice(5);
      expect(body).toContain(
        `@deployer Could you share the next step for [this deployment](${runUrl}#environment-8)?`
      );
      const posted = {
        id: 73,
        commit_id: head,
        user: { login: writer },
        created_at: completed,
        body,
      };
      posts.push(cmd.join(" "));
      comments.push(posted);
      return JSON.stringify(posted);
    });
    const due: FollowDue = {
      ...deploymentDue,
      step: "replacement_or_reply",
      decision: {
        ...deploymentDue.decision,
        outcome: "rejected",
        revision: unbound
          ? { run_id: 42, run_attempt: 1, environment_id: 8, environment: "production", head }
          : deploymentDue.decision.revision,
      },
    };
    const inspection = await adapter.inspectGitHub(due, "follow-27", config);
    expect(inspection.action?.target).toBe(`${shaUrl} @deployer`);
    const receipt = `${shaUrl}#commitcomment-73`;
    expect(await inspection.action?.send("follow-27")).toBe(receipt);
    expect(await adapter.inspectGitHub(due, "follow-27", config)).toEqual({ delivered: receipt });
    expect(posts).toHaveLength(1);
    comments.push({
      id: 74,
      commit_id: head,
      user: { login: "deployer" },
      created_at: completed,
      body: `I will check ${runUrl}#environment-8`,
    });
    expect(await adapter.inspectGitHub(due, "follow-27", config, true)).toEqual({
      progress: { at: completed, ref: `${shaUrl}#commitcomment-74` },
    });
    responses[runPath].actor = { login: "" };
    expect(await adapter.inspectGitHub(due, "follow-27", config)).toEqual({
      cause: { reason: "unresolved", evidence: `${runUrl}#environment-8` },
    });
  }
);

test("an unrelated successful job cannot clear the stalled deployment in a progress check", async () => {
  const adapter = fixture({
    [runPath]: run(1, "completed", "failure"),
    [jobsPath]: {
      total_count: 2,
      jobs: [job(55, 1, "failure"), { ...job(18, 1, "success"), name: "Unrelated" }],
    },
  });
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", config, true)).toEqual({});
});

test("an item from a removed repository causes no GitHub reads", async () => {
  const outside = {
    ...config,
    github: { ...config.github, orgs: [], deploy_repositories: [] },
  };
  const adapter = fixture({});
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", outside, true)).toEqual({
    outOfScope: true,
  });
  expect(
    await adapter.probeDeploymentDecision({ ...deploymentDue.decision, arrived }, outside)
  ).toEqual({ state: "out_of_scope" });
  expect(
    await adapter.discoverGitHubReviews(
      { kind: "code_owner_reviews", item: pull, project: "EXAMPLE", revision: head, arrived },
      outside
    )
  ).toEqual([]);
  const projectOff: ProxyConfig = {
    ...config,
    projects: { EXAMPLE: { kinds: { deployments: "off" } } },
  };
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", projectOff, true)).toEqual({
    outOfScope: true,
  });
});

test("a changed effective alias binding blocks the old project before an owner read", async () => {
  const adapter = fixture({}, undefined, ["EXAMPLE", "OTHER"]);
  const modeFor = (project?: string) => (project === "OTHER" ? "shadow" : "decide");
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", config, true, modeFor)).toEqual({
    outOfScope: true,
  });
});

test("a run on an unrelated branch cannot satisfy a rejected deployment", async () => {
  const adapter = fixture({
    [runPath]: {
      ...run(1, "completed", "failure"),
      head_branch: "main",
      head_repository: { id: 42 },
      pull_requests: [],
    },
    [`${commitCommentsPath}?per_page=100`]: [],
    "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
      {
        total_count: 1,
        workflow_runs: [
          {
            ...run(1, "completed", "success"),
            id: 43,
            created_at: completed,
            head_sha: otherHead,
            head_branch: "unrelated",
            head_repository: { id: 42 },
          },
        ],
      },
  });
  const rejected: FollowDue = {
    ...deploymentDue,
    decision: { ...deploymentDue.decision, outcome: "rejected" },
    step: "replacement_or_reply",
  };
  const observed = await adapter.inspectGitHub(rejected, "follow-27", config, true);
  expect(observed.progress).toBeUndefined();
  expect(observed.action).toBeUndefined();
});

const rejectedDeploymentDue: FollowDue = {
  ...deploymentDue,
  decision: { ...deploymentDue.decision, outcome: "rejected" },
  step: "replacement_or_reply",
};

const successorRun = {
  ...run(1, "in_progress"),
  id: 43,
  run_number: 19,
  created_at: completed,
  run_started_at: completed,
};

function pagedWorkflowFixture(lastRun: unknown) {
  const firstPage =
    "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100";
  const secondPage = `${firstPage}&page=2`;
  const unrelated = Array.from({ length: 100 }, (_, index) => ({
    ...successorRun,
    id: 143 - index,
    run_number: 119 - index,
    head_sha: otherHead,
  }));
  return fixture(
    {
      [runPath]: { ...run(1, "completed", "failure"), pull_requests: [] },
      [`${commitCommentsPath}?per_page=100`]: [],
      [firstPage]: Response.json(
        { total_count: 101, workflow_runs: unrelated },
        { headers: { link: `<https://api.github.com${secondPage}>; rel="next"` } }
      ),
      [secondPage]: { total_count: 101, workflow_runs: [lastRun] },
      [`/repos/example/deploy/deployments?sha=${head}&environment=production&per_page=100`]: [
        { id: 105, sha: head, environment: "production" },
      ],
      "/repos/example/deploy/deployments/105/statuses?per_page=100": [
        {
          id: 106,
          environment: "production",
          state: "in_progress",
          creator: { login: "github-actions[bot]", type: "Bot" },
          log_url: "https://github.com/example/deploy/actions/runs/43/job/56",
        },
      ],
      "/repos/example/deploy/actions/runs/43/attempts/1/jobs?per_page=100": {
        total_count: 1,
        jobs: [{ ...job(56, 1, null), run_id: 43, started_at: completed }],
      },
    },
    (cmd) => identity(cmd, "agent")
  );
}

test("a malformed run on workflow page two is reported during the wake", async () => {
  const adapter = pagedWorkflowFixture(null);
  const { decision, due } = rejectedDeploymentDue;
  const state = new WakeState({
    now: new Date(due),
    records: [
      { ...decision, decision, type: "decision_observed", id: "decision" },
      { ...dueFields(rejectedDeploymentDue, "shadow"), id: "due", at: decided },
    ],
    sources: [
      {
        kind: "deployments",
        mode: () => "shadow",
        waiting: async () => ({ ok: true, count: 0, items: [] }),
        full: async () => ({ ok: true, count: 0, items: [] }),
      },
    ],
    append: async (fields) => ({ ...fields, id: "report", at: due }),
    report: async () => ({ ownerDelivered: true, errors: [], pending: [] }),
    alwaysAsk: [],
  });
  const eligible = await prepareFollowWork(state, config, {
    discoverGitHub: adapter.discoverGitHubReviews,
    probeDeployment: adapter.probeDeploymentDecision,
    inspect: adapter.inspectGitHub,
  });
  expect(state.reports).toMatchObject([
    {
      type: "source_unreadable",
      item: decision.item,
      message: expect.stringContaining("invalid workflow_runs entry"),
    },
  ]);
  expect(eligible.size).toBe(0);
});

test("a malformed run on workflow page two prevents a reminder proposal", async () => {
  const adapter = pagedWorkflowFixture(null);
  await expect(adapter.inspectGitHub(rejectedDeploymentDue, "follow-27", config)).rejects.toThrow(
    "invalid workflow_runs entry"
  );
});

test("a valid successor on workflow page two satisfies a rejected deployment", async () => {
  const adapter = pagedWorkflowFixture(successorRun);
  expect(await adapter.inspectGitHub(rejectedDeploymentDue, "follow-27", config)).toEqual({
    progress: {
      at: completed,
      ref: "https://github.com/example/deploy/actions/runs/43/attempts/1",
    },
  });
});

test.each([true, false])(
  "a same-run rerun must start after a bounded rejection (job bound: %s)",
  async (bound) => {
    const upper = "2026-03-02T20:10:00Z";
    const after = "2026-03-02T20:11:00Z";
    const responses = {
      [runPath]: { ...run(2, "in_progress"), run_started_at: completed, pull_requests: [] },
      [`${commitCommentsPath}?per_page=100`]: [],
      "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
        { total_count: 0, workflow_runs: [] },
      [jobsPath]: { total_count: 1, jobs: [job(55, 1, "failure")] },
      "/repos/example/deploy/actions/runs/42/attempts/2/jobs?per_page=100": {
        total_count: 1,
        jobs: [job(56, 2, null)],
      },
      [`/repos/example/deploy/deployments?sha=${head}&environment=production&per_page=100`]: [
        { id: 105, sha: head, environment: "production" },
      ],
      "/repos/example/deploy/deployments/105/statuses?per_page=100": [
        {
          id: 106,
          environment: "production",
          state: "in_progress",
          creator: { login: "github-actions[bot]", type: "Bot" },
          log_url: "https://github.com/example/deploy/actions/runs/42/job/56",
          target_url: jobUrl,
        },
      ],
    };
    const due: FollowDue = {
      ...deploymentDue,
      step: "replacement_or_reply",
      decision: {
        ...deploymentDue.decision,
        outcome: "rejected",
        revision: bound
          ? deploymentDue.decision.revision
          : {
              run_id: 42,
              run_attempt: 1,
              environment_id: 8,
              environment: "production",
              head,
            },
        interval: {
          lower: decided,
          upper,
          pending_receipt: `${runPath}/pending_deployments`,
          reviewed_receipt: `${runPath}/approvals`,
        },
      },
    };
    const adapter = fixture(responses);
    expect((await adapter.inspectGitHub(due, "follow-27", config, true)).progress).toBeUndefined();
    responses[runPath].run_started_at = upper;
    expect((await adapter.inspectGitHub(due, "follow-27", config, true)).progress).toBeUndefined();
    responses[runPath].run_started_at = after;
    expect(await adapter.inspectGitHub(due, "follow-27", config, true)).toEqual({
      progress: { at: after, ref: `${runUrl}/attempts/2` },
    });
  }
);

test.each([
  { anchor: "", successor: false },
  { anchor: "#environment-9", successor: false },
  { anchor: "#environment-8", successor: false },
  { anchor: "", successor: true },
  { anchor: "", successor: true, capped: true },
])(
  "rejected deployment uses a proven reply or replacement ($anchor, successor: $successor, capped: $capped)",
  async ({ anchor, successor, capped }) => {
    const upper = "2026-03-02T20:10:00Z";
    const after = "2026-03-02T20:11:00Z";
    const adapter = fixture({
      [runPath]: {
        ...run(1, "completed", "failure"),
        pull_requests: [
          { number: 9, base: { repo: { url: "https://api.github.com/repos/example/deploy" } } },
        ],
      },
      [`${commitCommentsPath}?per_page=100`]: [],
      "/repos/example/deploy/actions/workflows/7/runs?created=%3E%3D2026-03-02T20%3A00%3A00Z&per_page=100":
        {
          total_count: capped ? 1000 : 2,
          workflow_runs: [
            { ...run(1, "in_progress"), id: 43, created_at: successor ? after : upper },
            { ...run(1, "in_progress"), id: 44, created_at: successor ? after : upper },
          ],
        },
      "/repos/example/deploy/actions/runs/43/attempts/1/jobs?per_page=100": {
        total_count: 1,
        jobs: [{ ...job(56, 1, null), run_id: 43 }],
      },
      [`/repos/example/deploy/deployments?sha=${head}&environment=production&per_page=100`]: [
        { id: 105, sha: head, environment: "production" },
      ],
      "/repos/example/deploy/deployments/105/statuses?per_page=100": [
        {
          id: 106,
          environment: "production",
          state: "in_progress",
          creator: { login: "github-actions[bot]", type: "Bot" },
          log_url: "https://github.com/example/deploy/actions/runs/43/job/56",
        },
        {
          id: 107,
          environment: "production",
          state: "in_progress",
          creator: { login: "github-actions[bot]", type: "Bot" },
          log_url: "https://github.com/example/deploy/actions/runs/44/job/57",
        },
      ],
      "/repos/example/deploy/pulls/9": { number: 9, user: { login: "deployer" } },
      "/repos/example/deploy/issues/9/comments?per_page=100": [
        {
          id: 71,
          user: { login: "deployer" },
          created_at: after,
          body: `I'll look at ${runUrl}${anchor}`,
        },
      ],
    });
    const due: FollowDue = {
      ...deploymentDue,
      step: "replacement_or_reply",
      decision: {
        ...deploymentDue.decision,
        outcome: "rejected",
        interval: {
          lower: decided,
          upper,
          pending_receipt: `${runPath}/pending_deployments`,
          reviewed_receipt: `${runPath}/approvals`,
        },
      },
    };
    const result = await adapter.inspectGitHub(due, "follow-27", config, true);
    if (successor) {
      expect(result).toEqual({
        progress: {
          at: after,
          ref: "https://github.com/example/deploy/actions/runs/43/attempts/1",
        },
      });
    } else {
      expect(result.progress).toEqual(
        anchor === "#environment-8" ? { at: after, ref: `${pull}#issuecomment-71` } : undefined
      );
    }
  }
);

test("a successful deployment job needs no restart even when a different workflow job failed", async () => {
  const adapter = fixture({
    [runPath]: run(1, "completed", "failure"),
    [jobsPath]: {
      total_count: 2,
      jobs: [{ ...job(18, 1, "failure"), name: "Unrelated" }, job(55, 1, "success")],
    },
  });
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", config)).toEqual({
    progress: {
      at: "2026-03-02T20:05:00Z",
      ref: "https://github.com/example/deploy/actions/runs/42/job/55",
    },
  });
});

test("a prior rerun prevents another restart while the matching deployment still runs", async () => {
  const adapter = fixture({
    [runPath]: { ...run(2, "in_progress"), run_started_at: "2026-03-02T21:59:00Z" },
    "/repos/example/deploy/actions/runs/42/attempts/2/jobs?per_page=100": {
      total_count: 1,
      jobs: [job(56, 2, null)],
    },
    [`/repos/example/deploy/deployments?sha=${head}&environment=production&per_page=100`]: [
      { id: 105, sha: head, environment: "production" },
    ],
    "/repos/example/deploy/deployments/105/statuses?per_page=100": [
      {
        id: 106,
        environment: "production",
        state: "in_progress",
        creator: { login: "github-actions[bot]", type: "Bot" },
        log_url: "https://github.com/example/deploy/actions/runs/42/job/56",
      },
    ],
    [jobsPath]: { total_count: 1, jobs: [job(55, 1, "failure")] },
  });
  expect(await adapter.inspectGitHub(deploymentDue, "follow-27", config)).toEqual({
    delivered: "https://github.com/example/deploy/actions/runs/42/attempts/2",
  });
});

test("the configured owner login cannot restart a failed deployment as the proxy", async () => {
  const adapter = fixture(
    {
      [runPath]: run(1, "completed", "failure"),
      [jobsPath]: { total_count: 1, jobs: [job(55, 1, "failure")] },
      [`${commitCommentsPath}?per_page=100`]: [],
    },
    (cmd) => identity(cmd, "REVIEWER")
  );
  const inspection = await adapter.inspectGitHub(deploymentDue, "follow-27", config);
  expect(inspection).toEqual({ cause: { reason: "failed_job", evidence: jobUrl } });
});
