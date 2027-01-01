import { expect } from "bun:test";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import { verdictFor } from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";
import type { GitHubReadObservation } from "../../../skills/owner-proxy/scripts/kinds/github/source-observation.ts";
import {
  type GitHubRead,
  githubRequest,
} from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { githubWakeReads } from "./fixtures/github-wake-reads.ts";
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
  preview,
  prHead,
  repo,
  runHead,
  workflow,
  zip,
} from "./github-deployment-packet-fixture.ts";
import { addPriorMerge, routes } from "./github-deployment-packet-routes.ts";
import { recordGitHubFault, recordGitHubFetch, recordGitHubRead } from "./github-wire-fixture.ts";
import {
  checkGitHubPacketCutoff,
  type GitHubPacketCutoffTransport,
} from "./github-wire-packet-cutoff.ts";

type Fault = "failure" | "malformed" | "slow";
type Routes = Record<string, unknown>;

const waiting = `${base}/actions/runs?status=waiting&per_page=100`;
const order = `${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`;
const pending40 = `${base}/actions/runs/40/pending_deployments`;
const run40 = `${base}/actions/runs/40`;
const artifactList = `${run40}/artifacts?name=release-diff&per_page=100`;
const archive = `${base}/actions/artifacts/61/zip`;
const nextTime = "2026-12-01T00:21:00Z";
const next = {
  ...originalRun,
  id: 41,
  run_number: 10,
  created_at: nextTime,
  head_sha: olderHead,
};
const nextItem = `${origin}/actions/runs/41#environment-5`;
const later = {
  ...next,
  id: 42,
  run_number: 11,
  head_sha: "d".repeat(40),
  created_at: "2026-12-01T00:22:00Z",
};
const laterItem = `${origin}/actions/runs/42#environment-5`;
const config = {
  owner: { github: "owner" },
  github: { deploy_repositories: [repo] },
} as ProxyConfig;
const scope: SourceScope = { config, projects: ["EXAMPLE"], mode: () => "shadow" };

function responseFault(fault: Fault, malformed: unknown = null): unknown {
  if (fault === "malformed")
    return (path: string) => {
      recordGitHubFault(path, "malformed");
      return malformed;
    };
  if (fault === "failure") return () => new Response(null, { status: 503 });
  return () => {
    throw new Error("GitHub owner read timed out");
  };
}

function page(path: string, value: unknown) {
  return () =>
    Response.json(value, {
      headers: { link: `<https://api.github.com${path}&page=2>; rel="next"` },
    });
}

function workflowRuns(...workflow_runs: unknown[]) {
  return { total_count: workflow_runs.length, workflow_runs };
}

function sourceFixture(
  table: Routes,
  options: { pauseAfter?: string; repositories?: string[] } = {}
) {
  const repositories = options.repositories ?? [repo];
  const calls: string[] = [];
  let paused = false;
  const read: GitHubRead = recordGitHubRead(async (_config, repository, path) => {
    expect(repositories).toContain(repository);
    calls.push(path);
    const value = table[path];
    const body = typeof value === "function" ? value(path) : value;
    if (path === options.pauseAfter) paused = true;
    return body instanceof Response ? body : Response.json(body);
  });
  const source = createDeploymentSource(
    read,
    async () => new Map(repositories.map((repository) => [repository, "EXAMPLE"])),
    () => new Date(nextTime),
    () => (paused ? 0 : 4 * 60_000)
  );
  return {
    source,
    calls,
    resetReadBudget() {
      paused = false;
    },
  };
}

function discoveryRoutes(): Routes {
  return {
    [waiting]: workflowRuns(originalRun, next),
    [pending40]: pending,
    [`${base}/actions/runs/41/pending_deployments`]: pending,
    ...jobProof(40, 850, runHead),
    ...jobProof(41, 851, olderHead),
  };
}

function deploymentApprovals() {
  return [
    {
      state: "approved",
      environments: [environment],
      user: { login: "approver" },
      submitted_at: nextTime,
    },
  ];
}

function replacementRoutes() {
  const table = routes();
  table[order] = workflowRuns(originalRun, { ...next, status: "completed" });
  table[`${base}/actions/runs/41/approvals?per_page=100`] = deploymentApprovals();
  Object.assign(table, jobProof(41, 851, olderHead, "completed"));
  return table;
}

