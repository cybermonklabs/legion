import { expect, onTestFinished, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { setImmediate as tick } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { type DeploymentAttemptCoverage, deploymentRunCoverage } from "./record-github.ts";
import type { Row } from "./record-model.ts";

const repo = "example/widget";
const repository = { full_name: repo };
const owner = { login: "owner" };
const requester = { login: "requester" };
const ownerReviewer = { type: "User", reviewer: owner };
const dispatchOwner = "owner@example.invalid";
const knownRun = { id: 92, run_attempt: 1 };
const missedRun = { id: 93, run_attempt: 2 };
const earlierRun = { id: missedRun.id, run_attempt: 1 };
const tokenEnv = "GITHUB_RECORDER_FIXTURE_TOKEN";
const old = "2020-01-01T00:00:00Z";
const fixtureRoot = temporaryDirectory("github-recorder", { root: memoryRoot() });

interface DeliveryFixture {
  event: string;
  payload: Row;
  deliveredAt?: string;
}

async function runRecorder({
  mode,
  teams = [],
  deliveries,
  endPulls = [],
  environments = [],
  runs = () => [],
  priorAttemptsBeforeWindow = [],
  captureStartedAt = old,
  pollBeforeFinish = false,
  reply = () => undefined,
}: {
  mode: "--poll" | "--finish";
  teams?: string[];
  deliveries: (at: string) => DeliveryFixture[];
  endPulls?: Row[];
  environments?: (Row & { name: string; protection_rules: Row[] })[];
  runs?: (at: string) => Row[];
  priorAttemptsBeforeWindow?: { id: number; run_attempt: number }[];
  captureStartedAt?: string;
  pollBeforeFinish?: boolean;
  reply?: (path: string, at: string, url: URL) => unknown;
}) {
  const dir = mkdtempSync(join(fixtureRoot, "cli-"));
  const config = join(dir, "config.json");
  const out = join(dir, "evidence.jsonl");
  const stream = join(dir, "github.jsonl");
  const manifest = {
    type: "stream",
    stream_id: "fixture-app",
    started_at: captureStartedAt,
    repositories: [repo],
    events: ["pull_request", "pull_request_review", "deployment_review", "workflow_run"],
  };
  await Bun.write(stream, `${JSON.stringify(manifest)}\n`);
  let at: string | undefined;
  let start: number | undefined;
  const completedAttempts = new Map<string, Row>();
  const controller = new AbortController();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "GET" || request.headers.get("Authorization") !== "Bearer fixture") {
        return new Response(null, { status: 401 });
      }
      const url = new URL(request.url);
      const { pathname, searchParams } = url;
      if (pathname.startsWith("/api/v1/")) return new Response(null, { status: 410 });
      switch (pathname) {
        case "/api/v2/me":
          return Response.json({ kind: "agent", person: dispatchOwner, cut: null });
        case "/api/v2/asks": {
          if (
            searchParams.get("state") !== "open" ||
            searchParams.get("waiting_on") !== dispatchOwner ||
            searchParams.get("sort") !== "created_at"
          ) {
            return new Response(null, { status: 400 });
          }
          const cut = searchParams.get("as_of");
          return Response.json(
            {
              items: [],
              total: 0,
              count: 0,
              limit: Number(searchParams.get("limit")),
              offset: Number(searchParams.get("offset")),
              as_of: cut ?? new Date().toISOString(),
            },
            { headers: cut ? { "Dispatch-As-Of": cut } : undefined }
          );
        }
        case "/api/v2/events": {
          const cut = searchParams.get("as_of");
          if (cut !== null) start = Date.parse(cut);
          return Response.json(
            {
              items: cut !== null || at === undefined ? [] : (reply(pathname, at, url) ?? []),
              total: null,
              next: null,
            },
            { headers: cut ? { "Dispatch-As-Of": cut } : undefined }
          );
        }
        case `/repos/${repo}/pulls`:
          return Response.json(at === undefined ? [] : endPulls);
        case "/user":
          return Response.json(owner);
        case `/repos/${repo}/environments`: {
          const inventory = environments.map((environment) => ({
            ...environment,
            protection_rules: environment.protection_rules.map(
              ({ reviewers: _reviewers, ...rule }) => rule
            ),
          }));
          return Response.json({ total_count: inventory.length, environments: inventory });
        }
        case `/repos/${repo}/actions/runs`: {
          if (!searchParams.has("status")) {
            const listing = at === undefined ? undefined : reply(pathname, at, url);
            if (listing instanceof Response) return listing;
            if (listing !== undefined) return Response.json(listing);
            const workflowRuns = at === undefined ? [] : runs(at);
            return Response.json({
              total_count: workflowRuns.length,
              workflow_runs: (searchParams.get("page") ?? "1") === "1" ? workflowRuns : [],
            });
          }
          if (searchParams.get("status") !== "waiting") return new Response(null, { status: 400 });
          if (at === undefined) {
            if (start === undefined) return new Response(null, { status: 400 });
            const firstEvent = start + 1;
            at = new Date(firstEvent).toISOString();
            const fixtures = deliveries(at);
            const records = fixtures.map(({ event, payload, deliveredAt }, index) => ({
              type: "delivery",
              seq: index + 1,
              event_id: `delivery-${index + 1}`,
              event,
              delivered_at: deliveredAt ?? at,
              payload: { repository, ...payload },
            }));
            for (const { event, payload } of fixtures) {
              if (event !== "workflow_run" || payload.action !== "completed") continue;
              const run = payload.workflow_run as Row;
              completedAttempts.set(
                `/repos/${repo}/actions/runs/${run.id}/attempts/${run.run_attempt}`,
                run
              );
            }
            const horizon = {
              type: "horizon",
              seq: records.length + 1,
              through: new Date(firstEvent + 60_000).toISOString(),
            };
            await Bun.write(
              stream,
              `${[manifest, ...records, horizon].map((row) => JSON.stringify(row)).join("\n")}\n`
            );
            while (Date.now() < firstEvent) await tick();
          }
          return Response.json({ total_count: 0, workflow_runs: [] });
        }
        default: {
          const environment = environments.find(
            (row) => pathname === `/repos/${repo}/environments/${encodeURIComponent(row.name)}`
          );
          if (environment !== undefined) return Response.json(environment);
          const priorAttempt = priorAttemptsBeforeWindow.find(
            (run) =>
              pathname === `/repos/${repo}/actions/runs/${run.id}/attempts/${run.run_attempt}`
          );
          if (priorAttempt !== undefined) {
            return Response.json({
              ...startedRun(priorAttempt, old),
              status: "completed",
              conclusion: "cancelled",
            });
          }
          const body = at === undefined ? undefined : reply(pathname, at, url);
          if (body instanceof Response) return body;
          const latestRun = [...completedAttempts.values()]
            .filter((run) => pathname === `/repos/${repo}/actions/runs/${run.id}`)
            .sort((left, right) => Number(right.run_attempt) - Number(left.run_attempt))[0];
          const metadata = body ?? completedAttempts.get(pathname) ?? latestRun;
          return metadata === undefined
            ? new Response(null, { status: 404 })
            : Response.json(metadata);
        }
      }
    },
  });
  onTestFinished(() => {
    controller.abort();
    server.stop(true);
  });
  const url = `http://127.0.0.1:${server.port}`;
  await Bun.write(
    config,
    JSON.stringify({
      dispatch: { url, owner: dispatchOwner, token_env: tokenEnv },
      github: {
        url,
        owner: owner.login,
        token_env: tokenEnv,
        repositories: [repo],
        deploy_repositories: [repo],
        teams,
        events_file: stream,
      },
    })
  );
  async function invoke(command: "--poll" | "--finish") {
    const child = Bun.spawn(
      [
        process.execPath,
        new URL("./record.ts", import.meta.url).pathname,
        "--config",
        config,
        "--out",
        out,
        command,
      ],
      {
        env: { [tokenEnv]: "fixture" },
        signal: controller.signal,
        stderr: "pipe",
        stdout: "ignore",
      }
    );
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    return { code, stderr };
  }
  if (pollBeforeFinish) expect(await invoke("--poll")).toEqual({ code: 0, stderr: "" });
  const { code, stderr } = await invoke(mode);
  const rows = (await Bun.file(out).text())
    .trim()
    .split("\n")
    .map((line): Row => JSON.parse(line));
  return { code, stderr, rows };
}

