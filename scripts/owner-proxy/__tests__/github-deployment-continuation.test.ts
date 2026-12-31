import { expect, test } from "bun:test";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import { GitHubSourceDeadline } from "../../../skills/owner-proxy/scripts/kinds/github/source-deadline.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type {
  SourcePartial,
  SourceScope,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  base,
  date,
  item,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  pending,
  repo,
  runHead,
} from "./github-deployment-packet-fixture.ts";
import { withGitHubFixtureDate } from "./github-wire-fixture.ts";

const project = "EXAMPLE";
const otherRepo = "example/unreadable";
const waitingPath = "/actions/runs?status=waiting&per_page=100";
const waiting = `${base}${waitingPath}`;
const waitingTwo = `${waiting}&page=2`;
const otherWaiting = `/repos/${otherRepo}${waitingPath}`;
const pendingPath = (run: number) => `${base}/actions/runs/${run}/pending_deployments`;
const gateUrl = (run: number, environment = 5) =>
  `${origin}/actions/runs/${run}#environment-${environment}`;
const next = { ...originalRun, id: 41, run_number: 10, head_sha: olderHead };
const later = { ...originalRun, id: 42, run_number: 11, head_sha: "d".repeat(40) };
const filler = Array.from({ length: 99 }, (_, index) => ({
  ...originalRun,
  id: 1000 + index,
  run_number: 1000 + index,
}));
const fillerRoutes = Object.fromEntries(filler.map(({ id }) => [pendingPath(id), []]));
const unavailable = new Response(null, { status: 503 });

function runs(workflow_runs: unknown[], total_count = workflow_runs.length) {
  return { total_count, workflow_runs };
}

function nextPage(body: unknown, path: string) {
  return Response.json(body, { headers: { link: `<https://api.github.com${path}>; rel="next"` } });
}

function proved(run: number, job_id: number, environment = 5) {
  return expect.objectContaining({
    item: gateUrl(run, environment),
    revision: expect.objectContaining({ job_id }),
  });
}

function checkpoint(partial: SourcePartial | undefined) {
  expect(partial?.continuation).toBeDefined();
  return partial?.continuation;
}

async function scan(
  routes: Record<string, unknown>,
  continuation?: unknown,
  {
    repositories = [repo],
    method = "readWaiting",
    exhaustAfter,
  }: {
    repositories?: string[];
    method?: "readWaiting" | "readFull";
    exhaustAfter?: string;
  } = {}
) {
  const calls: string[] = [];
  const unexpected: string[] = [];
  let exhausted = false;
  const read: GitHubRead = async (_config, repository, path) => {
    calls.push(path);
    if (!repositories.includes(repository) || !Object.hasOwn(routes, path)) {
      unexpected.push(path);
      return new Response(null, { status: 404 });
    }
    const body = routes[path];
    if (body instanceof GitHubSourceDeadline) throw body;
    if (path === exhaustAfter) exhausted = true;
    return withGitHubFixtureDate(body instanceof Response ? body.clone() : Response.json(body));
  };
  const config = {
    owner: { github: "owner" },
    github: { deploy_repositories: repositories },
  } as ProxyConfig;
  const scope: SourceScope = { config, projects: [project], mode: () => "shadow" };
  const source = createDeploymentSource(
    read,
    async () => new Map(repositories.map((repository) => [repository, project])),
    () => new Date(date),
    () => (exhausted ? 0 : Infinity)
  );
  const saved = continuation === undefined ? undefined : JSON.parse(JSON.stringify(continuation));
  const result = await source[method](scope, saved);
  expect(unexpected).toEqual([]);
  if (!result.ok) throw new Error(result.error);
  return { ...result, calls };
}

const gates = {
  [pendingPath(40)]: pending,
  [pendingPath(41)]: pending,
  [pendingPath(42)]: pending,
  ...jobProof(40, 850, runHead),
  ...jobProof(41, 851, olderHead),
  ...jobProof(42, 852, later.head_sha),
};