function priorDeploymentRoutes() {
  const table = routes(zip(preview));
  table[`${base}/deployments?environment=sandbox&per_page=100`] = [
    { id: 339, environment: "sandbox", sha: olderHead, created_at: "2026-12-01T00:01:00Z" },
  ];
  table[`${base}/deployments/339/statuses?per_page=100`] = [
    {
      state: "success",
      creator: { login: "github-actions[bot]", type: "Bot" },
      environment: "sandbox",
      created_at: "2026-12-01T00:02:00Z",
      log_url: `${origin}/actions/runs/39/job/849`,
    },
  ];
  table[`${base}/actions/runs/39`] = {
    ...originalRun,
    id: 39,
    run_number: 8,
    status: "completed",
    head_sha: olderHead,
    created_at: "2026-12-01T00:01:00Z",
  };
  table[`${base}/actions/jobs/849`] = {
    id: 849,
    name: job,
    run_id: 39,
    run_attempt: 1,
    head_sha: olderHead,
    status: "completed",
    conclusion: "success",
    completed_at: "2026-12-01T00:02:00Z",
  };
  return table;
}

async function checkSlowDiscovery(
  table: Routes,
  pauseAfter: string,
  resumeAt: string,
  completedBeforePause: string[]
) {
  const { source, calls, resetReadBudget } = sourceFixture(table, { pauseAfter });
  const first = await source.readWaiting(scope);
  if (!first.ok) throw new Error(first.error);
  expect(first.items.map((work) => work.item)).toEqual(completedBeforePause);
  expect(first.partial?.failures ?? []).toEqual([]);
  expect(first.partial?.unread.length).toBeGreaterThan(0);
  expect(first.partial?.continuation).toBeDefined();
  expect(calls.at(-1)).toBe(pauseAfter);

  const resumeIndex = calls.length;
  const continuation = JSON.parse(JSON.stringify(first.partial?.continuation));
  resetReadBudget();
  const resumed = await source.readFull(scope, continuation);
  if (!resumed.ok) throw new Error(resumed.error);
  expect(calls[resumeIndex]).toBe(resumeAt);
  expect(resumed.partial).toBeUndefined();
  expect([...first.items, ...resumed.items]).toMatchObject([
    { item: item.item, revision: { job_id: 850 } },
    { item: nextItem, revision: { job_id: 851 } },
  ]);
  return calls;
}

const gateReads: readonly [string, string, string] = [
  `${base}/deployments?sha=${olderHead}&environment=sandbox&per_page=100`,
  `${base}/deployments/341/statuses?per_page=100`,
  `${base}/actions/runs/41/attempts/1/jobs?per_page=100`,
];

async function checkDiscoveryFault(endpoint: string, fault: Fault) {
  const table = discoveryRoutes();
  if (fault === "slow") {
    const firstPage = table[endpoint];
    const secondPage = Array.isArray(firstPage) ? [] : { total_count: 1, jobs: [] };
    table[endpoint] = page(endpoint, firstPage);
    const pageTwo = `${endpoint}&page=2`;
    table[pageTwo] = secondPage;
    const pauseAfter = endpoint === gateReads[0] ? gateReads[1] : endpoint;
    const calls = await checkSlowDiscovery(table, pauseAfter, pageTwo, [item.item]);
    expect(calls.filter((path) => path === endpoint)).toHaveLength(1);
    expect(calls).toContain(pageTwo);
    return;
  }
  table[waiting] = workflowRuns(next, originalRun);
  table[endpoint] = responseFault(fault, { invalid: true });
  for (const method of ["readWaiting", "readFull"] as const) {
    const { source } = sourceFixture(table);
    const observed: GitHubReadObservation[] = [];
    const result = await source[method]({
      ...scope,
      observeGitHubRead: (entry) => observed.push(entry),
    });
    if (!result.ok) throw new Error(result.error);
    expect(result.items.map((work) => work.item)).toEqual([nextItem, item.item]);
    expect(result.items[0]?.revision).not.toHaveProperty("job_id");
    expect(result.items[1]?.revision).toMatchObject({ job_id: 850 });
    expect(result.partial?.failures?.join("\n")).toContain(nextItem);
    expect(result.partial?.unread).toEqual(result.partial?.failures);
    const malformedReason = [
      "GitHub did not return deployments as a list",
      "GitHub did not return deployment statuses as a list",
      "GitHub did not enumerate all jobs",
    ][gateReads.indexOf(endpoint)];
    const reason = fault === "failure" ? `GitHub ${endpoint} returned HTTP 503` : malformedReason;
    expect(observed.filter(({ path }) => path === endpoint)).toEqual([
      { path: endpoint, item: nextItem, error: `${nextItem}: ${reason}` },
    ]);
    expect(observed).toContainEqual({ path: waiting });
  }
}