const pull = {
  number: 7,
  head: { sha: "abc123" },
  requested_reviewers: [],
  requested_teams: [],
};

function directReview(at: string): [DeliveryFixture, DeliveryFixture] {
  return [
    {
      event: "pull_request",
      payload: {
        action: "review_requested",
        pull_request: { ...pull, requested_reviewers: [owner] },
        requested_reviewer: owner,
        sender: requester,
      },
    },
    {
      event: "pull_request_review",
      payload: {
        action: "submitted",
        pull_request: pull,
        review: { id: 42, state: "approved", submitted_at: at, user: owner },
        sender: owner,
      },
    },
  ];
}

function reviewTimeline(path: string, at: string): Row[] | undefined {
  if (path !== `/repos/${repo}/issues/7/timeline`) return undefined;
  return [
    {
      id: 501,
      event: "review_requested",
      created_at: at,
      actor: requester,
      requested_reviewer: owner,
    },
  ];
}

function environmentReference(name: string, id: number) {
  return {
    id,
    node_id: "fixture-environment",
    name,
    url: `https://api.github.invalid/repos/${repo}/environments/${name}`,
    html_url: `https://github.invalid/${repo}/deployments/activity_log?environments_filter=${name}`,
    created_at: old,
    updated_at: old,
  };
}

function deploymentEnvironment(name: string, id: number, reviewers: Row[] = [ownerReviewer]) {
  return {
    ...environmentReference(name, id),
    protection_rules: [
      {
        id: id + 100,
        node_id: "fixture-required-reviewers",
        type: "required_reviewers",
        prevent_self_review: false,
        reviewers,
      },
    ],
    deployment_branch_policy: null,
  };
}

function approval(
  environment: string,
  environmentId: number,
  { user = owner, comment = "Deploy", state = "approved" } = {}
) {
  return [
    {
      state,
      user,
      comment,
      environments: [environmentReference(environment, environmentId)],
    },
  ];
}

function deploymentRequest(
  run: Row,
  at: string,
  environment: string,
  reviewers: Row[] = [ownerReviewer]
): DeliveryFixture {
  return {
    event: "deployment_review",
    payload: {
      action: "requested",
      environment,
      requestor: requester,
      reviewers,
      since: at,
      workflow_run: run,
    },
  };
}

function deploymentDecision(
  run: Row,
  environment: string,
  action = "approved",
  approver = owner,
  comment = "Deploy"
): DeliveryFixture {
  return {
    event: "deployment_review",
    payload: { action, environment, approver, comment, workflow_run: run },
  };
}

function completedRun(
  run: Row,
  at: string,
  conclusion: string | null = "success"
): DeliveryFixture {
  return {
    event: "workflow_run",
    payload: {
      action: "completed",
      workflow_run: { ...run, status: "completed", conclusion, updated_at: at },
      sender: requester,
    },
  };
}

function knownDeployment(at: string): DeliveryFixture[] {
  return [
    deploymentRequest(knownRun, at, "staging"),
    deploymentDecision(knownRun, "staging"),
    completedRun(knownRun, at),
  ];
}

function startedRun(run: Row, at: string) {
  return {
    ...run,
    created_at: at,
    run_started_at: at,
    updated_at: at,
    status: "in_progress",
    conclusion: null,
  };
}

function deploymentHistory(rows: Row[], run: { id: number }) {
  return rows.find(
    (row) => row.type === "deployment_history" && row.item === `${repo}/actions/runs/${run.id}`
  );
}

function deploymentCoverage(rows: Row[]) {
  return rows.find((row) => row.type === "coverage" && row.kind === "deployments");
}

