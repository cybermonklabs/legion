import { expect, test } from "bun:test";
import { appendFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createDispatchInspector } from "../../../skills/owner-proxy/scripts/kinds/follow/dispatch.ts";
import { createGitHubFollow } from "../../../skills/owner-proxy/scripts/kinds/follow/github.ts";
import { captureFollowGitHubCommand } from "../../../skills/owner-proxy/scripts/kinds/follow/github-agent.ts";
import {
  type FollowRecord,
  followMarker,
} from "../../../skills/owner-proxy/scripts/kinds/follow/records.ts";
import { followDeadline } from "../../../skills/owner-proxy/scripts/kinds/follow/steps.ts";
import {
  type FollowDecision,
  type FollowDue,
  type FollowInspection,
  type FollowWrite,
  followWriteCancelled,
} from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import { prepareFollowWork } from "../../../skills/owner-proxy/scripts/kinds/follow/wake.ts";
import {
  type FollowRuntime,
  followWorker,
} from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";
import {
  type CommandResult,
  captureCommand,
  captureKeyedDispatchCreate,
} from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const decided = "2026-03-02T20:00:00.000Z";
const after = "2026-03-02T20:05:00.000Z";
const firstWake = "2026-03-03T03:00:00.000Z";
const repository = "example/deploy";
const head = "a".repeat(40);
const pull = "https://github.com/example/deploy/pull/9";
const runUrl = "https://github.com/example/deploy/actions/runs/42";
const runPath = "/repos/example/deploy/actions/runs/42";
const jobsPath = `${runPath}/attempts/1/jobs?per_page=100`;
const artifact = "672a6884-ab89-4c56-8b92-190040000002";
const originalComment = "672a6884-ab89-4c56-8b92-190040000003";
const originalRef = `dispatch://FIXTURE-19/comment/${originalComment}`;
const session = "fixture-proxy";
const replacement = "fixture-replacement";
const target = "session:fixture-asker";
const githubAgent = "fixture-proxy[bot]";
const asker = { kind: "session", id: "fixture-asker", proven: true };
const attribution = { judge_session: session, token_id: "" };
const ownNameTokenIds: readonly unknown[] = [undefined, ""];
const config: ProxyConfig = {
  path: "/fixture/owner-proxy.yaml",
  changed_at: decided,
  ledger: "dispatch://FIXTURE",
  report_to: "file:/fixture/notices.jsonl",
  learning: "off",
  model: "fixture-model",
  owner: { github: "reviewer", email: "reviewer@example.invalid" },
  github: { orgs: ["example"], teams: [], deploy_repositories: [repository] },
  specs: {},
  projects: {},
  credentials: { grant_ttl: 60_000 },
  always_ask: [],
  sample: 0,
  shadow_minimum_answers: { approvals: 20, questions: 20, code_owner_reviews: 10, deployments: 10 },
  review_at: "03:00Z",
  kinds: {
    approvals: "shadow",
    questions: "shadow",
    code_owner_reviews: "shadow",
    deployments: "shadow",
  },
  due: {
    approval: 14_400_000,
    answer: 14_400_000,
    code_owner_review: 21_600_000,
    deployment: 7_200_000,
  },
  graph: {
    mode: "off",
    declared: false,
    person: "",
    server: "",
    repository: "",
    recordsProject: "FIXTURE",
    ownerEmail: "reviewer@example.invalid",
    ownerGithub: "reviewer",
    verdictDueMs: 86_400_000,
    metricsProject: "",
  },
};

function due(decision: Omit<FollowDecision, "at" | "project">, step: FollowDue["step"]): FollowDue {
  return {
    decision: { ...decision, at: decided, project: "FIXTURE" },
    step,
    since: decided,
    due: followDeadline(step, decided, config.due),
    stalls: 0,
  };
}

const deployment = due(
  {
    kind: "deployments",
    item: `${runUrl}#environment-8`,
    revision: {
      run_id: 42,
      run_attempt: 1,
      environment_id: 8,
      environment: "production",
      head,
      job_id: 55,
      job_name: "Deploy",
    },
    outcome: "approved",
    receipt: `${runUrl}/attempts/1#environment-8`,
  },
  "deployment_success"
);