const mandatoryReads: readonly {
  name: string;
  endpoint: string;
  fixture?: () => Routes;
  malformed?: (table: Routes) => unknown;
}[] = [
  { name: "initial run revision", endpoint: run40 },
  { name: "target pending deployment", endpoint: pending40 },
  {
    name: "artifact listing and unique match",
    endpoint: artifactList,
    malformed: (table) => {
      const { artifacts } = table[artifactList] as { artifacts: unknown[] };
      return {
        total_count: 2,
        artifacts: [...artifacts, { name: "release-diff", workflow_run: { id: 40 } }],
      };
    },
  },
  { name: "artifact archive integrity", endpoint: archive },
  { name: "repository default branch", endpoint: base },
  { name: "default branch tip", endpoint: `${base}/branches/main` },
  {
    name: "head ancestry comparison",
    endpoint: `${base}/compare/${runHead}...${olderHead}?per_page=1`,
    fixture: () => ({
      ...routes(),
      [`${base}/branches/main`]: { name: "main", commit: { sha: olderHead } },
      [`${base}/compare/${runHead}...${olderHead}?per_page=1`]: {
        status: "behind",
        merge_base_commit: { sha: olderHead },
      },
    }),
  },
  {
    name: "preview range comparison",
    endpoint: `${base}/compare/${olderHead}...${runHead}?per_page=100`,
  },
  {
    name: "associated pull request listing",
    endpoint: `${base}/commits/${runHead}/pulls?per_page=100`,
  },
  { name: "merged pull request revision", endpoint: `${base}/pulls/4` },
  {
    name: "review history and latest approval",
    endpoint: `${base}/pulls/4/reviews?per_page=100`,
    malformed: (table) => {
      const reviews = table[`${base}/pulls/4/reviews?per_page=100`] as object[];
      return [
        ...reviews,
        { ...reviews[0], id: 78, submitted_at: "2026-12-01T00:08:00Z", commit_id: null },
      ];
    },
  },
  {
    name: "reviewed lines comparison",
    endpoint: `${base}/compare/${olderHead}...${prHead}?per_page=100`,
  },
  ...(
    [
      ["prior deployment listing", `${base}/deployments?environment=sandbox&per_page=100`],
      ["prior deployment status history", `${base}/deployments/339/statuses?per_page=100`],
      ["prior successful run revision", `${base}/actions/runs/39`],
      ["prior successful job revision", `${base}/actions/jobs/849`],
    ] as const
  ).map(([name, endpoint]) => ({ name, endpoint, fixture: priorDeploymentRoutes })),
];

const workflowContents = `${base}/contents/${workflow}?ref=${olderHead}`;
function workflowRoutes() {
  const table = replacementRoutes();
  table[order] = workflowRuns({ ...next, status: "completed", event: "push" });
  table[gateReads[0]] = [];
  const yaml = `jobs:\n  deploy:\n    name: ${job}\n    environment: sandbox\n`;
  table[workflowContents] = {
    type: "file",
    path: workflow,
    encoding: "base64",
    size: yaml.length,
    content: Buffer.from(yaml).toString("base64"),
  };
  return table;
}

const signedDownload = "https://results.actions.githubusercontent.com/artifact.zip?sig=fixture";
function redirectedArtifact(visit: (url: string) => void) {
  const send = recordGitHubFetch(
    Object.assign(
      async (input: string | URL | Request, init?: RequestInit) => {
        const url = new URL(String(input));
        visit(url.href);
        if (url.pathname === "/user") return Response.json({ login: "owner" });
        if (url.pathname === archive)
          return new Response(null, { status: 302, headers: { location: signedDownload } });
        expect(url.href).toBe(signedDownload);
        expect(new Headers(init?.headers).has("Authorization")).toBe(false);
        return zip(pinnedPreview);
      },
      { preconnect: fetch.preconnect }
    )
  );
  return githubRequest("owner", "fixture", archive, undefined, send);
}