test("recovers a completed deployment's approval history when both waiting lists missed it", async () => {
  const result = await runRecorder({
    mode: "--finish",
    priorAttemptsBeforeWindow: [earlierRun],
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    deliveries: (at) => [
      {
        event: "deployment_review",
        payload: {
          action: "requested",
          environment: "staging",
          requestor: requester,
          reviewers: [{ type: "User", reviewer: owner }],
          since: at,
          workflow_run: knownRun,
        },
      },
      {
        event: "deployment_review",
        payload: {
          action: "approved",
          environment: "staging",
          approver: owner,
          workflow_run: knownRun,
        },
      },
      completedRun(knownRun, at),
      completedRun(missedRun, at),
    ],
    reply: (path) => {
      if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
      if (path === `/repos/${repo}/actions/runs/93/approvals`) return approval("production", 10);
    },
  });
  const history = result.rows.filter((row) => row.type === "deployment_history");
  const unknown = history.filter((row) => row.status === "unknown");
  expect(unknown).toMatchObject([
    {
      item: `${repo}/actions/runs/93`,
      revision: "93:2",
      source_ref: `/repos/${repo}/actions/runs/93/approvals`,
      status: "unknown",
      decisions: [
        { state: "approved", actor: { kind: "github", id: "owner" }, environments: ["production"] },
      ],
    },
  ]);
  expect(unknown[0]?.reason).toEqual(expect.stringMatching(/tim(?:e|ing)/i));
  expect(history.find((row) => row.item === `${repo}/actions/runs/92`)).toMatchObject({
    status: "ok",
  });
  expect(result.rows.filter((row) => row.type === "event").map((row) => row.item)).toEqual([
    `${repo}/actions/runs/92`,
    `${repo}/actions/runs/92`,
  ]);
  expect(
    result.rows.find((row) => row.type === "coverage" && row.kind === "deployments")
  ).toMatchObject({ status: "unknown", controls: 1 });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

function dispatchCoverageEvents(at: string) {
  const asks = ["question", "approval"].flatMap((kind, index) => {
    const id = index * 2 + 1;
    return [
      {
        id,
        type: "ask.opened",
        created_at: at,
        actor: { kind: "session", id: "asker" },
        payload: {
          id: kind,
          kind,
          state: "open",
          waiting_on: "human",
          waiting_on_person: dispatchOwner,
          opened_event_id: id,
          created_at: at,
          revision: 1,
        },
      },
      {
        id: id + 1,
        type: "ask.answered",
        created_at: at,
        actor: { kind: "human", id: dispatchOwner },
        payload: { id: kind, kind, state: "answered", revision: 1 },
      },
    ];
  });
  return [
    ...asks,
    { id: 5, type: "issue.created", created_at: new Date(Date.parse(at) + 60_000).toISOString() },
  ];
}

test("checks approval history for a run that started before the window", async () => {
  const approvalPath = `/repos/${repo}/actions/runs/93/approvals`;
  const coarseRun = { id: 94, run_attempt: 2 };
  const coarseApprovalPath = `/repos/${repo}/actions/runs/94/approvals`;
  const approvalReads: string[] = [];
  const result = await runRecorder({
    mode: "--finish",
    priorAttemptsBeforeWindow: [earlierRun, { id: coarseRun.id, run_attempt: 1 }],
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    deliveries: (at) => [...knownDeployment(at), ...directReview(at)],
    runs: (at) => [
      {
        ...startedRun(missedRun, new Date(Date.parse(at) - 60_000).toISOString()),
        updated_at: at,
        status: "completed",
        conclusion: "success",
      },
      {
        ...startedRun(coarseRun, new Date(Date.parse(at) - 60_000).toISOString()),
        updated_at: `${new Date(Date.parse(at) - 1).toISOString().slice(0, 19)}Z`,
        status: "completed",
        conclusion: "success",
      },
    ],
    reply: (path, at, url) => {
      if (path === "/api/v2/events") {
        const after = Number(url.searchParams.get("after"));
        return dispatchCoverageEvents(at).filter((event) => event.id > after);
      }
      if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
      if (path === approvalPath || path === coarseApprovalPath) {
        approvalReads.push(path);
        return approval("production", 10);
      }
      return reviewTimeline(path, at);
    },
  });
  expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
  expect(
    result.rows.filter((row) => row.type === "snapshot" && row.kind === "deployments")
  ).toMatchObject([
    { phase: "start", count: 0 },
    { phase: "end", count: 0 },
  ]);
  expect(
    result.rows.filter((row) => row.type === "coverage" && row.kind !== "deployments")
  ).toMatchObject([
    { kind: "approvals", status: "ok" },
    { kind: "questions", status: "ok" },
    { kind: "code_owner_reviews", status: "ok" },
  ]);
  expect(approvalReads).toContain(approvalPath);
  expect(deploymentHistory(result.rows, missedRun)).toMatchObject({
    revision: "93:2",
    source_ref: approvalPath,
    status: "unknown",
    decisions: [
      { state: "approved", actor: { kind: "github", id: "owner" }, environments: ["production"] },
    ],
  });
  expect(approvalReads).toContain(coarseApprovalPath);
  expect(deploymentHistory(result.rows, coarseRun)).toMatchObject({
    revision: "94:2",
    source_ref: coarseApprovalPath,
    status: "unknown",
  });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "unknown", controls: 1 });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test("keeps configured team review coverage unknown after a direct review only", async () => {
  const result = await runRecorder({
    mode: "--finish",
    teams: ["example/reviewers"],
    deliveries: directReview,
    reply: reviewTimeline,
  });
  const coverage = result.rows.find(
    (row) => row.type === "coverage" && row.kind === "code_owner_reviews"
  );
  expect(coverage).toMatchObject({ status: "unknown", controls: 1 });
  expect(JSON.stringify(coverage?.reasons)).toContain("example/reviewers");
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test("retains the native ID on a submitted review close", async () => {
  const result = await runRecorder({
    mode: "--poll",
    deliveries: directReview,
    reply: reviewTimeline,
  });
  expect(result).toMatchObject({ code: 0, stderr: "" });
  expect(
    result.rows.find((row) => row.source_type === "pull_request_review.submitted")
  ).toMatchObject({ item: `${repo}#7`, action: "close", review_id: "42" });
});

test.each([
  "removed before review 42",
  "pending after review 42",
  "cleared by review 43",
  "removed in the timeline before an outside review",
])("attributes pull request reviews separately when the team is %s", async (state) => {
  const team = { slug: "reviewers", name: "Reviewers" };
  const teamPull = { ...pull, requested_teams: [team] };
  const removed = state === "removed before review 42";
  const teamReviewed = state === "cleared by review 43";
  const removalDeliveryMissing = state === "removed in the timeline before an outside review";
  const result = await runRecorder({
    mode: "--finish",
    teams: ["example/reviewers"],
    endPulls: state === "pending after review 42" ? [teamPull] : [],
    deliveries: (at) => {
      const [directRequest, directSubmission] = directReview(at);
      const deliveries: DeliveryFixture[] = [
        directRequest,
        {
          event: "pull_request",
          payload: {
            action: "review_requested",
            pull_request: { ...teamPull, requested_reviewers: [owner] },
            requested_team: team,
            sender: requester,
          },
        },
      ];
      if (removed) {
        deliveries.push({
          event: "pull_request",
          payload: {
            action: "review_request_removed",
            pull_request: { ...pull, requested_reviewers: [owner] },
            requested_team: team,
            sender: requester,
          },
        });
      }
      deliveries.push({
        ...directSubmission,
        payload: { ...directSubmission.payload, pull_request: removed ? pull : teamPull },
      });
      if (teamReviewed || removalDeliveryMissing) {
        const member = { login: removalDeliveryMissing ? "outside-reviewer" : "team-member" };
        const submittedAt = removalDeliveryMissing
          ? new Date(Date.parse(at) + 1).toISOString()
          : at;
        deliveries.push({
          event: "pull_request_review",
          payload: {
            action: "submitted",
            pull_request: pull,
            review: { id: 43, state: "approved", submitted_at: submittedAt, user: member },
            sender: member,
          },
        });
      }
      return deliveries;
    },
    reply: (path, at) => {
      const timeline = reviewTimeline(path, at);
      if (timeline === undefined) return;
      timeline.push({
        id: 502,
        event: "review_requested",
        created_at: at,
        actor: requester,
        requested_team: team,
      });
      if (removed || removalDeliveryMissing) {
        timeline.push({
          id: 503,
          event: "review_request_removed",
          created_at: at,
          actor: requester,
          requested_team: team,
        });
      }
      return timeline;
    },
  });
  const coverage = result.rows.find(
    (row) => row.type === "coverage" && row.kind === "code_owner_reviews"
  );
  if (removed) {
    expect(coverage).toMatchObject({ status: "unknown", controls: 1 });
    expect(
      result.rows.find((row) => row.source_type === "pull_request.review_request_removed")
    ).toMatchObject({ item: `${repo}#7`, action: "close", target: "example/reviewers" });
  }
  const submissions = result.rows.filter(
    (row) => row.item === `${repo}#7` && row.source_type === "pull_request_review.submitted"
  );
  expect(submissions.map((row) => [row.review_id, row.target, row.action])).toEqual([
    ["42", "owner", "close"],
    ...(teamReviewed ? [["43", "example/reviewers", "close"]] : []),
    ...(removalDeliveryMissing ? [["43", null, "close"]] : []),
  ]);
  if (removalDeliveryMissing)
    expect(submissions.find((row) => row.review_id === "43")).toMatchObject({ unmatched: true });
  expect(coverage).toMatchObject({
    status: teamReviewed ? "ok" : "unknown",
    controls: teamReviewed ? 2 : 1,
    missing_from_history: [],
    missing_from_snapshot: removalDeliveryMissing ? [`${repo}#7`] : [],
  });
  if (!teamReviewed) expect(JSON.stringify(coverage?.reasons)).toContain("example/reviewers");
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test("closes the pending team review on merge without crediting a review", async () => {
  const team = { slug: "reviewers", name: "Reviewers" };
  const teamName = "example/reviewers";
  const teamPull = { ...pull, requested_teams: [team] };
  const merger = { login: "merger" };
  const result = await runRecorder({
    mode: "--finish",
    teams: [teamName],
    deliveries: (at) => {
      const [directRequest, directSubmission] = directReview(at);
      return [
        directRequest,
        {
          event: "pull_request",
          payload: {
            action: "review_requested",
            pull_request: { ...teamPull, requested_reviewers: [owner] },
            requested_team: team,
            sender: requester,
          },
        },
        { ...directSubmission, payload: { ...directSubmission.payload, pull_request: teamPull } },
        {
          event: "pull_request",
          deliveredAt: at,
          payload: {
            action: "closed",
            pull_request: {
              ...teamPull,
              state: "closed",
              closed_at: at,
              merged: true,
              merged_at: at,
              merged_by: merger,
            },
            sender: merger,
          },
        },
      ];
    },
    reply: (path, at) =>
      reviewTimeline(path, at)?.concat({
        id: 502,
        event: "review_requested",
        created_at: at,
        actor: requester,
        requested_team: team,
      }),
  });
  expect(
    result.rows
      .filter((row) => row.source_type === "pull_request_review.submitted")
      .map((row) => [row.review_id, row.target, row.action])
  ).toEqual([["42", "owner", "close"]]);
  expect(result.rows.find((row) => row.source_type === "pull_request.closed")).toMatchObject({
    item: `${repo}#7`,
    action: "close",
    target: teamName,
    actor: { kind: "github", id: "merger" },
  });
  const coverage = result.rows.find(
    (row) => row.type === "coverage" && row.kind === "code_owner_reviews"
  );
  expect(coverage).toMatchObject({
    status: "unknown",
    controls: 1,
    missing_from_history: [],
    missing_from_snapshot: [],
  });
  expect(coverage?.reasons).toEqual([expect.stringContaining(teamName)]);
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test.each([
  "completes after finish",
  "is still running at finish",
  "started before the window and waited in it",
])("reconciles untimed approval history when run 93 %s", async (state) => {
  const result = await runRecorder({
    mode: "--finish",
    priorAttemptsBeforeWindow: [earlierRun],
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    runs: (at) =>
      state === "started before the window and waited in it" ? [] : [startedRun(missedRun, at)],
    deliveries: (at) => {
      const deliveries = knownDeployment(at);
      if (state === "completes after finish") {
        const later = new Date(Date.parse(at) + 30_000).toISOString();
        deliveries.push({
          ...completedRun(startedRun(missedRun, at), later),
          deliveredAt: later,
        });
      }
      if (state === "started before the window and waited in it") {
        deliveries.push(deploymentRequest(startedRun(missedRun, old), at, "production"));
      }
      return deliveries;
    },
    reply: (path) => {
      if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
      if (path === `/repos/${repo}/actions/runs/93/approvals`) return approval("production", 10);
    },
  });
  expect(deploymentHistory(result.rows, missedRun)).toMatchObject({
    item: `${repo}/actions/runs/93`,
    revision: "93:2",
    status: "unknown",
    decisions: [
      { state: "approved", actor: { kind: "github", id: "owner" }, environments: ["production"] },
    ],
  });
  expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "unknown", controls: 1 });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test.each(["approved", "rejected"])(
  "records an unmatched deployment decision when the gate is %s",
  async (action) => {
    const result = await runRecorder({
      mode: "--finish",
      priorAttemptsBeforeWindow: [earlierRun],
      environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
      deliveries: (at) => [
        ...knownDeployment(at),
        deploymentDecision(missedRun, "production", action),
      ],
      reply: (path) => {
        if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
        if (path === `/repos/${repo}/actions/runs/93/approvals`) {
          return approval("production", 10, { state: action });
        }
      },
    });
    const unmatched = result.rows.find(
      (row) => row.type === "event" && row.event_id === "delivery-4"
    );
    expect(unmatched).toMatchObject({
      action: "close",
      actor: { kind: "github", id: "owner" },
      item: `${repo}/actions/runs/93`,
      partition: "production",
      revision: "93:2",
      source_type: `deployment_review.${action}`,
      unmatched: true,
    });
    expect(deploymentCoverage(result.rows)).toMatchObject({ status: "unknown", controls: 1 });
    expect(result).toMatchObject({ code: 2, stderr: "" });
  }
);

test("keeps deployment history unknown when a run was cancelled while waiting on the owner", async () => {
  const result = await runRecorder({
    mode: "--finish",
    priorAttemptsBeforeWindow: [earlierRun],
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    deliveries: (at) => [
      ...knownDeployment(at),
      deploymentRequest(missedRun, at, "production"),
      completedRun(missedRun, at, "cancelled"),
    ],
    reply: (path) => {
      if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
      if (path === `/repos/${repo}/actions/runs/93/approvals`) return [];
    },
  });
  expect(deploymentHistory(result.rows, missedRun)).toMatchObject({
    revision: "93:2",
    status: "unknown",
    decisions: [],
  });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "unknown" });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test("keeps deployment history unknown when a cancelled run's gate request was missed", async () => {
  const approvalPath = `/repos/${repo}/actions/runs/93/approvals`;
  const result = await runRecorder({
    mode: "--finish",
    priorAttemptsBeforeWindow: [earlierRun],
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    deliveries: (at) => [
      ...knownDeployment(at),
      completedRun(missedRun, at, "cancelled"),
      ...directReview(at),
    ],
    runs: (at) => [
      {
        ...startedRun(missedRun, new Date(Date.parse(at) - 60_000).toISOString()),
        updated_at: at,
        status: "completed",
        conclusion: "cancelled",
      },
    ],
    reply: (path, at, url) => {
      if (path === "/api/v2/events") {
        const after = Number(url.searchParams.get("after"));
        return dispatchCoverageEvents(at).filter((event) => event.id > after);
      }
      if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("staging", 9);
      if (path === approvalPath) return [];
      return reviewTimeline(path, at);
    },
  });
  expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
  expect(
    result.rows.filter((row) => row.type === "snapshot" && row.kind === "deployments")
  ).toMatchObject([
    { phase: "start", count: 0 },
    { phase: "end", count: 0 },
  ]);
  expect(
    result.rows.filter((row) => row.type === "coverage" && row.kind !== "deployments")
  ).toMatchObject([
    { kind: "approvals", status: "ok" },
    { kind: "questions", status: "ok" },
    { kind: "code_owner_reviews", status: "ok" },
  ]);
  expect(deploymentHistory(result.rows, missedRun)).toMatchObject({
    revision: "93:2",
    source_ref: approvalPath,
    status: "unknown",
    decisions: [],
  });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "unknown", controls: 1 });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});

test.each(["stable", "deleted", "created", "duplicate", "surplus duplicate"] as const)(
  "requires a complete workflow run listing when the second page is %s",
  async (listing) => {
    const runPath = `/repos/${repo}/actions/runs`;
    const olderRuns = Array.from({ length: 101 }, (_, index) => ({
      ...startedRun({ id: index + 100, run_attempt: 1 }, old),
      status: "completed",
      conclusion: "success",
    }));
    let readCancelled = false;
    const result = await runRecorder({
      mode: "--finish",
      environments: [deploymentEnvironment("staging", 9)],
      deliveries: (at) => [...knownDeployment(at), ...directReview(at)],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        if (path === runPath) {
          const cancelled = {
            ...startedRun(earlierRun, listing === "surplus duplicate" ? old : at),
            updated_at: at,
            status: "completed",
            conclusion: "cancelled",
          };
          const all: Row[] =
            listing === "surplus duplicate"
              ? [cancelled, ...olderRuns]
              : [...olderRuns.slice(0, 100), cancelled, olderRuns[100]];
          const page = Number(url.searchParams.get("page"));
          if (page === 2) {
            if (listing === "deleted") all.shift();
            if (listing === "created") all.unshift(startedRun({ id: 201, run_attempt: 1 }, at));
            if (listing === "duplicate") all[100] = olderRuns[99];
          }
          const workflowRuns = all.slice((page - 1) * 100, page * 100);
          if (page === 2 && listing === "surplus duplicate")
            workflowRuns.push({ ...cancelled, updated_at: old });
          return { total_count: all.length, workflow_runs: workflowRuns };
        }
        if (path === `${runPath}/92/approvals`) return approval("staging", 9);
        if (path === `${runPath}/93/approvals`) {
          readCancelled = true;
          return [];
        }
        return reviewTimeline(path, at);
      },
    });
    const coverage = deploymentCoverage(result.rows);
    expect(coverage).toMatchObject({ status: "unknown", controls: 1 });
    const reason = listing === "stable" ? "reached cancelled" : "GitHub workflow run listing";
    expect(coverage?.reasons).toEqual([expect.stringContaining(reason)]);
    if (listing === "stable") expect(readCancelled).toBe(true);
    expect(result).toMatchObject({ code: 2, stderr: "" });
  }
);

test.each([
  ["an unrelated staging approval", "releaser", false],
  ["a reconciled staging approval", "owner", true],
] as const)(
  "keeps a missed production gate unknown after cancellation with %s",
  async (_label, stagingApproverLogin, stagingWaitedOnOwner) => {
    const item = `${repo}/actions/runs/93`;
    const approvalPath = `/repos/${item}/approvals`;
    const stagingApprover = { login: stagingApproverLogin };
    const result = await runRecorder({
      mode: "--finish",
      priorAttemptsBeforeWindow: [earlierRun],
      environments: [
        deploymentEnvironment("staging", 9, [{ type: "User", reviewer: stagingApprover }]),
        deploymentEnvironment("production", 10),
      ],
      deliveries: (at) => [
        deploymentRequest(knownRun, at, "production"),
        deploymentDecision(knownRun, "production"),
        completedRun(knownRun, at),
        ...(stagingWaitedOnOwner
          ? [deploymentRequest(missedRun, at, "staging"), deploymentDecision(missedRun, "staging")]
          : []),
        completedRun(missedRun, at, "cancelled"),
        ...directReview(at),
      ],
      runs: (at) => [
        {
          ...startedRun(missedRun, new Date(Date.parse(at) - 60_000).toISOString()),
          updated_at: at,
          status: "completed",
          conclusion: "cancelled",
        },
      ],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("production", 10);
        if (path === approvalPath) return approval("staging", 9, { user: stagingApprover });
        return reviewTimeline(path, at);
      },
    });
    expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
    expect(
      result.rows.filter((row) => row.type === "snapshot" && row.kind === "deployments")
    ).toMatchObject([
      { phase: "start", count: 0 },
      { phase: "end", count: 0 },
    ]);
    expect(
      result.rows.filter((row) => row.type === "coverage" && row.kind !== "deployments")
    ).toMatchObject([
      { kind: "approvals", status: "ok" },
      { kind: "questions", status: "ok" },
      { kind: "code_owner_reviews", status: "ok" },
    ]);
    expect(
      result.rows.filter(
        (row) => row.type === "event" && row.kind === "deployments" && row.item === item
      )
    ).toMatchObject(
      stagingWaitedOnOwner
        ? [
            { revision: "93:2", partition: "staging", action: "arrival", target: "owner" },
            {
              revision: "93:2",
              partition: "staging",
              action: "close",
              source_type: "deployment_review.approved",
              target: "owner",
            },
          ]
        : []
    );
    const history = deploymentHistory(result.rows, missedRun);
    expect(history).toMatchObject({
      revision: "93:2",
      source_ref: approvalPath,
      decisions: [
        {
          state: "approved",
          actor: { kind: "github", id: stagingApproverLogin },
          environments: ["staging"],
        },
      ],
    });
    expect(history?.status).toBe("unknown");
    expect(deploymentCoverage(result.rows)).toMatchObject({
      status: "unknown",
      controls: stagingWaitedOnOwner ? 2 : 1,
    });
    expect(result).toMatchObject({ code: 2, stderr: "" });
  }
);

test.each([
  ["an unobserved cancelled attempt ended inside the window", "inside", "unknown", 2],
  ["an unobserved cancelled attempt ended outside the window", "outside", "unknown", 2],
  ["the prior attempt could not be read", "unavailable", "unknown", 2],
  ["the prior attempt response named a different run", "mismatched", "unknown", 2],
  ["the prior attempt has no completion timestamp", "undated", "unknown", 2],
] as const)("checks deployment coverage when %s", async (_label, prior, status, code) => {
  const item = `${repo}/actions/runs/${missedRun.id}`;
  const runPath = `/repos/${item}`;
  const attemptPath = `${runPath}/attempts/1`;
  const revision = "93:2";
  let readPriorAttempt = false;
  const result = await runRecorder({
    mode: "--finish",
    environments: [deploymentEnvironment("production", 10)],
    // The unavailable case relies on the latest attempt's lifecycle events for discovery.
    deliveries: (at) => [
      deploymentRequest(missedRun, at, "production"),
      deploymentDecision(missedRun, "production"),
      ...(prior === "unavailable" ? [] : [completedRun(missedRun, at)]),
      ...directReview(at),
    ],
    runs: (at) =>
      prior === "unavailable"
        ? []
        : [
            {
              ...startedRun(missedRun, at),
              created_at: old,
              status: "completed",
              conclusion: "success",
            },
          ],
    reply: (path, at, url) => {
      if (path === "/api/v2/events") {
        const after = Number(url.searchParams.get("after"));
        return dispatchCoverageEvents(at).filter((event) => event.id > after);
      }
      if (prior === "unavailable" && path === `${runPath}/attempts/2`)
        return { ...startedRun(missedRun, at), status: "completed", conclusion: "success" };
      if (path === attemptPath) {
        readPriorAttempt = true;
        if (prior === "unavailable") return new Response(null, { status: 503 });
        const nativeAttempt = startedRun(earlierRun, prior === "inside" ? at : old);
        return {
          ...nativeAttempt,
          id: prior === "mismatched" ? knownRun.id : earlierRun.id,
          created_at: old,
          updated_at: prior === "undated" ? null : nativeAttempt.updated_at,
          status: "completed",
          conclusion: "cancelled",
        };
      }
      if (path === `${runPath}/approvals`) return approval("production", 10);
      return reviewTimeline(path, at);
    },
  });
  expect(
    result.rows.filter(
      (row) => row.type === "event" && row.kind === "deployments" && row.item === item
    )
  ).toMatchObject([
    { revision, partition: "production", action: "arrival", target: "owner" },
    {
      revision,
      partition: "production",
      action: "close",
      source_type: "deployment_review.approved",
      target: "owner",
    },
  ]);
  expect(
    result.rows.find(
      (row) => row.type === "deployment_history" && row.item === item && row.revision === revision
    )
  ).toMatchObject({
    status: "unknown",
    reason: expect.stringContaining("decision attempt"),
    decisions: [
      { state: "approved", actor: { kind: "github", id: "owner" }, environments: ["production"] },
    ],
  });
  expect(
    result.rows.filter((row) => row.type === "coverage" && row.kind !== "deployments")
  ).toMatchObject([
    { kind: "approvals", status: "ok" },
    { kind: "questions", status: "ok" },
    { kind: "code_owner_reviews", status: "ok" },
  ]);
  const coverage = deploymentCoverage(result.rows);
  expect(coverage).toMatchObject({ status, controls: 1 });
  if (prior === "unavailable" || prior === "mismatched" || prior === "undated") {
    expect(coverage?.reasons).toEqual([
      expect.stringContaining(attemptPath),
      expect.stringContaining("decision attempt"),
    ]);
  }
  if (prior === "outside")
    expect(
      result.rows.find(
        (row) => row.type === "deployment_history" && row.item === item && row.revision === "93:1"
      )
    ).toBeUndefined();
  expect(result).toMatchObject({ code, stderr: "" });
  expect(readPriorAttempt).toBe(true);
});

test.each([
  [
    "an event-only prior attempt with conclusion cancelled",
    "prior",
    "cancelled",
    false,
    "unknown",
    2,
  ],
  ["an event-only prior attempt with conclusion success", "prior", "success", false, "unknown", 2],
  [
    "an event-only latest attempt with conclusion cancelled",
    "latest",
    "cancelled",
    false,
    "unknown",
    2,
  ],
  ["an event-only latest attempt with conclusion missing", "latest", null, false, "unknown", 2],
  ["an event-only latest attempt with conclusion success", "latest", "success", false, "ok", 0],
  ["an event-only prior attempt with conclusion failure", "prior", "failure", false, "unknown", 2],
  [
    "an event-only latest attempt with conclusion failure",
    "latest",
    "failure",
    false,
    "unknown",
    2,
  ],
  ["a delivered completion with a stale active response", "latest", "active", true, "unknown", 2],
  [
    "a delivered completion with a verified successful response",
    "latest",
    "success",
    true,
    "ok",
    0,
  ],
  [
    "a persisted failed completion contradicted by a successful response",
    "latest",
    "success",
    "failure",
    "unknown",
    2,
  ],
] as const)(
  "reconciles %s",
  async (_label, position, conclusion, completedDelivery, status, code) => {
    const item = `${repo}/actions/runs/${missedRun.id}`;
    const runPath = `/repos/${item}`;
    const releaser = { login: "releaser" };
    let readAttempt = false;
    const ownerGateRuns = [
      position === "prior" ? missedRun : null,
      conclusion === "success" ? earlierRun : null,
    ].filter((run) => run !== null);
    const result = await runRecorder({
      mode: "--finish",
      pollBeforeFinish: completedDelivery === "failure",
      environments: [
        deploymentEnvironment("staging", 9, [{ type: "User", reviewer: releaser }]),
        deploymentEnvironment("production", 10),
      ],
      deliveries: (at) => [
        deploymentRequest(knownRun, at, "production"),
        deploymentDecision(knownRun, "production"),
        completedRun(knownRun, at),
        deploymentRequest(earlierRun, at, "staging", [{ type: "User", reviewer: releaser }]),
        deploymentDecision(earlierRun, "staging", "approved", releaser),
        ...ownerGateRuns.flatMap((run) => [
          deploymentRequest(run, at, "production"),
          deploymentDecision(
            run,
            "production",
            "approved",
            owner,
            `Deploy attempt ${run.run_attempt}`
          ),
        ]),
        ...(completedDelivery
          ? [completedRun(earlierRun, at, completedDelivery === true ? null : completedDelivery)]
          : []),
        ...directReview(at),
      ],
      runs: (at) =>
        position === "prior"
          ? [{ ...startedRun(missedRun, at), status: "completed", conclusion: "success" }]
          : [],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        const attemptPath = `${runPath}/attempts/1`;
        if (path === attemptPath || (path === runPath && position === "latest")) {
          if (path === attemptPath) readAttempt = true;
          if (conclusion === "active") return startedRun(earlierRun, at);
          return {
            ...startedRun(earlierRun, old),
            updated_at: at,
            status: "completed",
            conclusion,
          };
        }
        if (path === `/repos/${repo}/actions/runs/92/approvals`) return approval("production", 10);
        if (path === `${runPath}/approvals`)
          return [
            ...approval("staging", 9, { user: releaser }),
            ...ownerGateRuns.flatMap((run) =>
              approval("production", 10, { comment: `Deploy attempt ${run.run_attempt}` })
            ),
          ];
        return reviewTimeline(path, at);
      },
    });
    expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
    expect(
      result.rows.filter(
        (row) =>
          row.type === "event" &&
          row.kind === "deployments" &&
          row.item === item &&
          row.partition === "staging"
      )
    ).toMatchObject([{ revision: "93:1", partition: "staging", unmatched: true, target: null }]);
    expect(deploymentCoverage(result.rows)).toMatchObject({
      status,
      controls: 1 + ownerGateRuns.length,
    });
    expect(result).toMatchObject({ code, stderr: "" });
    expect(readAttempt).toBe(true);
    const unknownStatus =
      conclusion === null || conclusion === "active" || completedDelivery === "failure";
    const reason = unknownStatus
      ? "no verified status for attempt 1"
      : conclusion === "success"
        ? "decision attempt"
        : `reached ${conclusion}`;
    expect(
      result.rows.find(
        (row) => row.type === "deployment_history" && row.item === item && row.revision === "93:1"
      )
    ).toMatchObject(
      status === "ok" ? { status } : { status, reason: expect.stringContaining(reason) }
    );
  }
);

test("matches the deployment coverage table for every run of up to three attempts", () => {
  type AcceptingRow = Omit<Partial<DeploymentAttemptCoverage>, "status"> & {
    status: readonly DeploymentAttemptCoverage["status"][];
  };

  const acceptingRows: readonly AcceptingRow[] = [
    {
      source: "native",
      window: "outside",
      status: ["active"],
      conclusionPresent: false,
    },
    {
      source: "native",
      window: "outside",
      status: ["succeeded", "unsuccessful"],
      conclusionPresent: true,
    },
    {
      source: "native",
      window: "inside",
      status: ["succeeded"],
      conclusionPresent: true,
      gateOwner: "owner",
      approval: "matching",
      deliverySeen: true,
    },
  ];

  const cases: { attempt: DeploymentAttemptCoverage; accepted: boolean }[] = [];
  for (const source of ["native", "event", "snapshot"] as const) {
    for (const status of ["active", "succeeded", "unsuccessful"] as const) {
      for (const conclusionPresent of [false, true]) {
        for (const gateOwner of ["owner", "other"] as const) {
          for (const approval of ["matching", "unrelated", "missing"] as const) {
            for (const deliverySeen of [false, true]) {
              for (const window of ["inside", "outside"] as const) {
                const attempt: DeploymentAttemptCoverage = {
                  source,
                  status,
                  conclusionPresent,
                  gateOwner,
                  approval,
                  deliverySeen,
                  window,
                };
                const accepted = acceptingRows.some(
                  ({ status: acceptedStatuses, ...requiredFields }) =>
                    acceptedStatuses.includes(attempt.status) &&
                    Object.entries(requiredFields).every(
                      ([field, value]) =>
                        attempt[field as keyof DeploymentAttemptCoverage] === value
                    )
                );
                cases.push({ attempt, accepted });
              }
            }
          }
        }
      }
    }
  }

  function checkCoverage(run: readonly DeploymentAttemptCoverage[], accepted: boolean) {
    const expected = accepted ? "ok" : "unknown";
    const actual = deploymentRunCoverage(run);
    if (actual !== expected) {
      throw new Error(`Run ${JSON.stringify(run)} returned ${actual}, expected ${expected}`);
    }
  }

  checkCoverage([], false);

  const single = new Array<DeploymentAttemptCoverage>(1);
  const pair = new Array<DeploymentAttemptCoverage>(2);
  const triple = new Array<DeploymentAttemptCoverage>(3);
  let singlesChecked = 0;
  let pairsChecked = 0;
  let triplesChecked = 0;

  for (const first of cases) {
    single[0] = first.attempt;
    pair[0] = first.attempt;
    triple[0] = first.attempt;
    checkCoverage(single, first.accepted);
    singlesChecked += 1;

    for (const second of cases) {
      pair[1] = second.attempt;
      triple[1] = second.attempt;
      const pairAccepted = first.accepted && second.accepted;
      checkCoverage(pair, pairAccepted);
      pairsChecked += 1;

      for (const third of cases) {
        triple[2] = third.attempt;
        checkCoverage(triple, pairAccepted && third.accepted);
        triplesChecked += 1;
      }
    }
  }

  expect(singlesChecked).toBe(432);
  expect(pairsChecked).toBe(186_624);
  expect(triplesChecked).toBe(80_621_568);
});

test("reconciles the owner gate when another environment never waited on the owner", async () => {
  const releaser = { login: "releaser" };
  const releaseReviewer = { type: "User", reviewer: releaser };
  const result = await runRecorder({
    mode: "--finish",
    environments: [
      deploymentEnvironment("staging", 9, [ownerReviewer, releaseReviewer]),
      deploymentEnvironment("docs", 11, [releaseReviewer]),
    ],
    deliveries: (at) => [
      deploymentRequest(knownRun, at, "staging", [ownerReviewer, releaseReviewer]),
      deploymentRequest(knownRun, at, "docs", [releaseReviewer]),
      deploymentDecision(knownRun, "staging", "approved", releaser),
      completedRun(knownRun, at),
    ],
    reply: (path) => {
      if (path === `/repos/${repo}/actions/runs/92/approvals`) {
        return [
          ...approval("staging", 9, { user: releaser }),
          ...approval("docs", 11, { user: releaser }),
        ];
      }
    },
  });
  expect(deploymentHistory(result.rows, knownRun)).toMatchObject({ status: "ok" });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "ok", controls: 1, reasons: [] });
  expect(result.stderr).toBe("");
});

test.each([
  ["missed", "unknown", 2],
  ["recorded", "ok", 0],
] as const)(
  "uses historical reviewer eligibility when another environment's gate deliveries were %s",
  async (observed, status, code) => {
    const releaser = { login: "releaser" };
    const releaseReviewer = { type: "User", reviewer: releaser };
    const result = await runRecorder({
      mode: "--finish",
      pollBeforeFinish: true,
      environments: [
        deploymentEnvironment("staging", 9),
        deploymentEnvironment("production", 10, [releaseReviewer]),
      ],
      deliveries: (at) => [
        ...knownDeployment(at).slice(0, 2),
        ...(observed === "recorded"
          ? [
              deploymentRequest(knownRun, at, "production", [releaseReviewer]),
              deploymentDecision(knownRun, "production", "approved", releaser),
            ]
          : []),
        completedRun(knownRun, at),
        ...directReview(at),
      ],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        if (path === `/repos/${repo}/actions/runs/92/approvals`)
          return [...approval("staging", 9), ...approval("production", 10, { user: releaser })];
        return reviewTimeline(path, at);
      },
    });
    expect(deploymentCoverage(result.rows)).toMatchObject({ status, controls: 1 });
    expect(deploymentHistory(result.rows, knownRun)).toMatchObject({
      status,
      decisions: [{ environments: ["staging"] }, { environments: ["production"] }],
    });
    expect(result).toMatchObject({ code, stderr: "" });
  }
);