test("deployment discovery reads a healthy later page while retaining a malformed earlier page", async () => {
  const rows = [originalRun, ...filler.slice(0, 98)];
  const routes = { ...gates, ...fillerRoutes, [waitingTwo]: runs([next], 101) };
  const first = await scan({
    ...routes,
    [waiting]: nextPage(runs([...rows, null], 101), waitingTwo),
  });
  expect(first.partial?.failures).toEqual([
    expect.stringMatching(/page 1.*invalid workflow_runs entry/i),
  ]);
  const saved = checkpoint(first.partial);
  expect(first.items).toContainEqual(proved(40, 850));
  expect(first.calls).toContain(waitingTwo);
  expect(first.items).toContainEqual(proved(41, 851));

  const resumed = await scan(
    { ...routes, [waiting]: nextPage(runs([...rows, later], 101), waitingTwo) },
    saved
  );
  expect(resumed.calls[0]).toBe(waiting);
  expect(resumed.calls).not.toContain(waitingTwo);
  expect(resumed.items).toEqual([proved(42, 852)]);
  expect(resumed.partial).toBeUndefined();
});

test("deployment discovery follows a known next link after an unreadable workflow collection", async () => {
  const routes = { ...gates, ...fillerRoutes, [waitingTwo]: runs([next], 101) };
  const first = await scan({
    ...routes,
    [waiting]: nextPage({ total_count: 101, workflow_runs: null }, waitingTwo),
  });
  expect(first.partial?.failures).toEqual([
    expect.stringMatching(/page 1.*did not return workflow_runs as a list/i),
  ]);
  expect(first.calls).toContain(waitingTwo);
  expect(first.items).toEqual([proved(41, 851)]);

  const second = await scan(
    {
      ...routes,
      [waiting]: nextPage(runs([originalRun, ...filler], 101), waitingTwo),
    },
    checkpoint(first.partial)
  );
  expect(second.calls[0]).toBe(waiting);
  expect(second.calls).not.toContain(waitingTwo);
  expect(second.items).toEqual([proved(40, 850)]);
  expect(second.population_count).toBe(2);
  expect(second.partial).toBeUndefined();
});

test("deployment discovery recovers when a failed later page returns a changed total", async () => {
  const rows = [originalRun, ...filler];
  const routes = { ...gates, ...fillerRoutes, [waiting]: nextPage(runs(rows, 101), waitingTwo) };
  const first = await scan({ ...routes, [waitingTwo]: unavailable });
  expect(first.items).toEqual([proved(40, 850)]);
  expect(first.partial?.failures).toEqual([expect.stringMatching(/page 2.*HTTP 503/i)]);
  const second = await scan({ ...routes, [waitingTwo]: unavailable }, checkpoint(first.partial));
  expect(second.calls[0]).toBe(waitingTwo);
  expect(second.partial?.failures).toEqual([expect.stringMatching(/page 2.*HTTP 503/i)]);

  const available = {
    ...routes,
    [waiting]: nextPage(runs(rows, 102), waitingTwo),
    [waitingTwo]: runs([next, later], 102),
  };
  const third = await scan(available, checkpoint(second.partial));
  expect(third.calls[0]).toBe(waitingTwo);
  const recovery = [third];
  if (third.partial) recovery.push(await scan(available, checkpoint(third.partial)));
  expect(recovery.at(-1)?.partial).toBeUndefined();
  expect(recovery.flatMap(({ calls }) => calls)).not.toContain(pendingPath(40));
  const recovered = recovery.flatMap(({ items }) => items);
  expect(recovered).toContainEqual(proved(41, 851));
  expect(recovered).toContainEqual(proved(42, 852));
});