type DispatchRoute = {
  name: string;
  source: "dispatch";
  pending: FollowDue;
  issue: string | null;
  ask: string;
  comment: string;
  scopePath: string;
  postPath: string;
  receipt: string;
  mismatch: "token" | "document" | "comment";
};

type GitHubRoute = {
  name: string;
  source: "github";
  pending: FollowDue;
  postPath: string;
  witness: string;
  receipt: string;
  mismatch: "login" | "comment id" | "run id";
  request?: string;
};

type Route = DispatchRoute | GitHubRoute;

const issueAsk = "672a6884-ab89-4c56-8b92-190040000011";
const documentAsk = "672a6884-ab89-4c56-8b92-190040000012";
const redeliveryAsk = "672a6884-ab89-4c56-8b92-190040000013";
const issueComment = "672a6884-ab89-4c56-8b92-190040000021";
const documentComment = "672a6884-ab89-4c56-8b92-190040000022";
const routes: Route[] = [
  {
    name: "Dispatch issue comment",
    source: "dispatch",
    pending: due(
      {
        kind: "approvals",
        item: `dispatch://FIXTURE-17/ask/${issueAsk}`,
        revision: { documents: [{ artifact_id: artifact, version: 5 }] },
        outcome: "approved",
        receipt: "71",
      },
      "approval_progress"
    ),
    issue: "FIXTURE-17",
    ask: issueAsk,
    comment: issueComment,
    scopePath: "/api/v1/issues/FIXTURE-17",
    postPath: "/api/v1/issues/FIXTURE-17/comments",
    receipt: `dispatch://FIXTURE-17/comment/${issueComment}`,
    mismatch: "token",
  },
  {
    name: "Dispatch approval-document comment",
    source: "dispatch",
    pending: due(
      {
        kind: "approvals",
        item: `dispatch://FIXTURE/artifact/${artifact}/ask/${documentAsk}`,
        revision: { documents: [{ artifact_id: artifact, version: 5 }] },
        outcome: "approved",
        receipt: "72",
      },
      "approval_progress"
    ),
    issue: null,
    ask: documentAsk,
    comment: documentComment,
    scopePath: `/api/v1/artifacts/${artifact}`,
    postPath: `/api/v1/artifacts/${artifact}/comments`,
    receipt: `dispatch://FIXTURE/artifact/${artifact}/comment/${documentComment}`,
    mismatch: "document",
  },
  {
    name: "Dispatch redelivery",
    source: "dispatch",
    pending: due(
      {
        kind: "questions",
        item: `dispatch://FIXTURE-19/ask/${redeliveryAsk}`,
        revision: null,
        outcome: "answered",
        receipt: "73",
      },
      "asker_action"
    ),
    issue: "FIXTURE-19",
    ask: redeliveryAsk,
    comment: originalComment,
    scopePath: "/api/v1/issues/FIXTURE-19",
    postPath: `/api/v1/comments/${originalComment}/deliveries`,
    receipt: `${originalRef}#delivery-attempt-2`,
    mismatch: "comment",
  },
  {
    name: "GitHub pull request comment",
    source: "github",
    pending: due(
      {
        kind: "code_owner_reviews",
        item: pull,
        revision: head,
        outcome: "changes_requested",
        receipt: `${pull}#pullrequestreview-60`,
      },
      "review_changes"
    ),
    postPath: "repos/example/deploy/issues/9/comments",
    witness: "/repos/example/deploy/issues/9/comments?per_page=100",
    receipt: `${pull}#issuecomment-81`,
    mismatch: "login",
    request: `@contributor Could you reply with your next step on the [requested changes](${pull}#pullrequestreview-60)?`,
  },
  {
    name: "GitHub commit comment",
    source: "github",
    pending: deployment,
    postPath: `repos/example/deploy/commits/${head}/comments`,
    witness: `/repos/example/deploy/commits/${head}/comments?per_page=100`,
    receipt: `https://github.com/example/deploy/commit/${head}#commitcomment-82`,
    mismatch: "comment id",
    request: `@deployer Could you share the next step for [this deployment](${runUrl}#environment-8)?`,
  },
  {
    name: "GitHub job rerun",
    source: "github",
    pending: deployment,
    postPath: "repos/example/deploy/actions/jobs/55/rerun",
    witness: jobsPath,
    receipt: `${runUrl}/attempts/2`,
    mismatch: "run id",
  },
];