test.each([
  ["prior", "Deploy before the window", 1, false, "unknown", 2],
  ["current", "Deploy in the window", 1, false, "unknown", 2],
  ["single-attempt current", "Deploy in the window", 1, false, "ok", 0],
  ["prior with the same comment", "Deploy in the window", 1, true, "unknown", 2],
  ["repeated", "Deploy in the window", 2, false, "unknown", 2],
] as const)(
  "joins an in-window gate only to its own approval when native history returns the %s decision",
  async (label, comment, nativeCopies, beganBeforeTheRun, status, code) => {
    const rerun = label !== "single-attempt current";
    const run = rerun ? missedRun : earlierRun;
    const decision = deploymentDecision(run, "staging", "approved", owner, "Deploy in the window");
    const result = await runRecorder({
      mode: "--finish",
      pollBeforeFinish: true,
      priorAttemptsBeforeWindow: rerun ? [earlierRun] : [],
      ...(beganBeforeTheRun
        ? { captureStartedAt: new Date(Date.parse(old) - 1000).toISOString() }
        : {}),
      environments: [deploymentEnvironment("staging", 9)],
      deliveries: (at) => [
        deploymentRequest(run, at, "staging"),
        decision,
        completedRun(run, at),
        ...directReview(at),
      ],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        if (path === `/repos/${repo}/actions/runs/93/approvals`)
          return Array.from({ length: nativeCopies }, () =>
            approval("staging", 9, { comment })
          ).flat();
        return reviewTimeline(path, at);
      },
    });
    expect(deploymentCoverage(result.rows)).toMatchObject({ status, controls: 1 });
    expect(result).toMatchObject({ code, stderr: "" });
  }
);