test("deployment discovery retries page two before finding fresh work on page one", async () => {
  const routes = { ...gates, ...fillerRoutes, [pendingPath(40)]: [] };
  const first = await scan({
    ...routes,
    [waiting]: nextPage(runs([originalRun, ...filler], 101), waitingTwo),
    [waitingTwo]: unavailable,
  });
  expect(first.items).toEqual([]);
  expect(first.partial?.failures).toEqual([expect.stringMatching(/page 2.*HTTP 503/i)]);

  const second = await scan(
    {
      ...routes,
      [waiting]: nextPage(runs([next, ...filler], 101), waitingTwo),
      [waitingTwo]: unavailable,
    },
    checkpoint(first.partial)
  );
  expect(second.calls[0]).toBe(waitingTwo);
  expect(second.calls.filter((path) => path === waitingTwo)).toHaveLength(1);
  expect(second.items).toEqual([proved(41, 851)]);
  expect(second.partial?.failures).toEqual([expect.stringMatching(/page 2.*HTTP 503/i)]);

  const third = await scan(
    { ...routes, [waitingTwo]: runs([later], 101) },
    checkpoint(second.partial)
  );
  expect(third.calls[0]).toBe(waitingTwo);
  expect(third.items).toEqual([proved(42, 852)]);
  expect(third.partial).toBeUndefined();
});

test("deployment discovery resumes an interrupted proof before a completed repository can stall", async () => {
  const status = `${base}/deployments/340/statuses?per_page=100`;
  const repositories = [otherRepo, repo];
  const routes = { ...gates, [waiting]: runs([originalRun]) };
  const first = await scan(
    {
      ...routes,
      [otherWaiting]: runs([]),
      [status]: new GitHubSourceDeadline(status),
    },
    undefined,
    { repositories }
  );
  expect(first.calls.at(-1)).toBe(status);
  expect(first.items).toEqual([]);

  const second = await scan(
    {
      ...routes,
      [otherWaiting]: new GitHubSourceDeadline(otherWaiting),
    },
    checkpoint(first.partial),
    { repositories }
  );
  expect(second.calls[0]).toBe(status);
  expect(second.items).toEqual([proved(40, 850)]);
  expect(second.partial).toBeUndefined();

  const repeated = await scan(
    {
      ...routes,
      [otherWaiting]: runs([]),
      [status]: new GitHubSourceDeadline(status),
    },
    checkpoint(first.partial),
    { repositories }
  );
  expect(repeated.calls).toEqual([status]);
  const rotated = await scan(
    {
      ...routes,
      [otherWaiting]: runs([]),
    },
    checkpoint(repeated.partial),
    { repositories }
  );
  expect(rotated.calls.slice(0, 2)).toEqual([otherWaiting, status]);
  expect(rotated.items).toEqual([proved(40, 850)]);

  const budgetSpent = await scan(
    { ...routes, [otherWaiting]: runs([]) },
    checkpoint(repeated.partial),
    { repositories, exhaustAfter: otherWaiting }
  );
  expect(budgetSpent.calls).toEqual([otherWaiting]);
  expect(budgetSpent.partial?.failures).toBeUndefined();
  const resumed = await scan(
    { ...routes, [otherWaiting]: runs([]) },
    checkpoint(budgetSpent.partial),
    { repositories, exhaustAfter: otherWaiting }
  );
  expect(resumed.calls[0]).toBe(status);
  expect(resumed.items).toEqual([proved(40, 850)]);
});

