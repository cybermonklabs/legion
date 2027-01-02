import { afterAll, beforeAll, expect, onTestFinished, test } from "bun:test";
import { appendFileSync, copyFileSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { listWaitingAsks, readEventPage } from "./dispatch-source.ts";
import { runRecordCommand } from "./record.ts";
import { DispatchRecorder } from "./record-dispatch.ts";
import { SourceError } from "./record-model.ts";
import { dispatchAnswerRequest, projectReply } from "./request-evidence.ts";

const repo = "example/widget";
const owner = "owner@example.invalid";
const old = "2020-01-01T00:00:00.000Z";
const fixtureRoot = temporaryDirectory("owner-recorder", { root: memoryRoot() });
const tokenEnv = "RECORDER_FIXTURE_TOKEN";
let priorToken: string | undefined;

beforeAll(() => {
  priorToken = process.env[tokenEnv];
  process.env[tokenEnv] = "fixture";
});
afterAll(() => {
  if (priorToken === undefined) delete process.env[tokenEnv];
  else process.env[tokenEnv] = priorToken;
});

function fixture(signal?: AbortSignal) {
  const dir = mkdtempSync(join(fixtureRoot, "record-"));
  const output = join(dir, "evidence.jsonl");
  const configPath = join(dir, "config.json");
  const streamPath = join(dir, "github.jsonl");
  const events: { id: number; type: string; created_at: string; payload: object; actor: object }[] =
    [];
  let dispatchOwner = owner;
  let failLog = false;
  let inbox: (cut: string | null) => object[] = () => [];
  let onAnchor: ((cut: string) => void) | undefined;
  const timelines = new Map<number, object[]>();
  let pulls: object[] = [];
  const historical = new Map<string, object>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const params = url.searchParams;
      const asOf = params.get("as_of");
      const headers = asOf ? { "Dispatch-As-Of": asOf } : undefined;
      if (request.method !== "GET" || request.headers.get("Authorization") !== "Bearer fixture") {
        return new Response(null, { status: 401 });
      }
      if (url.pathname.startsWith("/api/v1/")) return new Response(null, { status: 410 });
      switch (url.pathname) {
        case "/api/v2/me":
          return Response.json({ kind: "agent", person: dispatchOwner, cut: null });
        case "/api/v2/asks": {
          if (
            params.get("state") !== "open" ||
            params.get("waiting_on") !== owner ||
            params.get("sort") !== "created_at"
          ) {
            return new Response(null, { status: 400 });
          }
          const items = inbox(asOf);
          const limit = Number(params.get("limit"));
          const offset = Number(params.get("offset") ?? "0");
          return Response.json(
            {
              items: items.slice(offset, offset + limit),
              total: items.length,
              count: items.length,
              limit,
              offset,
              as_of: asOf ?? new Date().toISOString(),
            },
            { headers }
          );
        }
        case "/api/v2/events": {
          if (failLog) return new Response(null, { status: 503 });
          if (asOf && onAnchor) {
            const prepare = onAnchor;
            onAnchor = undefined;
            prepare(asOf);
          }
          const after = Number(params.get("after") ?? "0");
          const limit = Number(params.get("limit"));
          const visible = events.filter(
            (e) =>
              e.id > after &&
              (!asOf ||
                e.created_at.slice(0, -1).padEnd(29, "0") <= asOf.slice(0, -1).padEnd(29, "0"))
          );
          if (params.get("sort") === "-id") visible.reverse();
          return Response.json(
            {
              items: visible.slice(0, limit),
              total: null,
              next:
                visible.length > limit
                  ? `/api/v2/events?after=${visible[limit - 1].id}&limit=${limit}`
                  : null,
            },
            { headers }
          );
        }
        case "/api/v2/asks/ask-a":
        case "/api/v2/asks/ask-b":
        case "/api/v2/asks/other": {
          const ask = historical.get(`${url.pathname.split("/").at(-1)}:${asOf ?? ""}`);
          if (ask instanceof Response) return ask.clone();
          return ask ? Response.json(ask, { headers }) : new Response(null, { status: 404 });
        }
        case "/user":
          return Response.json({ login: "owner" });
        case `/repos/${repo}/pulls`:
          return Response.json(pulls);
        case `/repos/${repo}/actions/runs`:
          return Response.json({ total_count: 0, workflow_runs: [] });
        case `/repos/${repo}/actions/runs/92`:
        case `/repos/${repo}/actions/runs/92/attempts/1`:
          return Response.json({
            id: 92,
            run_attempt: 1,
            status: "completed",
            conclusion: "success",
            updated_at: new Date().toISOString(),
          });
        case `/repos/${repo}/actions/runs/92/approvals`:
          return Response.json([
            {
              state: "approved",
              user: { login: "owner" },
              comment: "Deploy",
              environments: [{ name: "fixture" }],
            },
          ]);
        case `/repos/${repo}/environments`:
          return Response.json({ total_count: 1, environments: [{ name: "fixture" }] });
        case `/repos/${repo}/environments/fixture`:
          return Response.json({
            name: "fixture",
            protection_rules: [
              {
                type: "required_reviewers",
                reviewers: [{ type: "User", reviewer: { login: "owner" } }],
              },
            ],
          });
        case `/repos/${repo}/issues/7/timeline`:
        case `/repos/${repo}/issues/9/timeline`:
          return Response.json(timelines.get(Number(url.pathname.split("/").at(-2))) ?? []);
        default:
          return new Response(null, { status: 404 });
      }
    },
  });
  onTestFinished(() => {
    server.stop(true);
  });
  const url = `http://127.0.0.1:${server.port}`;
  const config = {
    dispatch: { url, owner, token_env: "RECORDER_FIXTURE_TOKEN" },
    github: {
      url,
      owner: "owner",
      token_env: "RECORDER_FIXTURE_TOKEN",
      repositories: [repo],
      deploy_repositories: [repo],
      teams: ["example/reviewers"],
      events_file: streamPath,
    },
  };
  writeFileSync(configPath, JSON.stringify(config));
  const stream = (row: object) => appendFileSync(streamPath, `${JSON.stringify(row)}\n`);
  stream({
    type: "stream",
    stream_id: "fixture-app",
    started_at: old,
    repositories: [repo],
    events: ["pull_request", "pull_request_review", "deployment_review", "workflow_run"],
  });
  function dispatch(
    id: number,
    type: string,
    payload: object,
    actor = { kind: "session", id: "asker" },
    created_at = new Date().toISOString()
  ) {
    events.push({ id, type, created_at, payload, actor });
    return created_at;
  }
  function opened(id: string, event: number, kind: string, waiting: string) {
    const payload = {
      id,
      kind,
      state: "open",
      opened_event_id: event,
      revision: 1,
      asked_of: null,
    };
    const at = dispatch(event, "ask.opened", payload);
    historical.set(`${id}:${at}`, { ...payload, waiting_on: "human", waiting_on_person: waiting });
  }
  function closed(id: string, event: number, kind: string) {
    dispatch(
      event,
      "ask.answered",
      { id, kind, state: "answered", revision: 1 },
      { kind: "human", id: owner }
    );
  }
  function read() {
    return readFileSync(output, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
  }
  const command = ["--config", configPath, "--out", output];
  async function run(flag: string, ...args: string[]) {
    signal?.throwIfAborted();
    let stdout = "";
    let stderr = "";
    const code = await runRecordCommand([...command, flag, ...args], {
      log: (message) => {
        stdout += `${message}\n`;
      },
      error: (message) => {
        stderr += `${message}\n`;
      },
    }).finally(() => signal?.throwIfAborted());
    return { code, stdout, stderr };
  }
  async function runCLI(flag: string, ...args: string[]) {
    signal?.throwIfAborted();
    const child = Bun.spawn(
      [
        process.execPath,
        new URL("./record.ts", import.meta.url).pathname,
        ...command,
        flag,
        ...args,
      ],
      {
        env: { [tokenEnv]: "fixture" },
        signal,
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]).finally(() => signal?.throwIfAborted());
    return { code, stdout, stderr };
  }
  return {
    output,
    run,
    runCLI,
    stream,
    read,
    prepareAnchor: (prepare: (cut: string) => void) => {
      onAnchor = prepare;
    },
    setInbox: (read: (cut: string | null) => object[]) => {
      inbox = read;
    },
    waiting: (cut?: string) => new DispatchRecorder(config.dispatch).waiting(cut),
    setHistoricalAsk: (item: string, at: string, ask: object) => {
      historical.set(`${item}:${at}`, ask);
    },
    dispatch,
    setPulls: (rows: object[]) => {
      pulls = rows;
    },
    setDeploymentRepositories: (repositories: string[]) => {
      config.github.deploy_repositories = repositories;
      writeFileSync(configPath, JSON.stringify(config));
    },
    opened,
    closed,
    stop: () => server.stop(true),
    setTimeline: (rows: object[], number = 7) => {
      timelines.set(number, rows);
    },
    rejectLog: () => {
      failLog = true;
    },
    changeOwner: () => {
      dispatchOwner = "different@example.invalid";
    },
    removeHistory: () =>
      writeFileSync(
        configPath,
        JSON.stringify({ ...config, github: { ...config.github, events_file: null } })
      ),
  };
}