test.each([
  ["confirmed", 1, "ok", 0],
  ["superseded by a rerun", 2, "unknown", 2],
  ["unreadable", null, "unknown", 2],
  ["for another run", "wrong-id", "unknown", 2],
] as const)(
  "uses the run-wide approval only when the latest attempt is %s after the approval read",
  async (_label, latest, status, code) => {
    const runPath = `/repos/${repo}/actions/runs/${knownRun.id}`;
    let approvalsRead = false;
    const result = await runRecorder({
      mode: "--finish",
      environments: [deploymentEnvironment("staging", 9)],
      deliveries: (at) => [...knownDeployment(at), ...directReview(at)],
      reply: (path, at, url) => {
        if (path === "/api/v2/events") {
          const after = Number(url.searchParams.get("after"));
          return dispatchCoverageEvents(at).filter((event) => event.id > after);
        }
        if (path === `${runPath}/approvals`) {
          approvalsRead = true;
          return approval("staging", 9);
        }
        if (path === runPath) {
          const completed = {
            ...startedRun(knownRun, at),
            status: "completed",
            conclusion: "success",
          };
          if (!approvalsRead) return completed;
          if (latest === null) return new Response(null, { status: 503 });
          if (latest === "wrong-id") return { ...completed, id: earlierRun.id };
          return { ...completed, run_attempt: latest };
        }
        return reviewTimeline(path, at);
      },
    });
    expect(deploymentCoverage(result.rows)).toMatchObject({ status, controls: 1 });
    expect(result).toMatchObject({ code, stderr: "" });
  }
);