test("deployment discovery refreshes healthy repositories when consecutive cutoffs alternate", async () => {
  const thirdRepo = "example/third";
  const thirdWaiting = `/repos/${thirdRepo}${waitingPath}`;
  const repositories = [repo, otherRepo, thirdRepo];
  const first = await scan(
    {
      [waiting]: runs([]),
      [otherWaiting]: new GitHubSourceDeadline(otherWaiting),
    },
    undefined,
    { repositories }
  );
  expect(first.calls).toEqual([waiting, otherWaiting]);
  expect(first.items).toEqual([]);

  const second = await scan(
    {
      [otherWaiting]: unavailable,
      [thirdWaiting]: new GitHubSourceDeadline(thirdWaiting),
    },
    checkpoint(first.partial),
    { repositories }
  );
  expect(second.calls).toEqual([otherWaiting, thirdWaiting]);

  const third = await scan(
    {
      ...gates,
      [waiting]: runs([originalRun]),
      [otherWaiting]: new GitHubSourceDeadline(otherWaiting),
      [thirdWaiting]: unavailable,
    },
    checkpoint(second.partial),
    { repositories }
  );
  expect(third.calls[0]).toBe(waiting);
  expect(third.items).toEqual([proved(40, 850)]);
  expect(third.calls.at(-1)).toBe(otherWaiting);
});

test.each(["readWaiting", "readFull"] as const)(
  "deployment %s discovers a new gate in a healthy repository during a persistent 503",
  async (method) => {
    const options = { method, repositories: [otherRepo, repo] };
    const routes = { ...gates, [otherWaiting]: unavailable };
    const first = await scan({ ...routes, [waiting]: runs([]) }, undefined, options);
    expect(first.calls).toContain(waiting);
    expect(first.items).toEqual([]);
    expect(first.partial?.failures).toEqual([
      expect.stringMatching(/example\/unreadable.*HTTP 503/),
    ]);

    const second = await scan(
      { ...routes, [waiting]: runs([originalRun]) },
      checkpoint(first.partial),
      options
    );
    expect(second.partial?.failures).toEqual([
      expect.stringMatching(/example\/unreadable.*HTTP 503/),
    ]);
    expect(second.calls).toContain(otherWaiting);
    expect(second.calls).toContain(waiting);
    expect(second.items).toEqual([proved(40, 850)]);

    const third = await scan(
      { ...routes, [waiting]: runs([originalRun]) },
      checkpoint(second.partial),
      options
    );
    expect(third.items).toEqual([proved(40, 850)]);
    expect(third.population_count ?? third.count).toBe(1);
  }
);

test("deployment discovery finds new runs during a pending-list failure in the same repository", async () => {
  const routes = { ...gates, [pendingPath(40)]: unavailable };
  const first = await scan({ ...routes, [waiting]: runs([originalRun]) });
  expect(first.items).toEqual([]);
  expect(first.partial?.failures).toEqual([expect.stringMatching(/run 40.*HTTP 503/i)]);

  const second = await scan(
    { ...routes, [waiting]: runs([originalRun, next]) },
    checkpoint(first.partial)
  );
  expect(second.partial?.failures).toEqual([expect.stringMatching(/run 40.*HTTP 503/i)]);
  expect(second.calls).toContain(pendingPath(40));
  expect(second.items).toEqual([proved(41, 851)]);
});

test("deployment discovery does not confirm empty after an earlier repository failed in a v1 checkpoint", async () => {
  const repositories = [otherRepo, repo];
  const legacy = {
    version: 1,
    scope: JSON.stringify(["owner", repositories.map((repository) => ({ repository, project }))]),
    target: 1,
    repository: { cursor: { page: 1, total: null, listed: 0 }, seen: [], runs: [] },
    unread: ["waiting deployments in example/unreadable page 1: GitHub returned HTTP 503"],
    population: 0,
  };
  const result = await scan({ [otherWaiting]: unavailable, [waiting]: runs([]) }, legacy, {
    repositories,
  });
  expect(result.items).toEqual([]);
  expect(result.emptyConfirmed).toBeUndefined();
  expect(result.calls).toContain(otherWaiting);
  expect(result.calls).toContain(waiting);
  expect(result.partial?.failures).toEqual([
    expect.stringMatching(/example\/unreadable.*HTTP 503/),
  ]);
  checkpoint(result.partial);
});

