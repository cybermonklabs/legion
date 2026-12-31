import { expect, onTestFinished, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { setImmediate as tick } from "node:timers/promises";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Row } from "./record-model.ts";

const repo = "example/widget";
const repository = { full_name: repo };
const owner = { login: "owner" };
const requester = { login: "requester" };
const tokenEnv = "GITHUB_RECORDER_FIXTURE_TOKEN";
const old = "2020-01-01T00:00:00Z";
const fixtureRoot = temporaryDirectory("github-recorder", { root: memoryRoot() });

interface DeliveryFixture {
  event: string;
  payload: Row;
}

async function runRecorder({
  mode,
  teams = [],
  deliveries,
  reply = () => undefined,
}: {
  mode: "--poll" | "--finish";
  teams?: string[];
  deliveries: (at: string) => DeliveryFixture[];
  reply?: (path: string, at: string) => unknown;
}) {
  const dir = mkdtempSync(join(fixtureRoot, "cli-"));
  const config = join(dir, "config.json");
  const out = join(dir, "evidence.jsonl");
  const stream = join(dir, "github.jsonl");
  const manifest = {
    type: "stream",
    stream_id: "fixture-app",
    started_at: old,
    repositories: [repo],
    events: ["pull_request", "pull_request_review", "deployment_review", "workflow_run"],
  };
  await Bun.write(stream, `${JSON.stringify(manifest)}\n`);
  let at: string | undefined;
  let start: number | undefined;
  const controller = new AbortController();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "GET" || request.headers.get("Authorization") !== "Bearer fixture") {
        return new Response(null, { status: 401 });
      }
      const { pathname, searchParams } = new URL(request.url);
      switch (pathname) {
        case "/api/v1/whoami":
          return Response.json({ kind: "agent", owner: "owner@example.invalid" });
        case "/api/v1/inbox":
        case "/api/v1/events/log": {
          const cut = searchParams.get("as_of");
          if (cut === null) return Response.json([]);
          start = Date.parse(cut);
          return Response.json([], { headers: { "Dispatch-As-Of": cut } });
        }
        case `/repos/${repo}/pulls`:
          return Response.json([]);
        case "/user":
          return Response.json(owner);
        case `/repos/${repo}/actions/runs`: {
          if (searchParams.get("status") !== "waiting") return new Response(null, { status: 400 });
          if (at === undefined) {
            if (start === undefined) return new Response(null, { status: 400 });
            const firstEvent = start + 1;
            at = new Date(firstEvent).toISOString();
            const records = deliveries(at).map(({ event, payload }, index) => ({
              type: "delivery",
              seq: index + 1,
              event_id: `delivery-${index + 1}`,
              event,
              delivered_at: at,
              payload: { repository, ...payload },
            }));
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
          const body = at === undefined ? undefined : reply(pathname, at);
          return body === undefined ? new Response(null, { status: 404 }) : Response.json(body);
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
      dispatch: { url, owner: "owner@example.invalid", token_env: tokenEnv },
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
  const child = Bun.spawn(
    [
      process.execPath,
      new URL("./record.ts", import.meta.url).pathname,
      "--config",
      config,
      "--out",
      out,
      mode,
    ],
    { env: { [tokenEnv]: "fixture" }, signal: controller.signal, stderr: "pipe", stdout: "ignore" }
  );
  const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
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

function directReview(at: string): DeliveryFixture[] {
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

function reviewTimeline(path: string, at: string) {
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

function approval(environment: string, environmentId: number) {
  return [
    {
      state: "approved",
      user: owner,
      comment: "Deploy",
      environments: [
        {
          id: environmentId,
          node_id: "fixture-environment",
          name: environment,
          url: `https://api.github.invalid/repos/${repo}/environments/${environment}`,
          html_url: `https://github.invalid/${repo}/deployments/activity_log?environments_filter=${environment}`,
          created_at: old,
          updated_at: old,
        },
      ],
    },
  ];
}

test("recovers a completed deployment's approval history when both waiting lists missed it", async () => {
  const knownRun = { id: 92, run_attempt: 1 };
  const result = await runRecorder({
    mode: "--finish",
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
      ...[knownRun, { id: 93, run_attempt: 2 }].map((run) => ({
        event: "workflow_run",
        payload: {
          action: "completed",
          workflow_run: { ...run, updated_at: at },
          sender: requester,
        },
      })),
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