test("reconciles deployment approvals from both pages of native history", async () => {
  const result = await runRecorder({
    mode: "--finish",
    environments: [deploymentEnvironment("staging", 9), deploymentEnvironment("production", 10)],
    deliveries: (at) => [
      deploymentRequest(knownRun, at, "staging"),
      deploymentRequest(knownRun, at, "production"),
      {
        event: "deployment_review",
        payload: {
          action: "approved",
          approver: owner,
          comment: "Deploy production",
          workflow_run: knownRun,
        },
      },
      deploymentDecision(knownRun, "staging"),
      completedRun(knownRun, at),
    ],
    reply: (path, _at, url) => {
      if (path !== `/repos/${repo}/actions/runs/92/approvals`) return;
      if (url.searchParams.get("page") === "2") {
        return approval("production", 10, { comment: "Deploy production" });
      }
      const next = new URL(url);
      next.searchParams.set("page", "2");
      return Response.json(approval("staging", 9), { headers: { link: `<${next}>; rel="next"` } });
    },
  });
  expect(deploymentHistory(result.rows, knownRun)).toMatchObject({
    status: "ok",
    decisions: [{ environments: ["staging"] }, { environments: ["production"] }],
  });
  expect(deploymentCoverage(result.rows)).toMatchObject({ status: "ok", controls: 2, reasons: [] });
  expect(result.stderr).toBe("");
});