test("deployment migration revisits discarded runs after the legacy target resumes", async () => {
  const legacy = {
    version: 1,
    scope: JSON.stringify(["owner", [{ repository: repo, project }]]),
    target: 0,
    repository: {
      cursor: { page: null, total: 2, listed: 2 },
      seen: [40, 41],
      runs: [
        {
          id: 41,
          attempt: 1,
          number: 10,
          workflowId: originalRun.workflow_id,
          workflowFile: originalRun.path,
          head: olderHead,
          status: "waiting",
          event: "",
          created: originalRun.created_at,
        },
      ],
    },
    unread: ["pending gates for example/service run 40: GitHub returned HTTP 503"],
    population: 0,
  };
  const result = await scan(
    {
      [waiting]: runs([originalRun, next]),
      [pendingPath(40)]: unavailable,
      [pendingPath(41)]: [],
    },
    legacy
  );
  expect(result.calls[0]).toBe(pendingPath(41));
  expect(result.calls).toContain(pendingPath(40));
  expect(result.calls.filter((path) => path === pendingPath(41))).toHaveLength(1);
  expect(result.emptyConfirmed).toBeUndefined();
  expect(result.partial?.failures).toEqual([expect.stringMatching(/run 40.*HTTP 503/i)]);
});

test("deployment discovery keeps a gate's proof when its pending row is temporarily malformed", async () => {
  const sandboxStatus = `${base}/deployments/340/statuses?per_page=100`;
  const sandboxStatusTwo = `${sandboxStatus}&page=2`;
  const sandboxDeployments = `${base}/deployments?sha=${runHead}&environment=sandbox&per_page=100`;
  const sandboxProof = jobProof(40, 850, runHead);
  const staging = { ...pending[0], environment: { id: 6, name: "staging" } };
  const routes = {
    ...sandboxProof,
    [waiting]: runs([originalRun]),
    [`${base}/deployments?sha=${runHead}&environment=staging&per_page=100`]: [
      { id: 341, sha: runHead, environment: "staging", created_at: date },
    ],
    [`${base}/deployments/341/statuses?per_page=100`]: [
      {
        state: "waiting",
        environment: "staging",
        created_at: date,
        creator: { login: "github-actions[bot]", type: "Bot" },
        log_url: `${origin}/actions/runs/40/job/851`,
      },
    ],
    [`${base}/actions/runs/40/attempts/1/jobs?per_page=100`]: {
      total_count: 2,
      jobs: [850, 851].map((id) => ({
        id,
        name: job,
        run_id: 40,
        run_attempt: 1,
        head_sha: runHead,
        status: "waiting",
      })),
    },
    [sandboxStatus]: nextPage(sandboxProof[sandboxStatus], sandboxStatusTwo),
  };
  const first = await scan({
    ...routes,
    [pendingPath(40)]: [...pending, { ...staging, reviewers: [null] }],
    [sandboxStatusTwo]: unavailable,
  });
  expect(first.calls).toContain(sandboxStatusTwo);
  expect(first.partial?.failures).toContainEqual(expect.stringContaining(`${item.item}:`));

  const second = await scan(
    {
      ...routes,
      [pendingPath(40)]: [{ ...pending[0], reviewers: [null] }, staging],
      [sandboxStatusTwo]: unavailable,
    },
    checkpoint(first.partial)
  );
  expect(second.items).toEqual([proved(40, 851, 6)]);
  expect(second.calls).not.toContain(sandboxStatusTwo);

  const third = await scan(
    {
      ...routes,
      [pendingPath(40)]: [...pending, staging],
      [sandboxStatusTwo]: [],
    },
    checkpoint(second.partial)
  );
  const sandboxReads = third.calls.filter((path) =>
    [sandboxDeployments, sandboxStatus, sandboxStatusTwo].includes(path)
  );
  expect(sandboxReads).toEqual([sandboxStatusTwo]);
  expect(third.items).toContainEqual(proved(40, 850));
  expect(third.partial).toBeUndefined();
});