test("Dispatch answer attribution separates the owner, cover and proxy", async () => {
  const f = fixture();
  const cover = "93e57aef-a0e2-7579-975a-18f948164a6a";
  const judge = "f85127b2-dfc0-7764-af10-62d153dfd4da";
  const grantTokenId = "fixture-owner-token-id";
  const token = { token_id: grantTokenId, session: judge };
  const cases = [
    { want: "owner" },
    { want: "other", actor: "someone@example.invalid" },
    { want: "cover", act: { session: cover } },
    { want: "other", act: { session: cover, token_name: "unverified token" } },
    { want: "proxy", act: token, request: judge },
    { want: "other", act: { ...token, token_id: "different-token" }, request: judge },
    { want: "other", act: { ...token, session: crypto.randomUUID() }, request: judge },
    { want: "other", act: token, request: crypto.randomUUID() },
  ];
  try {
    f.dispatch(8, "issue.created", {});
    expect(await f.run("--poll")).toMatchObject({ code: 0 });
    const requests = [];
    const expected: [string, string][] = [];
    for (const [index, sample] of cases.entries()) {
      const item = crypto.randomUUID();
      const opened = 12 + index * 2;
      f.dispatch(opened, "ask.opened", {
        id: item,
        kind: "question",
        state: "open",
        waiting_on: "human",
        waiting_on_person: owner,
      });
      const answerAt = new Date().toISOString();
      f.dispatch(
        opened + 1,
        "ask.answered",
        {
          id: item,
          kind: "question",
          state: "answered",
          answer: {
            at: answerAt,
            user: sample.actor ?? owner,
            act: sample.act,
            text: "private answer",
          },
        },
        { kind: "user", id: sample.actor ?? owner }
      );
      if (sample.request) {
        requests.push({
          id: crypto.randomUUID(),
          service: "dispatch",
          route: "/api/v2/answers",
          item,
          phase: "response",
          method: "POST",
          status: 201,
          idempotency_replayed: false,
          credential: "owner-write",
          judge_session: sample.request,
          reply: { schema: "dispatch-answer", item, at: answerAt, event_ids: [String(opened + 1)] },
        });
      }
      expected.push([item, sample.want]);
    }
    expect(await f.run("--poll")).toMatchObject({ code: 0 });
    const source = f.read().filter((row) => row.source_type === "ask.answered");
    expect(source).toHaveLength(cases.length);
    const ownAnswer = source.find((row) => row.item === expected[0]?.[0]);
    expect(ownAnswer).toHaveProperty("answer_act", null);
    expect(source.find((row) => row.item === expected[2]?.[0])?.answer_act).toMatchObject({
      session: cover,
      has_personal_token: false,
    });
    expect(source.find((row) => row.item === expected[4]?.[0])?.answer_act).toMatchObject({
      session: judge,
      token_id: grantTokenId,
      has_personal_token: true,
    });
    expect(readFileSync(f.output, "utf8")).not.toContain("private answer");
    const config = `${f.output}.attribution`;
    const log = `${f.output}.requests`;
    writeFileSync(
      config,
      JSON.stringify({
        owner,
        cover_session: cover,
        proxy_senders: [{ session: judge, token_id: grantTokenId, credential: "owner-write" }],
      })
    );
    writeFileSync(log, requests.map((request) => JSON.stringify(request)).join("\n"));
    const check = Bun.spawn(
      [
        process.execPath,
        new URL("./dispatch-answer-check.ts", import.meta.url).pathname,
        config,
        f.output,
        log,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const [code, output, stderr] = await Promise.all([
      check.exited,
      new Response(check.stdout).json(),
      new Response(check.stderr).text(),
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(
      output.answers.map((row: { item: string; attribution: string }) => [
        row.item,
        row.attribution,
      ])
    ).toEqual(expected);
    expect(output.answers[4].request_id).toBe(requests[0]?.id);
    expect(output.answers[7].request_id).toBeUndefined();
  } finally {
    f.stop();
  }
});

test("Dispatch standalone review attribution requires matching native, request and broker evidence", async () => {
  const f = fixture();
  const cover = "93e57aef-a0e2-7579-975a-18f948164a6a";
  const judge = "f85127b2-dfc0-7764-af10-62d153dfd4da";
  const otherJudge = "6c03c0da-302b-4b52-b712-2be6c953f262";
  const tokenId = "fixture-owner-token-id";
  const credential = "owner-write";
  const route = { path: "/api/v2/answers" };
  const names = {
    projects: new Set<string>(),
    repositories: new Set<string>(),
    brokerSecrets: new Map<string, string>(),
  };
  const otherArtifact = "6c03c0da-302b-4b52-b712-2be6c953f261";
  const cases = [
    { event: 12, outcome: "approved" },
    { event: 13, outcome: "changes_requested" },
    { event: 14, outcome: "approved", receiptVersion: 4 },
    { event: 15, outcome: "approved", receiptOutcome: "changes_requested" },
    { event: 16, outcome: "approved", receiptEvent: 99 },
    { event: 17, outcome: "approved", receiptArtifact: otherArtifact },
    { event: 18, outcome: "approved", ask: crypto.randomUUID() },
    { event: 19, outcome: "approved", carried: 1 },
    { event: 20, outcome: "approved", replayed: true },
    { event: 21, outcome: "approved", sender: otherJudge },
  ];
  f.dispatch(8, "issue.created", {});
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const requests = cases.map((sample) => {
    const item = crypto.randomUUID();
    const session = sample.sender ?? judge;
    const actor = {
      kind: "user",
      id: owner,
      proven: true,
      act: { session, token_id: tokenId },
    };
    const at = f.dispatch(
      sample.event,
      `artifact.${sample.outcome}`,
      {
        artifact_id: item,
        version: 3,
        kind: "person",
        ask_id: sample.ask ?? null,
        carries_version: sample.carried ?? null,
        actor,
        name: "spec.md",
        reason: "private review reason",
      },
      actor
    );
    const request = {
      outcome: sample.receiptOutcome ?? sample.outcome,
      artifacts: [{ id: sample.receiptArtifact ?? item, version: sample.receiptVersion ?? 3 }],
    };
    const write = dispatchAnswerRequest(
      route,
      new TextEncoder().encode(JSON.stringify(request)).buffer
    );
    expect(write).toBeDefined();
    const projected = projectReply(
      "dispatch",
      route.path,
      {
        ...request,
        ask_id: null,
        created_at: new Date(Date.parse(at) - 1).toISOString(),
        write_recipients: { event_ids: [sample.receiptEvent ?? sample.event] },
      },
      names,
      undefined,
      write
    );
    if (!("requestItem" in projected)) throw new Error("Missing standalone review receipt");
    const { requestItem, ...reply } = projected;
    return {
      id: `request-${sample.event}`,
      service: "dispatch",
      route: route.path,
      item: requestItem,
      phase: "response",
      method: "POST",
      status: 201,
      idempotency_replayed: sample.replayed ?? false,
      credential,
      judge_session: session,
      reply,
    };
  });
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const evidence = f.read();
  expect(evidence.filter((row) => row.type === "event")).toEqual([]);
  expect(
    evidence.filter((row) => row.type === "dispatch_artifact_review").map((row) => row.event_id)
  ).toEqual(["12", "13", "14", "15", "16", "17", "20", "21"]);
  expect(readFileSync(f.output, "utf8")).not.toContain("private review reason");
  const config = `${f.output}.attribution`;
  const log = `${f.output}.requests`;
  const grantLog = `${f.output}.grants`;
  const bindings = `${f.output}.bindings`;
  const controls = `${f.output}.controls`;
  const grantId = crypto.randomUUID();
  const secret = "fixture-dispatch-secret";
  writeFileSync(
    grantLog,
    JSON.stringify({
      id: 42,
      kind: "grant.used",
      at: old,
      grant_id: grantId,
      session: { session_id: judge },
      raw: { names: [secret] },
    })
  );
  writeFileSync(
    bindings,
    JSON.stringify({
      release_id: 42,
      grant_id: grantId,
      secret,
      credential,
      token_id: tokenId,
      control_event_id: "7",
    })
  );
  writeFileSync(
    controls,
    JSON.stringify({
      type: "event",
      source: "dispatch",
      source_type: "ask.answered",
      event_id: "7",
      actor: { kind: "user", id: owner, proven: true },
      answer_by: owner,
      answer_at: old,
      answer_act: { session: judge, token_id: tokenId, has_personal_token: true },
    })
  );
  writeFileSync(
    config,
    JSON.stringify({
      owner,
      cover_session: cover,
      proxy_senders: [judge, otherJudge].map((session) => ({
        session,
        token_id: tokenId,
        credential,
      })),
      broker_grant_log: grantLog,
      dispatch_grant_bindings: bindings,
      dispatch_grant_controls: controls,
    })
  );
  writeFileSync(log, requests.map((request) => JSON.stringify(request)).join("\n"));
  const checker = new URL("./dispatch-answer-check.ts", import.meta.url).pathname;
  const child = Bun.spawn([process.execPath, checker, config, f.output, log], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(JSON.parse(stdout)).toMatchObject({
    checked: 8,
    answers: [
      { event_id: "12", attribution: "proxy", request_id: "request-12" },
      { event_id: "13", attribution: "proxy", request_id: "request-13" },
      { event_id: "14", attribution: "other" },
      { event_id: "15", attribution: "other" },
      { event_id: "16", attribution: "other" },
      { event_id: "17", attribution: "other" },
      { event_id: "20", attribution: "other" },
      { event_id: "21", attribution: "other" },
    ],
  });
});

test.each([
  ["matching end snapshot", false],
  ["waiting pull request missing from history", true],
])("cursor replay and window coverage: %s", async (_label, unseenWaitingPull) => {
  const controller = new AbortController();
  onTestFinished(() => controller.abort());
  const f = fixture(controller.signal);
  try {
    f.dispatch(8, "issue.created", {});
    expect(await f.run("--poll")).toMatchObject({ code: 0 });
    f.opened("ask-a", 12, "question", owner);
    f.closed("ask-a", 14, "question");
    f.opened("ask-b", 18, "approval", owner);
    f.closed("ask-b", 21, "approval");
    f.opened("other", 25, "question", "someone@example.invalid");
    f.closed("other", 27, "question");
    const at = new Date().toISOString();
    const team = { slug: "reviewers" };
    const teamReviewer = { login: "team-member" };
    f.setTimeline([
      {
        id: 501,
        event: "review_requested",
        created_at: at,
        actor: { login: "requester" },
        requested_team: team,
      },
    ]);
    const pull_request = {
      number: 7,
      head: { sha: "abc123" },
      requested_reviewers: [],
      requested_teams: [],
    };
    const repository = { full_name: repo };
    const sender = { login: "requester" };
    f.stream({
      type: "delivery",
      seq: 1,
      event_id: "request-delivery",
      event: "pull_request",
      delivered_at: at,
      payload: {
        action: "review_requested",
        pull_request: { ...pull_request, requested_teams: [team] },
        repository,
        sender,
        requested_team: team,
      },
    });
    f.stream({
      type: "delivery",
      seq: 2,
      event_id: "close-delivery",
      event: "pull_request_review",
      delivered_at: at,
      payload: {
        action: "submitted",
        pull_request,
        repository,
        sender: teamReviewer,
        review: { id: 43, state: "approved", submitted_at: at, user: teamReviewer },
      },
    });
    const reviewer = { login: "owner" };
    const directPull = {
      number: 9,
      head: { sha: "def456" },
      requested_reviewers: [],
      requested_teams: [],
    };
    f.setTimeline(
      [
        {
          id: 502,
          event: "review_requested",
          created_at: at,
          actor: sender,
          requested_reviewer: reviewer,
        },
      ],
      directPull.number
    );
    f.stream({
      type: "delivery",
      seq: 3,
      event_id: "direct-request-delivery",
      event: "pull_request",
      delivered_at: at,
      payload: {
        action: "review_requested",
        pull_request: { ...directPull, requested_reviewers: [reviewer] },
        repository,
        sender,
        requested_reviewer: reviewer,
      },
    });
    f.stream({
      type: "delivery",
      seq: 4,
      event_id: "direct-review-delivery",
      event: "pull_request_review",
      delivered_at: at,
      payload: {
        action: "submitted",
        pull_request: directPull,
        repository,
        sender: reviewer,
        review: { id: 42, state: "approved", submitted_at: at, user: reviewer },
      },
    });
    const deployment = { id: 92, run_attempt: 1, head_sha: "a94" };
    const environment = "fixture";
    f.stream({
      type: "delivery",
      seq: 5,
      event_id: "pending-delivery",
      event: "deployment_review",
      delivered_at: at,
      payload: {
        action: "requested",
        repository,
        requestor: sender,
        environment,
        since: at,
        workflow_run: deployment,
        reviewers: [{ type: "User", reviewer: { login: "owner" } }],
      },
    });
    f.stream({
      type: "delivery",
      seq: 6,
      event_id: "approved-delivery",
      event: "deployment_review",
      delivered_at: at,
      payload: {
        action: "approved",
        repository,
        approver: { login: "owner" },
        since: at,
        workflow_run: deployment,
      },
    });
    f.stream({ type: "horizon", seq: 7, through: new Date().toISOString() });
    expect(await f.run("--poll")).toMatchObject({ code: 0 });
    appendFileSync(f.output, '{"type":"event","event_id":"uncommitted"}\n{"type":');
    const replayPoll = unseenWaitingPull ? f.run : f.runCLI;
    expect(await replayPoll("--poll")).toMatchObject({ code: 0 });
    const evidence = f.read();
    const rows = evidence.filter((r) => r.type === "event");
    expect(rows.map((r) => [r.event_id, r.item, r.kind, r.action])).toEqual([
      ["12", "ask-a", "questions", "arrival"],
      ["14", "ask-a", "questions", "close"],
      ["18", "ask-b", "approvals", "arrival"],
      ["21", "ask-b", "approvals", "close"],
      ["request-delivery", `${repo}#7`, "code_owner_reviews", "arrival"],
      ["close-delivery", `${repo}#7`, "code_owner_reviews", "close"],
      ["direct-request-delivery", `${repo}#9`, "code_owner_reviews", "arrival"],
      ["direct-review-delivery", `${repo}#9`, "code_owner_reviews", "close"],
      ["pending-delivery", `${repo}/actions/runs/92`, "deployments", "arrival"],
      ["approved-delivery", `${repo}/actions/runs/92`, "deployments", "close"],
    ]);
    expect(rows[1].actor.id).toBe(owner);
    expect(rows[4]).toMatchObject({
      target: "example/reviewers",
      source_at: at,
      revision: "abc123",
    });
    expect(rows[6]).toMatchObject({ target: "owner", revision: "def456" });
    expect(rows[9].actor.id).toBe("owner");
    expect(
      evidence.filter((r) => r.type === "snapshot" && r.phase === "start").map((r) => r.count)
    ).toEqual([0, 0, 0, 0]);
    expect(
      evidence.filter((r) => r.type === "read" && r.status === "idle").map((r) => r.source)
    ).toContain("dispatch");
    const occupied = `${f.output}.occupied`;
    const restart = `${f.output}.restart`;
    copyFileSync(f.output, occupied);
    if (unseenWaitingPull) {
      f.setPulls([
        {
          number: 78,
          head: { sha: "beef123" },
          requested_reviewers: [{ login: "owner" }],
          requested_teams: [],
        },
      ]);
    }
    const takeSnapshot = unseenWaitingPull ? f.runCLI : f.run;
    const [occupiedSnapshot, freshSnapshot, staleFinish] = await Promise.all([
      f.run("--snapshot", "--label", "restart", "--out", occupied),
      takeSnapshot("--snapshot", "--label", "restart", "--out", restart),
      f.run("--finish"),
    ]);
    expect(occupiedSnapshot).toMatchObject({
      code: 1,
      stderr: expect.stringContaining("standalone snapshots require a separate output"),
    });
    expect(freshSnapshot).toMatchObject({ code: 2, stderr: expect.stringContaining("questions") });
    expect(readFileSync(restart, "utf8")).not.toContain('"type":"window"');
    expect(staleFinish).toMatchObject({ code: 2 });
    f.dispatch(29, "issue.created", {});
    f.stream({ type: "horizon", seq: 8, through: new Date().toISOString() });
    expect(await f.runCLI("--finish")).toMatchObject({ code: unseenWaitingPull ? 2 : 0 });
    expect(f.read().filter((row) => row.type === "snapshot" && row.phase === "end")).toHaveLength(
      4
    );
    expect(
      f
        .read()
        .filter((row) => row.type === "coverage")
        .slice(-4)
        .map((row) => [row.status, row.count, row.controls, row.missing_from_history])
    ).toEqual([
      ["ok", 2, 1, []],
      ["ok", 2, 1, []],
      unseenWaitingPull ? ["unknown", 4, 2, [`${repo}#78`]] : ["ok", 4, 2, []],
      ["ok", 2, 1, []],
    ]);
    if (!unseenWaitingPull) {
      f.stream({ type: "invalid", seq: 9 });
      expect(await f.runCLI("--finish")).toMatchObject({ code: 1 });
      expect(
        f
          .read()
          .filter((row) => row.type === "coverage")
          .slice(-4)
          .map((row) => [row.source, row.status])
      ).toEqual([
        ["dispatch", "ok"],
        ["dispatch", "ok"],
        ["github", "unknown"],
        ["github", "unknown"],
      ]);
    }
  } catch (error) {
    if (!controller.signal.aborted || error !== controller.signal.reason) throw error;
  } finally {
    f.stop();
  }
});

test("Dispatch historical human turn with no named person is outside the owner's queue", async () => {
  const f = fixture();
  f.dispatch(8, "issue.created", {});
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const cut: string = f.read().find((row) => row.type === "window").observed_at;
  const afterCut = (microseconds: number) => `${cut.slice(0, -1)}00${microseconds}Z`;
  const actor = { kind: "user", id: owner };
  const ask = { id: "ask-a", kind: "question", state: "open", waiting_on: "human" };
  f.dispatch(12, "ask.opened", ask, actor, afterCut(1));
  f.setHistoricalAsk(ask.id, afterCut(1), ask);
  f.dispatch(14, "ask.asked_of", ask, actor, afterCut(2));
  f.setHistoricalAsk(ask.id, afterCut(2), { ...ask, waiting_on_person: owner });
  f.dispatch(16, "ask.asked_of", ask, actor, afterCut(3));
  f.setHistoricalAsk(ask.id, afterCut(3), ask);

  expect(await f.runCLI("--poll")).toMatchObject({ code: 0, stderr: "" });
  expect(
    f
      .read()
      .filter((row) => row.type === "event")
      .map((row) => [row.event_id, row.action])
  ).toEqual([
    ["14", "arrival"],
    ["16", "close"],
  ]);
});

test.each([
  ["a v1 wrapper", "did not match the event item and kind"],
  ["a mismatched cut", "did not confirm the historical cut"],
  ["a missing cut", "Dispatch historical response"],
  ["QUERY_KEY_UNKNOWN", "HTTP 400"],
  ["a malformed waiting person", "historical Dispatch waiting person"],
  ["an unavailable waiting person", "historical Dispatch waiting person"],
  ["unavailable approval documents", "historical Dispatch approval documents"],
  ["a missing turn", "no authoritative open state and waiting turn"],
])("Dispatch historical ask fails closed on %s", async (label, error) => {
  const f = fixture();
  f.dispatch(8, "issue.created", {});
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const cut: string = f.read().find((row) => row.type === "window").observed_at;
  const at = `${cut.slice(0, -1)}001Z`;
  const actor = { kind: "user", id: owner };
  const ask = {
    id: "ask-a",
    kind: label === "unavailable approval documents" ? "approval" : "question",
    state: "open",
    waiting_on: "human",
    waiting_on_person: owner,
  };
  f.dispatch(12, "ask.opened", { id: ask.id, kind: ask.kind }, actor, at);
  f.setHistoricalAsk(ask.id, "", ask);
  switch (label) {
    case "a v1 wrapper":
      f.setHistoricalAsk(ask.id, at, { ask });
      break;
    case "a mismatched cut":
      f.setHistoricalAsk(ask.id, at, Response.json(ask, { headers: { "Dispatch-As-Of": cut } }));
      break;
    case "a missing cut":
      f.setHistoricalAsk(ask.id, at, Response.json(ask));
      break;
    case "QUERY_KEY_UNKNOWN":
      f.setHistoricalAsk(ask.id, at, Response.json({ code: label }, { status: 400 }));
      break;
    case "a malformed waiting person":
      f.setHistoricalAsk(ask.id, at, { ...ask, waiting_on_person: null });
      break;
    case "an unavailable waiting person":
      f.setHistoricalAsk(
        ask.id,
        at,
        Response.json(
          { ...ask, waiting_on_person: undefined },
          { headers: { "Dispatch-As-Of": at, "Dispatch-As-Of-Absent": "/waiting_on_person" } }
        )
      );
      break;
    case "unavailable approval documents":
      f.setHistoricalAsk(
        ask.id,
        at,
        Response.json(
          { ...ask, approval: { version: 2 } },
          { headers: { "Dispatch-As-Of": at, "Dispatch-As-Of-Absent": "/approval/documents" } }
        )
      );
      break;
    case "a missing turn":
      f.setHistoricalAsk(ask.id, at, { ...ask, waiting_on: undefined });
      break;
  }
  expect(await f.run("--poll")).toMatchObject({ code: 1, stderr: expect.stringContaining(error) });
  expect(f.read().filter((row) => row.type === "event" && row.item === ask.id)).toEqual([]);
});

test("a full recording requires a source for the deployment population", async () => {
  const f = fixture();
  try {
    f.setDeploymentRepositories([]);
    expect(await f.runCLI("--poll")).toMatchObject({
      code: 1,
      stderr: expect.stringContaining("GitHub deployment repositories must not be empty"),
    });
  } finally {
    f.stop();
  }
});

test("a readable but empty history and a missing delivery source cannot pass window coverage", async () => {
  const f = fixture();
  try {
    f.removeHistory();
    expect(await f.run("--poll")).toMatchObject({ code: 0 });
    expect(await f.run("--finish")).toMatchObject({ code: 2 });
    expect(
      f
        .read()
        .filter((row) => row.type === "coverage")
        .map((row) => [row.kind, row.status, row.count])
    ).toEqual([
      ["approvals", "unknown", 0],
      ["questions", "unknown", 0],
      ["code_owner_reviews", "unknown", 0],
      ["deployments", "unknown", 0],
    ]);
    expect(f.read().filter((row) => row.type === "snapshot" && row.phase === "end")).toHaveLength(
      4
    );
  } finally {
    f.stop();
  }
});

test("identity mismatch and unreadable transport give distinct source failures", async () => {
  const f = fixture();
  try {
    f.changeOwner();
    expect(await f.run("--poll")).toMatchObject({
      code: 1,
      stderr: expect.stringContaining("owner mismatch"),
    });
    const g = fixture();
    try {
      g.rejectLog();
      expect(await g.run("--poll")).toMatchObject({
        code: 1,
        stderr: expect.stringContaining("HTTP 503"),
      });
      expect(
        g
          .read()
          .some((r) => r.type === "read" && r.status === "unreadable" && r.source === "dispatch")
      ).toBe(true);
    } finally {
      g.stop();
    }
  } finally {
    f.stop();
  }
});

test("Dispatch history records both versions of a reopened approval", async () => {
  const f = fixture();
  f.dispatch(8, "issue.created", {});
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const cut: string = f.read().find((row) => row.type === "window").observed_at;
  const afterCut = (microseconds: number) => `${cut.slice(0, -1)}00${microseconds}Z`;
  const item = "ask-b";
  const asker = { kind: "session", id: "asker" };
  const person = { kind: "user", id: owner };
  const version = (current: number, requested: number) => {
    const document = {
      artifact_id: "artifact-a",
      name: "spec.md",
      version: current,
      requested_version: requested,
    };
    return { ...document, documents: [document] };
  };
  const first = {
    id: item,
    kind: "approval",
    state: "open",
    created_at: afterCut(1),
    opened_event_id: 12,
    edited_at: null,
    approval: version(1, 1),
    answer: null,
  };
  f.dispatch(12, "ask.opened", first, asker, afterCut(1));
  f.setHistoricalAsk(item, afterCut(1), {
    ...first,
    waiting_on: "human",
    waiting_on_person: owner,
  });
  const answered = {
    ...first,
    state: "answered",
    answer: { user: owner, at: afterCut(2) },
  };
  f.dispatch(14, "ask.answered", answered, person, afterCut(2));
  f.dispatch(16, "ask.edited", { ...answered, edited_at: afterCut(3) }, asker, afterCut(3));
  f.setHistoricalAsk(item, afterCut(3), answered);

  const stale = { ...first, edited_at: afterCut(4), approval: version(2, 1) };
  f.dispatch(18, "ask.edited", stale, asker, afterCut(4));
  f.setHistoricalAsk(item, afterCut(4), {
    ...stale,
    waiting_on: "agent",
    waiting_on_person: owner,
  });
  const renewed = { ...stale, edited_at: afterCut(5), approval: version(2, 2) };
  f.dispatch(21, "ask.edited", renewed, asker, afterCut(5));
  f.setHistoricalAsk(item, afterCut(5), {
    ...renewed,
    waiting_on: "human",
    waiting_on_person: owner,
  });
  f.dispatch(
    23,
    "ask.answered",
    { ...renewed, state: "answered", answer: { user: owner, at: afterCut(6) } },
    person,
    afterCut(6)
  );

  expect(await f.runCLI("--poll")).toMatchObject({ code: 0 });
  expect(
    f
      .read()
      .filter((row) => row.type === "event")
      .map((row) => [row.event_id, row.item, row.source_type, row.action, row.revision])
  ).toEqual([
    ["12", "ask-b", "ask.opened", "arrival", "artifact-a:1"],
    ["14", "ask-b", "ask.answered", "close", "artifact-a:1"],
    ["21", "ask-b", "ask.edited", "arrival", "artifact-a:2"],
    ["23", "ask-b", "ask.answered", "close", "artifact-a:2"],
  ]);
});

test("Dispatch history supplies an arrival visible in the Inbox after the start cut", async () => {
  const f = fixture();
  const asker = { kind: "session", id: "asker" };
  const person = { kind: "user", id: owner };
  let start = "";
  const afterCut = (microseconds: number) => `${start.slice(0, -1)}00${microseconds}Z`;
  f.prepareAnchor((cut) => {
    start = cut;
    const lateAt = afterCut(1);
    const boundary = {
      id: "ask-a",
      kind: "question",
      state: "open",
      revision: 1,
      created_at: cut,
      opened_event_id: 12,
      waiting_on: "human",
      waiting_on_person: owner,
      last_reply: null,
    };
    const late = { ...boundary, id: "ask-b", created_at: lateAt, opened_event_id: 14 };
    f.dispatch(12, "ask.opened", boundary, asker, cut);
    f.dispatch(14, "ask.opened", late, asker, lateAt);
    f.setInbox((asOf) => (asOf === cut ? [boundary] : [boundary, late]));
  });

  expect(await f.runCLI("--poll")).toMatchObject({ code: 0 });
  f.dispatch(
    18,
    "ask.answered",
    { id: "ask-a", kind: "question", state: "answered" },
    person,
    afterCut(2)
  );
  f.dispatch(
    21,
    "ask.answered",
    { id: "ask-b", kind: "question", state: "answered" },
    person,
    afterCut(3)
  );
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const evidence = f.read();
  expect(
    evidence
      .filter((row) => row.type === "event")
      .map((row) => [row.event_id, row.item, row.action, row.revision, row.transport])
  ).toEqual([
    ["14", "ask-b", "arrival", "1", "/api/v2/events"],
    ["18", "ask-a", "close", "1", "/api/v2/events"],
    ["21", "ask-b", "close", "1", "/api/v2/events"],
  ]);
  expect(evidence.find((row) => row.type === "snapshot" && row.kind === "questions")).toMatchObject(
    {
      as_of: start,
      items: [expect.objectContaining({ item: "ask-a", event_id: "12" })],
    }
  );
});

test("Dispatch history records the revision that an edited question answers", async () => {
  const controller = new AbortController();
  onTestFinished(() => controller.abort());
  const f = fixture(controller.signal);
  f.dispatch(8, "issue.created", {});
  expect(await f.run("--poll")).toMatchObject({ code: 0 });
  const cut: string = f.read().find((row) => row.type === "window").observed_at;
  const afterCut = (microseconds: number) => `${cut.slice(0, -1)}00${microseconds}Z`;
  const item = "ask-a";
  const asker = { kind: "session", id: "asker" };
  const waiting = { waiting_on: "human", waiting_on_person: owner };
  const original = {
    id: item,
    kind: "question",
    state: "open",
    revision: 1,
    created_at: afterCut(1),
    opened_event_id: 12,
  };
  const edited = { ...original, revision: 2, edited_at: afterCut(2) };
  f.dispatch(12, "ask.opened", original, asker, afterCut(1));
  f.setHistoricalAsk(item, afterCut(1), { ...original, ...waiting });
  f.dispatch(14, "ask.edited", edited, asker, afterCut(2));
  f.setHistoricalAsk(item, afterCut(2), { ...edited, ...waiting });
  f.dispatch(
    16,
    "ask.answered",
    { ...edited, state: "answered", answer: { user: owner, at: afterCut(3) } },
    { kind: "user", id: owner },
    afterCut(3)
  );

  expect(await f.runCLI("--poll")).toMatchObject({ code: 0, stderr: "" });
  expect(
    f
      .read()
      .filter((row) => row.type === "event" && row.item === item)
      .map((row) => [row.event_id, row.source_type, row.action, row.revision])
  ).toEqual([
    ["12", "ask.opened", "arrival", "1"],
    ["14", "ask.edited", "arrival", "2"],
    ["16", "ask.answered", "close", "2"],
  ]);
});

test("Dispatch waiting snapshots page all asks and retain the reply to the same approval version", async () => {
  const f = fixture();
  const common = {
    state: "open",
    waiting_on: "human",
    waiting_on_person: owner,
    created_at: old,
    last_reply: null,
  };
  const questions = Array.from({ length: 200 }, (_, index) => ({
    ...common,
    id: `question-${index}`,
    kind: "question",
  }));
  const approval = {
    ...common,
    id: "approval-a",
    kind: "approval",
    approval: {
      documents: [
        { artifact_id: "spec", version: 9, requested_version: 3 },
        { artifact_id: "verification", version: 5, requested_version: 4 },
      ],
    },
  };
  f.setInbox(() => [...questions, approval]);
  const first = await f.waiting();
  expect(first.questions).toHaveLength(200);
  expect(first.approvals).toMatchObject([
    { item: "approval-a", revision: "spec:3,verification:4", last_reply_at: null },
  ]);
  f.setInbox(() => [...questions, { ...approval, last_reply: { created_at: old } }]);
  const reasked = await f.waiting(old);
  expect(reasked.approvals).toMatchObject([
    { item: "approval-a", revision: "spec:3,verification:4", last_reply_at: old },
  ]);
});

test("Dispatch list readers refuse an old array, incomplete population, or unproved cutoff", async () => {
  const last = "2020-01-02T00:00:00.000Z";
  const headers = new Headers({ "Dispatch-As-Of": old });
  const eventPage = { items: [], total: null, next: null };
  const askPage = { items: [], total: 0, count: 0, offset: 0, limit: 200, as_of: old };
  expect(
    await listWaitingAsks(async () => ({ body: askPage, headers }), { waitingOn: owner, asOf: old })
  ).toMatchObject({ items: [], total: 0 });
  await expect(
    listWaitingAsks(async () => ({ body: [], headers }), { waitingOn: owner, asOf: old })
  ).rejects.toThrow("did not contain an object");
  await expect(
    listWaitingAsks(async () => ({ body: { ...askPage, total: 1, count: 1 }, headers }), {
      waitingOn: owner,
      asOf: old,
    })
  ).rejects.toThrow("did not enumerate");
  await expect(
    listWaitingAsks(async () => ({ body: { ...askPage, as_of: last }, headers }), {
      waitingOn: owner,
      asOf: old,
    })
  ).rejects.toThrow("did not match the requested cut");
  await expect(
    listWaitingAsks(
      async () => ({
        body: askPage,
        headers: new Headers({
          "Dispatch-As-Of": old,
          "Dispatch-As-Of-Absent": "/items/*/waiting_on_person",
        }),
      }),
      { waitingOn: owner, asOf: old }
    )
  ).rejects.toThrow("omitted /items/*/waiting_on_person");
  await expect(
    readEventPage(async () => ({ body: eventPage, headers }), { limit: 1, asOf: last })
  ).rejects.toThrow("did not confirm the historical cut");
  await expect(
    readEventPage(async () => ({ body: [], headers }), { limit: 1, asOf: old })
  ).rejects.toThrow("did not contain an object");
  await expect(
    readEventPage(async () => ({ body: { ...eventPage, items: null }, headers }), {
      limit: 1,
      asOf: old,
    })
  ).rejects.toThrow("did not contain a list");
});

function pollDispatchPages(pages: Readonly<Record<number, object>>) {
  const requested: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      requested.push(`${url.pathname}${url.search}`);
      const page = pages[Number(url.searchParams.get("after"))];
      if (
        request.method !== "GET" ||
        request.headers.get("Authorization") !== "Bearer fixture" ||
        url.pathname !== "/api/v2/events" ||
        page === undefined
      ) {
        return new Response(null, { status: 400 });
      }
      return Response.json(page);
    },
  });
  onTestFinished(() => server.stop(true));
  const recorder = new DispatchRecorder({ url: server.url.origin, owner, token_env: tokenEnv });
  const poll = () =>
    recorder.poll(
      {
        dispatch: 50,
        dispatch_at: old,
        github: 0,
        github_stream: null,
        github_through: null,
        github_offset: 0,
      },
      new Map(),
      old,
      null
    );
  return { poll, requested };
}

const pollEventTime = "2027-01-01T00:00:00.123456Z";
function pollEvent(id: number) {
  return {
    id,
    issue_key: "TEST-7",
    artifact_id: null,
    project: "TEST",
    seq: id - 50,
    type: "issue.updated",
    notify: false,
    created_at: pollEventTime,
    payload: {},
    actor: { kind: "session", id: "fixture" },
  };
}

test("Dispatch polling refuses a continuation that narrows the whole log", async () => {
  const { poll, requested } = pollDispatchPages({
    50: { items: [], total: null, next: "/api/v2/events?after=55&issue=OTHER-1" },
    55: { items: [], total: null, next: null },
  });
  await expect(poll()).rejects.toThrow("continuation changed its scope or order");
  expect(requested).toEqual(["/api/v2/events?after=50&limit=1000"]);
});

test.each([
  ["skips a known event", [pollEvent(51)], 60],
  ["advances from an empty page", [], 60],
  ["moves behind the last observed event", [pollEvent(52)], 51],
] as const)("Dispatch polling refuses a continuation that %s", async (_label, items, after) => {
  const { poll, requested } = pollDispatchPages({
    50: { items, total: null, next: `/api/v2/events?after=${after}&limit=1000` },
    51: { items: [pollEvent(52)], total: null, next: null },
    60: { items: [], total: null, next: null },
  });
  const result = await poll().catch((error: unknown) => error);
  expect(requested).toEqual(["/api/v2/events?after=50&limit=1000"]);
  expect(result).toBeInstanceOf(SourceError);
});

test("Dispatch polling follows a continuation at the last observed event", async () => {
  const { poll, requested } = pollDispatchPages({
    50: {
      items: [pollEvent(51)],
      total: null,
      next: "/api/v2/events?after=51&limit=1000",
    },
    51: { items: [pollEvent(52)], total: null, next: null },
  });
  expect(await poll()).toEqual({
    events: [],
    reviews: [],
    count: 2,
    after: 52,
    through: pollEventTime,
  });
  expect(requested).toEqual([
    "/api/v2/events?after=50&limit=1000",
    "/api/v2/events?after=51&limit=1000",
  ]);
});

test("Dispatch polling stops at an explicit terminal continuation on a full page", async () => {
  const { poll, requested } = pollDispatchPages({
    50: {
      items: Array.from({ length: 1000 }, (_, index) => pollEvent(51 + index)),
      total: null,
      next: null,
    },
    1050: { items: [pollEvent(1051)], total: null, next: null },
  });
  expect(await poll()).toEqual({
    events: [],
    reviews: [],
    count: 1000,
    after: 1050,
    through: pollEventTime,
  });
  expect(requested).toEqual(["/api/v2/events?after=50&limit=1000"]);
});

test("Dispatch polling advances through a current offset page only when it is full", async () => {
  const { poll, requested } = pollDispatchPages({
    50: {
      items: Array.from({ length: 1000 }, (_, index) => pollEvent(51 + index)),
      total: null,
      limit: 1000,
      offset: 0,
    },
    1050: { items: [pollEvent(1051)], total: null, limit: 1000, offset: 0 },
  });
  expect(await poll()).toEqual({
    events: [],
    reviews: [],
    count: 1001,
    after: 1051,
    through: pollEventTime,
  });
  expect(requested).toEqual([
    "/api/v2/events?after=50&limit=1000",
    "/api/v2/events?after=1050&limit=1000",
  ]);
});

test("Dispatch event pages require an explicit continuation for historical and scoped reads", async () => {
  const body = { items: [pollEvent(51)], total: null, limit: 1, offset: 0 };
  await expect(
    readEventPage(async () => ({ body, headers: new Headers({ "Dispatch-As-Of": old }) }), {
      limit: 1,
      asOf: old,
    })
  ).rejects.toThrow("lacked the event log continuation envelope");
  await expect(
    readEventPage(async () => ({ body, headers: new Headers() }), {
      issue: "TEST-7",
      ids: [51],
      limit: 1,
    })
  ).rejects.toThrow("lacked the event log continuation envelope");
});