type Scenario =
  | "accepted receipt"
  | "wrong receipt"
  | "wrong session"
  | "last source read"
  | "shared gate"
  | "same-wake report";
const scenarios: Scenario[] = [
  "accepted receipt",
  "wrong receipt",
  "last source read",
  "shared gate",
  "same-wake report",
];

interface Write {
  path: string;
  body: unknown;
  key?: string;
  command?: string[];
}

interface Gate {
  directory: string;
  executable: string;
  options: { timeoutMs: number; env: Record<string, string> };
  results: CommandResult[];
}

interface SourceFixture {
  scenario: Scenario;
  gate?: Gate;
  mark: string;
  writes: readonly Write[];
  session(): string;
  sourceRead(path: string): void;
  receiptRead(path: string): void;
  post(write: Write): void;
}

type InspectFixture = (
  pending: FollowDue,
  mark: string,
  config: ProxyConfig,
  progressOnly?: boolean
) => Promise<FollowInspection>;

function sourceAuthor(writer = session, personalToken?: string) {
  return {
    kind: "session",
    id: writer,
    proven: true,
    act: {
      session: writer,
      session_proven: true,
      ...(personalToken && { token_id: personalToken }),
    },
  };
}

function dispatchFixture(route: DispatchRoute, fixture: SourceFixture) {
  const isRetry = route.mismatch === "comment";
  const keepDelivery = route.mismatch === "token" && fixture.scenario === "same-wake report";
  const request =
    route.pending.step === "asker_action"
      ? "Please post your next action on this answer."
      : "Please start the next phase or update the approved document.";
  const text = `${request}\n\n${route.pending.decision.item}\n\n[owner-proxy follow ${fixture.mark} for ${target}]`;
  const commandBody = isRetry
    ? { target, delivery: "btw" }
    : { ask_id: route.ask, mentions: [{ target }], body: text };
  const comment = {
    id: route.comment,
    ask_id: route.ask,
    issue_key: route.issue,
    artifact_id: route.issue ? null : artifact,
    created_at: after,
    edited_at: null,
    deleted_at: null,
    author: sourceAuthor(),
    body: text,
    mentions: [{ target }],
    deliveries: [] as Record<string, unknown>[],
  };
  const stopped = {
    ...comment,
    deliveries: [
      {
        comment_id: originalComment,
        target,
        session_id: asker.id,
        attempt: 1,
        state: "failed",
        delivery: "btw",
        stopped_at: after,
      },
    ],
  };
  const unrelated = {
    ...comment,
    id: "672a6884-ab89-4c56-8b92-190040000024",
    body: "Earlier context",
  };
  const wrong = fixture.scenario === "wrong receipt" || fixture.scenario === "wrong session";
  const inspect = createDispatchInspector(
    async (_, path) => {
      const committed = fixture.writes.length === (wrong ? 1 : 2);
      if (path === `/api/v1/asks/${route.ask}`) {
        if (committed && !isRetry) fixture.receiptRead(path);
        const replies = [unrelated];
        if (isRetry) replies.push(stopped);
        if (keepDelivery) {
          replies.push({
            ...comment,
            deliveries: [
              { comment_id: route.comment, session_id: asker.id, state: "sent", attempt: 1 },
            ],
          });
        }
        if (committed && !isRetry) {
          replies.push({
            ...comment,
            author: sourceAuthor(
              fixture.scenario === "wrong session" ? "unrelated-agent" : session,
              wrong && route.mismatch === "token" && fixture.scenario !== "wrong session"
                ? "delegated-personal-token"
                : undefined
            ),
            artifact_id:
              wrong && route.mismatch === "document" ? originalComment : comment.artifact_id,
          });
        }
        return {
          ask: {
            id: route.ask,
            issue_key: route.issue,
            artifact_id: route.issue ? null : artifact,
            kind: route.pending.decision.kind === "questions" ? "question" : "approval",
            author: asker,
          },
          replies,
        };
      }
      if (isRetry && committed && path === `/api/v1/comments/${originalComment}`) {
        fixture.receiptRead(path);
        return {
          comment: {
            ...comment,
            deliveries: [
              ...stopped.deliveries,
              {
                comment_id: wrong ? issueComment : originalComment,
                target,
                session_id: asker.id,
                attempt: 2,
                state: "pending",
                delivery: "btw",
                requested_by: sourceAuthor(),
              },
            ],
          },
        };
      }
      if (path.startsWith(`${route.scopePath}/events?`)) {
        if (!keepDelivery) fixture.sourceRead("Dispatch timeline");
        return [];
      }
      if (path === `/api/v2/issues/${route.issue}?exclude=artifacts&include=reach,plan_needs`)
        return {
          key: route.issue,
          status: "in_progress",
          plan_needs: [],
          blocked_by: [],
          needs: [],
          reach: {},
        };
      if (path === `/api/v2/issues/${route.issue}/steps?limit=200&offset=0`) {
        if (keepDelivery) fixture.sourceRead("Dispatch approval workflow steps");
        return { items: [], limit: 200, offset: 0 };
      }
      if (!route.issue && path === route.scopePath)
        return { id: artifact, project: "FIXTURE", issue_key: null, created_by: asker };
      throw new Error(`Unexpected Dispatch fixture read ${path}`);
    },
    {
      session: () => fixture.session(),
      checkIdentity: async (judge_session) => ({ judge_session, token_id: "" }),
      async post(path, body, key, beforeWrite) {
        if (beforeWrite && !(await beforeWrite())) return followWriteCancelled;
        fixture.post({ path, body, key });
        if (fixture.gate) {
          const result = await captureKeyedDispatchCreate(path, key, body, {
            ...fixture.gate.options,
            keyedOutcome: true,
          });
          fixture.gate.results.push(result);
          throw new Error("Dispatch fixture command reached the command gate");
        }
        return {
          status: wrong || fixture.writes.length === 2 ? "committed_no_receipt" : "in_flight",
        };
      },
    }
  );
  return { inspect, commandBody };
}