test.each([
  ["without a completed team gate", false],
  ["with a completed team gate", true],
] as const)("checks native team deployment reviewer coverage %s", async (_label, teamExercised) => {
  const team = { type: "Team", reviewer: { slug: "reviewers", name: "Reviewers" } };
  const result = await runRecorder({
    mode: "--finish",
    teams: ["example/reviewers", "example/code-owners"],
    environments: [deploymentEnvironment("staging", 9, [ownerReviewer, team])],
    deliveries: (at) => [
      ...knownDeployment(at),
      ...(teamExercised
        ? [
            deploymentRequest(earlierRun, at, "staging", [ownerReviewer, team]),
            deploymentDecision(earlierRun, "staging"),
            completedRun(earlierRun, at),
          ]
        : []),
    ],
    reply: (path) => {
      if (
        path === `/repos/${repo}/actions/runs/92/approvals` ||
        path === `/repos/${repo}/actions/runs/93/approvals`
      )
        return approval("staging", 9);
    },
  });
  const coverage = deploymentCoverage(result.rows);
  if (teamExercised) {
    expect(coverage).toMatchObject({ status: "ok", controls: 2, reasons: [] });
  } else {
    expect(coverage).toMatchObject({ status: "unknown", controls: 1 });
    expect(JSON.stringify(coverage?.reasons)).toContain("example/reviewers");
  }
  expect(result.stderr).toBe("");
});

test("retains the native ID of an unrequested review from another reviewer", async () => {
  const reviewer = { login: "outside-reviewer" };
  const result = await runRecorder({
    mode: "--finish",
    deliveries: (at) => [
      ...directReview(at),
      {
        event: "pull_request_review",
        payload: {
          action: "submitted",
          pull_request: { ...pull, number: 8 },
          review: { id: 99, state: "approved", submitted_at: at, user: reviewer },
          sender: reviewer,
        },
      },
    ],
    reply: reviewTimeline,
  });
  const unrequested = result.rows.find(
    (row) => row.item === `${repo}#8` && row.source_type === "pull_request_review.submitted"
  );
  expect(unrequested).toMatchObject({
    type: "event",
    action: "close",
    actor: { kind: "github", id: "outside-reviewer" },
    review_id: "99",
    target: null,
    unmatched: true,
  });
  expect(
    result.rows.find((row) => row.type === "coverage" && row.kind === "code_owner_reviews")
  ).toMatchObject({
    status: "ok",
    controls: 1,
    missing_from_history: [],
    missing_from_snapshot: [],
  });
  expect(result).toMatchObject({ code: 2, stderr: "" });
});