const packetCutoffRoutes: readonly {
  name: string;
  endpoint: string;
  fixture?: () => Routes;
  previousPage?: string;
  transport?: GitHubPacketCutoffTransport;
}[] = [
  ...mandatoryReads,
  ...gateReads.map((endpoint) => ({
    name: `deployment gate proof ${endpoint}`,
    endpoint,
    fixture: replacementRoutes,
  })),
  {
    name: "deployment replacement approvals",
    endpoint: `${base}/actions/runs/41/approvals?per_page=100`,
    fixture: replacementRoutes,
  },
  { name: "deployment workflow file", endpoint: workflowContents, fixture: workflowRoutes },
  ...["issues", "pulls"].map((route) => ({
    name: `deployment ${route} comments`,
    endpoint: `${base}/${route}/4/comments?per_page=100`,
  })),
  ...["ARCHITECTURE.md", ".github/ARCHITECTURE.md", ".github/workflows/ARCHITECTURE.md"].map(
    (file) => ({
      name: `deployment packet ${file}`,
      endpoint: `${base}/contents/${file}?ref=${runHead}`,
    })
  ),
  { name: "deployment architecture commit", endpoint: `${base}/git/commits/${runHead}` },
  {
    name: "deployment order page",
    endpoint: `${order}&page=2`,
    previousPage: order,
    fixture: () => ({
      ...replacementRoutes(),
      [order]: page(order, { ...workflowRuns(originalRun), total_count: 2 }),
      [`${order}&page=2`]: { ...workflowRuns({ ...next, status: "completed" }), total_count: 2 },
    }),
  },
  ...(
    [
      ["owner identity inside a deployment packet", "https://api.github.com/user"],
      ["signed archive inside a deployment packet", signedDownload],
    ] as const
  ).map(([name, url]) => ({
    name,
    endpoint: archive,
    transport: { url, respond: redirectedArtifact },
  })),
];

export const deploymentPacketCutoffCases = packetCutoffRoutes.map(
  (route) =>
    [
      route.name,
      () => {
        const table = route.fixture?.() ?? routes();
        return checkGitHubPacketCutoff({
          config: {
            ...config,
            owner: { github: "owner", email: "owner@example.com" },
            github: {
              deploy_repositories: [{ repository: repo, preview_artifact: "release-diff" }],
            },
          } as ProxyConfig,
          work: item,
          target: route.endpoint,
          previousPage: route.previousPage,
          transport: route.transport,
          prepare: (config, read) => prepareDeploymentPackets(item, config, read),
          response: async (_config, _repository, path) => {
            if (!Object.hasOwn(table, path)) throw new Error(`Unexpected GitHub request ${path}`);
            const value = table[path];
            const body = typeof value === "function" ? value(path) : value;
            return body instanceof Response ? body.clone() : Response.json(body);
          },
        });
      },
    ] as const
);