function githubFixture(route: GitHubRoute, fixture: SourceFixture) {
  const rerun = route.mismatch === "run id";
  const commit = route.mismatch === "comment id";
  const wrong = fixture.scenario === "wrong receipt";
  const body = route.request && `${route.request}\n\n<!-- ${fixture.mark} -->`;
  const github = createGitHubFollow(
    async (_, repo, path) => {
      if (repo !== repository) throw new Error(`Unexpected GitHub fixture repository ${repo}`);
      if (
        path === route.witness ||
        (commit && fixture.scenario === "same-wake report" && path === jobsPath)
      )
        fixture.sourceRead(`GitHub ${path}`);
      if (path === "/repos/example/deploy/pulls/9")
        return Response.json({
          number: 9,
          user: { login: "contributor" },
          head: { sha: head },
          closed_at: null,
          merged_at: null,
        });
      if (path === route.witness && !rerun) {
        return Response.json([
          {
            id: 80,
            user: { login: "observer" },
            body: "Earlier context",
            created_at: after,
            ...(commit && { commit_id: head }),
          },
        ]);
      }
      if (
        path === "/repos/example/deploy/pulls/9/comments?per_page=100" ||
        path === "/repos/example/deploy/issues/9/events?per_page=100"
      )
        return Response.json([]);
      if (path === runPath) {
        const restarted = rerun && fixture.writes.length > 0;
        return Response.json({
          id: restarted && wrong ? 43 : 42,
          run_attempt: restarted ? 2 : 1,
          head_sha: head,
          status: restarted ? "queued" : rerun ? "completed" : "in_progress",
          actor: { login: "deployer" },
          triggering_actor: { login: restarted ? githubAgent : "deployer" },
          pull_requests: [],
        });
      }
      if (path === jobsPath) {
        return Response.json({
          total_count: 1,
          jobs: [
            {
              id: 55,
              run_id: 42,
              run_attempt: 1,
              head_sha: head,
              name: "Deploy",
              status: rerun ? "completed" : "in_progress",
              conclusion: rerun ? "failure" : null,
              completed_at: rerun ? after : null,
            },
          ],
        });
      }
      throw new Error(`Unexpected GitHub fixture read ${path}`);
    },
    async (command, { beforeSpawn }) => {
      if (
        command[2] === "graphql" &&
        command.includes("owner=example") &&
        command.includes("name=deploy")
      ) {
        return {
          code: 0,
          timedOut: false,
          stderr: "",
          stdout: JSON.stringify({
            data: {
              viewer: { login: githubAgent },
              repository: { nameWithOwner: repository, viewerPermission: "WRITE" },
            },
          }),
        };
      }
      if (!command.includes("POST"))
        throw new Error(`Unexpected gh fixture command ${command.join(" ")}`);
      await beforeSpawn?.();
      fixture.post({ path: command[6] ?? "", body: command[8]?.slice("body=".length), command });
      if (fixture.gate) {
        const result = await captureFollowGitHubCommand(
          [join(fixture.gate.directory, "gh"), ...command.slice(1)],
          fixture.gate.options
        );
        fixture.gate.results.push(result);
        return result;
      }
      return {
        code: 0,
        timedOut: false,
        stderr: "",
        stdout: rerun
          ? ""
          : JSON.stringify({
              id: commit ? (wrong ? 0 : 82) : 81,
              user: { login: wrong && route.mismatch === "login" ? "other-agent" : githubAgent },
              body,
              ...(commit && { commit_id: head }),
            }),
      };
    },
    undefined,
    async () => new Map([[repository, "FIXTURE"]])
  );
  return { inspect: github.inspectGitHub, commandBody: body };
}

function writeFixture(route: Route, scenario: Scenario, gate?: Gate, reportFile?: string) {
  const { pending } = route;
  const { decision } = pending;
  const fields = { ...decision, mode: "shadow", follow: pending, at: firstWake };
  const records: FollowRecord[] = [
    { ...decision, at: firstWake, type: "decision_observed", id: "decision", decision },
  ];
  if (route.source === "dispatch" && route.mismatch === "comment") {
    records.push(
      {
        ...fields,
        type: "follow_claim",
        id: "original-sending",
        state: "sending",
        session,
        action_target: target,
        action_type: "notify",
      },
      {
        ...fields,
        type: "followed",
        id: "original-delivery",
        claim_id: "original-sending",
        action_receipt: { ref: originalRef, ...attribution },
      }
    );
  }
  records.push({ ...fields, type: "next_due", id: "due" });
  const trace: string[] = [];
  const writes: Write[] = [];
  const mark = followMarker(pending);
  let now = firstWake;
  let writer = session;
  const save = (entry: { kind: string; type: string; [key: string]: unknown }) => {
    const row = { ...entry, id: `row-${records.length}`, at: now };
    if (row.type === "follow_claim" && entry.state === "sending") trace.push("claim:sending");
    records.push(row);
    return row;
  };
  const source: SourceFixture = {
    scenario,
    gate,
    mark,
    writes,
    session: () => writer,
    sourceRead(path: string) {
      trace.push(`read:${path}`);
      if (
        scenario === "same-wake report" ||
        (scenario === "last source read" && trace.includes("claim:sending"))
      ) {
        throw new Error("fixture source unavailable");
      }
    },
    receiptRead(path) {
      trace.push(`receipt:${path}`);
    },
    post(write) {
      trace.push("post");
      writes.push(write);
    },
  };
  return {
    source,
    records,
    trace,
    writes,
    save,
    resume() {
      now = "2026-03-03T04:00:00.000Z";
      writer = replacement;
    },
    runtime(inspect: InspectFixture): FollowRuntime {
      return {
        read: async () => ({
          records: [...records],
          now: new Date(now),
          due: config.due,
          mode: () => "shadow",
        }),
        inspect: (entry, operation) => inspect(entry, operation, config),
        append: async (entry, previous) =>
          previous && previous !== records.at(-1)?.id ? undefined : save(entry),
        ...(reportFile && {
          async reportCommitted(report: FollowWrite) {
            appendFileSync(reportFile, `${JSON.stringify(report)}\n`);
          },
        }),
      };
    },
  };
}