export const deploymentReadCases: readonly {
  name: string;
  check: (fault: Fault) => Promise<void>;
}[] = [
  {
    name: "deployments waiting workflow pages preserve the readable run, report faults and resume",
    async check(fault) {
      const table = discoveryRoutes();
      if (fault === "slow") {
        table[waiting] = page(waiting, { ...workflowRuns(originalRun), total_count: 2 });
        const pageTwo = `${waiting}&page=2`;
        table[pageTwo] = { ...workflowRuns(next), total_count: 2 };
        const finalProof = `${base}/actions/runs/40/attempts/1/jobs?per_page=100`;
        const calls = await checkSlowDiscovery(table, finalProof, pageTwo, [item.item]);
        expect(calls.filter((path) => path === waiting)).toHaveLength(1);
        expect(calls).toContain(pageTwo);
        return;
      }
      if (fault === "failure") {
        table[waiting] = page(waiting, { ...workflowRuns(originalRun), total_count: 2 });
        table[`${waiting}&page=2`] = responseFault(fault);
      } else table[waiting] = responseFault(fault, workflowRuns(null, originalRun));
      for (const method of ["readWaiting", "readFull"] as const) {
        const { source } = sourceFixture(table);
        const result = await source[method](scope);
        if (!result.ok) throw new Error(result.error);
        expect(result.items.map((work) => work.item)).toEqual([item.item]);
        expect(result.partial?.failures?.join("\n")).toContain(
          fault === "failure" ? "HTTP 503" : "invalid workflow_runs entry"
        );
      }
    },
  },
  {
    name: "deployment periodic and reconciliation wakes report an unreadable repository and queue a sibling",
    async check(fault) {
      const bad = "example/unreadable";
      const badPath = `/repos/${bad}/actions/runs?status=waiting&per_page=100`;
      const repositories = [bad, repo];
      const scoped = {
        ...scope,
        config: { ...config, github: { ...config.github, deploy_repositories: repositories } },
      };
      const table = discoveryRoutes();
      table[waiting] = workflowRuns(originalRun);
      table[badPath] = responseFault(fault);
      const { source } = sourceFixture(table, { repositories });
      const records: WakeEntry[] = [{ type: "start", kind: "proxy", id: "start", at: date }];
      const reports: string[] = [];
      const result = await runWake({
        now: new Date(nextTime),
        records,
        alwaysAsk: [],
        judgeRunning: () => false,
        sources: [
          {
            kind: "deployments",
            mode: () => "shadow",
            ...githubWakeReads(source, scoped),
          },
        ],
        async append(fields) {
          const record = { ...fields, id: String(records.length), at: nextTime } as WakeEntry;
          records.push(record);
          return record;
        },
        async report(failure) {
          if (failure.type === "source_unreadable") reports.push(failure.message);
          return { ownerDelivered: true, errors: [], pending: [] };
        },
      });
      expect(result.work.map((work) => work.item)).toEqual([item.item]);
      expect(reports.join("\n")).toContain(bad);
      expect(reports.join("\n")).toContain("deployments waiting_read");
      expect(reports.join("\n")).toContain("deployments reconcile");
    },
  },
  {
    name: "deployments pending list keeps a sibling gate or a sibling run and resumes unread proof",
    async check(fault) {
      const table = discoveryRoutes();
      if (fault === "slow") {
        const firstProof = `${base}/deployments?sha=${runHead}&environment=sandbox&per_page=100`;
        const calls = await checkSlowDiscovery(table, pending40, firstProof, []);
        expect(calls.filter((path) => path === pending40)).toHaveLength(1);
        return;
      }
      table[pending40] = responseFault(fault, [
        { environment: { id: 6, name: "other" }, reviewers: [null] },
        ...pending,
      ]);
      for (const method of ["readWaiting", "readFull"] as const) {
        const { source } = sourceFixture(table);
        const result = await source[method](scope);
        if (!result.ok) throw new Error(result.error);
        expect(result.items.map((work) => work.item)).toEqual(
          fault === "failure" ? [nextItem] : [item.item, nextItem]
        );
        expect(result.partial?.failures?.join("\n")).toContain("run 40");
      }
    },
  },
  ...gateReads.map((endpoint) => ({
    name: `deployments source gate proof isolates ${endpoint.slice(base.length)} and resumes its pages`,
    check: (fault: Fault) => checkDiscoveryFault(endpoint, fault),
  })),
  ...mandatoryReads.map(({ name, endpoint, fixture = routes, malformed }) => ({
    name: `deployment packet refuses unreadable ${name} (singleton or complete proof; slow is a transport timeout)`,
    async check(fault: Fault) {
      const table = fixture();
      table[endpoint] = responseFault(fault, malformed?.(table));
      const result = await packets(table);
      expect(result.verdict.verdict).toBe("cannot_judge");
      expect(result.facts.deploymentFacts.comparison.status).toBe("incomplete");
      if (fault !== "malformed") {
        expect(result.verdict).toMatchObject({
          cannot_judge_reason: expect.stringContaining(
            fault === "failure" ? "HTTP 503" : "timed out"
          ),
        });
      }
    },
  })),
  {
    name: "deployment packet rechecks the current run after an archive read (singleton proof refusal)",
    async check(fault) {
      const table = routes();
      let reads = 0;
      const fail = responseFault(fault);
      table[run40] = () =>
        ++reads === 1 ? originalRun : typeof fail === "function" ? fail(run40) : fail;
      const result = await packets(table);
      expect(reads).toBe(2);
      expect(result.facts.deploymentFacts.preview.status).toBe("unreadable");
      expect(result.verdict.verdict).toBe("cannot_judge");
    },
  },
  {
    name: "deployment packet keeps an approved replacement after a null order row or unreadable next page",
    async check(fault) {
      const table = replacementRoutes();
      const approved = { ...next, status: "completed" };
      if (fault === "malformed") table[order] = responseFault(fault, workflowRuns(null, approved));
      else {
        table[order] = page(order, { ...workflowRuns(approved), total_count: 2 });
        table[`${order}&page=2`] = responseFault(fault);
      }
      const result = await packets(table);
      expect(result.verdict).toMatchObject({ verdict: "act", action: "reject" });
      expect(result.facts.deploymentFacts.order).toMatchObject({
        status: "newer",
        replacement: { item: nextItem, confirmation: "approved", revision: { job_id: 851 } },
      });
      expect(result.rawFacts).toMatch(/invalid workflow_runs entry|HTTP 503|timed out/);
    },
  },
  {
    name: "deployment packet proves the named pending gate with a malformed unrelated gate (singleton refusal for HTTP or timeout)",
    async check(fault) {
      const table = routes();
      table[pending40] = responseFault(fault, [
        { environment: { id: 6, name: "other" }, reviewers: [null] },
        ...pending,
      ]);
      const result = await packets(table);
      expect(result.verdict).toMatchObject(
        fault === "malformed" ? { verdict: "act", action: "approve" } : { verdict: "cannot_judge" }
      );
    },
  },
  ...["pending_deployments", "approvals?per_page=100", "attempts/1/jobs?per_page=100"].map(
    (suffix) => ({
      name: `deployment order isolates a candidate failure at ${suffix}`,
      async check(fault: Fault) {
        const table = replacementRoutes();
        const isWaiting = suffix === "pending_deployments";
        table[order] = workflowRuns(
          { ...next, status: "completed" },
          { ...later, status: isWaiting ? "waiting" : "completed" }
        );
        Object.assign(
          table,
          jobProof(42, 852, later.head_sha, isWaiting ? "waiting" : "completed")
        );
        if (!isWaiting)
          table[`${base}/actions/runs/42/approvals?per_page=100`] = deploymentApprovals();
        const malformed = suffix.startsWith("approvals")
          ? [{ state: null, environments: [environment] }]
          : [null];
        table[`${base}/actions/runs/42/${suffix}`] = responseFault(fault, malformed);
        const result = await packets(table);
        expect(result.verdict).toMatchObject({ verdict: "act", action: "reject" });
        expect(result.facts.deploymentFacts.order).toMatchObject({
          status: "newer",
          replacement: { item: nextItem, confirmation: "approved" },
          candidates: [expect.objectContaining({ item: laterItem, reason: expect.any(String) })],
        });
      },
    })
  ),
  ...gateReads.map((path) => ({
    name: `deployment packet gate proof refuses incomplete ${path.slice(base.length)} evidence`,
    async check(fault: Fault) {
      const table = replacementRoutes();
      table[path] = responseFault(fault, [null]);
      const result = await packets(table);
      expect(result.verdict.verdict).toBe("cannot_judge");
      expect(result.facts.deploymentFacts.order).toMatchObject({
        status: "unknown",
        candidates: [expect.objectContaining({ item: nextItem, reason: expect.any(String) })],
      });
    },
  })),
  ...gateReads.map((path) => ({
    name: `deployment packet cannot judge its own gate with unreadable ${path.slice(base.length)} proof`,
    async check(fault: Fault) {
      const table = routes();
      const endpoint = path
        .replace(olderHead, runHead)
        .replace("/deployments/341/", "/deployments/340/")
        .replace("/runs/41/", "/runs/40/");
      table[endpoint] = responseFault(fault, [null]);
      const result = await packets(table);
      expect(result.verdict.verdict).toBe("cannot_judge");
      expect(result.facts.deploymentFacts).not.toHaveProperty("judgedJob");
      expect(result.facts.deploymentFacts.comparison.status).toBe("incomplete");
    },
  })),
  ...["contents", "jobs"].map((step) => ({
    name: `deployment job fallback refuses invalid workflow ${step} proof (slow is a transport timeout)`,
    async check(fault: Fault) {
      const table = replacementRoutes();
      table[order] = workflowRuns({ ...next, status: "completed", event: "push" });
      table[gateReads[0]] = [];
      const yaml = `jobs:\n  deploy:\n    name: ${job}\n    environment: sandbox\n`;
      const content = `${base}/contents/${workflow}?ref=${olderHead}`;
      table[content] = {
        type: "file",
        path: workflow,
        encoding: "base64",
        size: yaml.length,
        content: Buffer.from(yaml).toString("base64"),
      };
      table[step === "contents" ? content : gateReads[2]] = responseFault(fault);
      const result = await packets(table);
      expect(result.verdict.verdict).toBe("cannot_judge");
      expect(result.facts.deploymentFacts.order).toMatchObject({ status: "unknown" });
    },
  })),
  ...["issues", "pulls"].map((route) => ({
    name: `deployment review comments preserve the other ${route} comment source and record incomplete context`,
    async check(fault: Fault) {
      const table = routes();
      const good = [{ id: 81, user: { login: "proposer" }, body: "Read the unaffected comment." }];
      const other = route === "issues" ? "pulls" : "issues";
      table[`${base}/${other}/4/comments?per_page=100`] = good;
      table[`${base}/${route}/4/comments?per_page=100`] = responseFault(fault, [
        null,
        { ...good[0], id: 82, body: "Read the same-page comment." },
      ]);
      const result = await packets(table);
      expect(result.verdict.verdict).toBe("cannot_judge");
      expect(result.rawFacts).toContain(`/${route}/4/comments`);
      expect(result.rawArgument).toContain("Read the unaffected comment.");
      if (fault === "malformed")
        expect(result.rawArgument).toContain("Read the same-page comment.");
    },
  })),
  {
    name: "deployment commit-range packet refuses a broken landing segment even with a successful sibling",
    async check(fault) {
      const table = routes();
      const first = "d".repeat(40);
      addPriorMerge(table, first, "@@ -1 +1 @@\n-reviewed\n+current");
      table[`${base}/compare/${first}...${runHead}?per_page=100`] = responseFault(fault);
      const result = await packets(table);
      expect(result.facts.deploymentFacts.comparison.status).toBe("incomplete");
      expect(result.verdict.verdict).toBe("cannot_judge");
    },
  },
  ...["ARCHITECTURE.md", ".github/ARCHITECTURE.md", ".github/workflows/ARCHITECTURE.md"].map(
    (path) => ({
      name: `deployment packet reports unreadable ${path} and retains principles from another directory`,
      async check(fault: Fault) {
        const table = routes();
        const root = "ARCHITECTURE.md";
        const other = path === root ? ".github/ARCHITECTURE.md" : root;
        table[`${base}/contents/${other}?ref=${runHead}`] = () =>
          new Response("Apply the separately readable principle.");
        table[`${base}/contents/${path}?ref=${runHead}`] =
          fault === "malformed"
            ? (url: string) => {
                recordGitHubFault(url, "malformed");
                return new Response(new Uint8Array([0xff]));
              }
            : responseFault(fault);
        const result = await packets(table);
        const { facts } = JSON.parse(result.rawFacts);
        expect(facts.cannotRead).toContain(path);
        expect(facts.architecture).toMatchObject([
          { path: other, text: "Apply the separately readable principle." },
        ]);
        expect(
          verdictFor("deployments", facts, { verdict: "act", action: "approve" }, [])
        ).toMatchObject({
          verdict: "cannot_judge",
          cannot_judge_reason: expect.stringContaining(path),
        });
      },
    })
  ),
  {
    name: "deployment packet withholds undated architecture (singleton commit proof refusal)",
    async check(fault) {
      const table = routes();
      table[`${base}/git/commits/${runHead}`] = responseFault(fault, { sha: runHead });
      const result = await packets(table);
      const { facts } = JSON.parse(result.rawFacts);
      expect(facts.architecture).toEqual([]);
      expect(
        verdictFor("deployments", facts, { verdict: "act", action: "approve" }, [])
      ).toMatchObject({
        verdict: "cannot_judge",
        cannot_judge_reason: expect.stringContaining("architecture revision"),
      });
    },
  },
];