function gateFixture(source: Route["source"], directory: string): Gate {
  const executable = join(directory, source === "dispatch" ? "dispatch" : "gh");
  writeFileSync(executable, "#!/bin/sh\nprintf '%s\\n' 'fake executable reached'\n", {
    mode: 0o700,
  });
  return {
    directory,
    executable,
    options: {
      timeoutMs: 2_000,
      env: { PATH: directory, DISPATCH_URL: "https://dispatch.example.invalid" },
    },
    results: [],
  };
}

const cases = routes.flatMap((route) => {
  const checks: Scenario[] =
    route.source === "dispatch" && route.mismatch === "token"
      ? [...scenarios, "wrong session"]
      : scenarios;
  return checks.map((scenario) => ({ name: route.name, route, scenario }));
});

test.each(cases)("T6 write sweep: $name / $scenario", async ({ route, scenario }) => {
  const recordReport =
    route.source === "dispatch" && (scenario === "wrong receipt" || scenario === "wrong session");
  const scratch =
    scenario === "shared gate" || recordReport
      ? mkdtempSync(join(tmpdir(), "follow-write-sweep-"))
      : undefined;
  const gate =
    scratch && scenario === "shared gate" ? gateFixture(route.source, scratch) : undefined;
  const reportFile = scratch && recordReport ? join(scratch, "committed.jsonl") : undefined;
  try {
    const fixture = writeFixture(route, scenario, gate, reportFile);
    const adapter =
      route.source === "dispatch"
        ? dispatchFixture(route, fixture.source)
        : githubFixture(route, fixture.source);
    const { trace, writes, records } = fixture;
    const { decision } = route.pending;
    const latestClaim = () => records.findLast((row) => row.state === "sending");
    const latestResult = () =>
      records.findLast((row) => row.type === "followed" && row.id !== "original-delivery");

    if (gate) {
      const endpoint = route.source === "dispatch" ? ["--path", route.postPath] : [route.postPath];
      const control = await captureCommand(
        [gate.executable, "api", "--method", "GET", ...endpoint],
        gate.options
      );
      expect(control).toMatchObject({ code: 0, stdout: "fake executable reached\n" });
    }

    if (scenario === "same-wake report") {
      const wake = new WakeState({
        now: new Date(firstWake),
        records: [...records],
        sources: [
          {
            kind: decision.kind,
            mode: () => "shadow",
            waiting: async () => ({ ok: true, count: 0, items: [] }),
            full: async () => ({ ok: true, count: 0, items: [] }),
          },
        ],
        append: async (fields) => fixture.save(fields),
        report: async () => ({
          ownerDelivered: false,
          locallyRecorded: true,
          pending: [],
          errors: [],
        }),
        alwaysAsk: [],
      });
      const eligible = await prepareFollowWork(wake, config, {
        inspect: adapter.inspect,
        async discoverGitHub() {
          throw new Error("Unexpected review discovery in a recorded decision");
        },
        async probeDeployment() {
          throw new Error("Unexpected deployment discovery in a recorded decision");
        },
      });
      expect(trace).toHaveLength(1);
      expect(wake.reports).toEqual([
        expect.objectContaining({
          type: "source_unreadable",
          item: decision.item,
          at: firstWake,
          message: expect.stringContaining("fixture source unavailable"),
        }),
      ]);
      expect(wake.records.filter((row) => row.type === "report")).toEqual([
        expect.objectContaining({
          failure_type: "source_unreadable",
          failure_item: decision.item,
          delivery_route: "local",
        }),
      ]);
      expect(eligible.has("due")).toBe(false);
      expect(writes).toHaveLength(0);
      if (route.source === "dispatch" && route.mismatch === "token") {
        expect(wake.records.find((row) => row.state === "delivery_found")).toMatchObject({
          delivery: route.receipt,
        });
      }
      return;
    }

    const runtime = fixture.runtime(adapter.inspect);
    const result = await followWorker(runtime, "due").then(
      (output) => ({ output }),
      (error: unknown) => ({ error })
    );
    if (scenario === "last source read") {
      const claim = trace.indexOf("claim:sending");
      expect(claim).toBeGreaterThan(0);
      expect(trace.slice(claim + 1).some((event) => event.startsWith("read:"))).toBe(true);
      expect(writes).toHaveLength(0);
      expect(latestResult()?.action_receipt).toBeUndefined();
      return;
    }

    expect(
      writes,
      "error" in result ? String(result.error) : JSON.stringify(result.output)
    ).toHaveLength(1);
    const write = writes[0];
    if (!write) throw new Error("The route did not reach the POST transport fixture");
    expect(write).toMatchObject({ path: route.postPath, body: adapter.commandBody });
    expect(trace.slice(0, trace.indexOf("post")).some((entry) => entry.startsWith("read:"))).toBe(
      true
    );
    if (gate) {
      expect(gate.results).toEqual([
        expect.objectContaining({
          code: 77,
          stdout: "",
          dispatchRefusal: expect.objectContaining({
            destination:
              route.source === "dispatch"
                ? route.postPath
                : `github://github.com/${route.postPath}`,
          }),
        }),
      ]);
      expect(latestResult()?.action_receipt).toBeUndefined();
      return;
    }

    if (route.source === "github") {
      expect(write.command).toEqual([
        "gh",
        "api",
        "--hostname",
        "github.com",
        "--method",
        "POST",
        route.postPath,
        ...(route.request ? ["--raw-field", `body=${adapter.commandBody}`] : []),
      ]);
      expect(latestClaim()).toMatchObject({ type: "follow_claim", state: "sending" });
      expect(records.some((row) => row.action_key !== undefined)).toBe(false);
      if (scenario === "wrong receipt") {
        expect(result).toMatchObject({ error: expect.any(Error) });
        expect(latestResult()?.action_receipt).toBeUndefined();
      } else {
        expect(result).toMatchObject({ output: { state: "stalled" } });
        expect(latestResult()?.action_receipt).toBe(route.receipt);
      }
      return;
    }

    expect(write.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
    const claim = latestClaim();
    expect(claim).toMatchObject({
      action_key: write.key,
      action_writer: { judge_session: session },
    });
    expect(ownNameTokenIds).toContain(field(claim?.action_writer, "token_id"));
    if (recordReport) {
      expect(result).toMatchObject({ output: { state: "committed_unattributed" } });
      expect(latestResult()?.action_receipt).toBeUndefined();
      if (!reportFile) throw new Error("No local report sink");
      expect(
        trace.slice(trace.indexOf("post") + 1).some((entry) => entry.startsWith("receipt:"))
      ).toBe(true);
      const report = readFileSync(reportFile, "utf8");
      expect(
        report
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toEqual([
        {
          key: `follow-through:${write.key}`,
          item: route.mismatch === "comment" ? originalRef : decision.item,
          operation: route.mismatch === "comment" ? "follow_comment_delivery" : "follow_comment",
        },
      ]);
      if (!claim) throw new Error("No sending claim to retry");
      await followWorker(runtime, claim.id);
      expect(writes).toHaveLength(1);
      expect(readFileSync(reportFile, "utf8")).toBe(report);
    } else {
      expect(result).toMatchObject({ output: { state: "pending", entry: claim?.id } });
      expect(latestResult()).toBeUndefined();
      if (!claim) throw new Error("No keyed checkpoint to resume");
      fixture.resume();
      await followWorker(runtime, claim.id);
      expect(writes).toEqual([write, write]);
      expect(latestClaim()?.action_writer).toMatchObject({ judge_session: replacement });
      expect(ownNameTokenIds).toContain(field(latestClaim()?.action_writer, "token_id"));
      expect(latestResult()?.action_receipt).toMatchObject({
        ref: route.receipt,
        judge_session: session,
      });
      expect(ownNameTokenIds).toContain(field(latestResult()?.action_receipt, "token_id"));
      expect(
        trace.slice(trace.lastIndexOf("post") + 1).some((entry) => entry.startsWith("receipt:"))
      ).toBe(true);
    }
  } finally {
    if (scratch) rmSync(scratch, { recursive: true });
  }
});
