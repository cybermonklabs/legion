import { afterAll, beforeAll, expect, onTestFinished, test } from "bun:test";
import { appendFileSync, copyFileSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { runRecordCommand } from "./record.ts";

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
  let timeline: object[] = [];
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
      switch (url.pathname) {
        case "/api/v1/whoami":
          return Response.json({ kind: "agent", owner: dispatchOwner });
        case "/api/v1/inbox":
          return params.get("assignee") === "me"
            ? Response.json([], { headers })
            : new Response(null, { status: 400 });
        case "/api/v1/events/log":
          if (failLog) return new Response(null, { status: 503 });
          return Response.json(
            events
              .filter((e) => e.id > Number(params.get("after")) && (!asOf || e.created_at <= asOf))
              .slice(0, Number(params.get("limit"))),
            { headers }
          );
        case "/api/v1/asks/ask-a":
        case "/api/v1/asks/ask-b":
        case "/api/v1/asks/other": {
          const ask = asOf && historical.get(`${url.pathname.split("/").at(-1)}:${asOf}`);
          return ask ? Response.json({ ask }, { headers }) : new Response(null, { status: 404 });
        }
        case "/user":
          return Response.json({ login: "owner" });
        case `/repos/${repo}/pulls`:
          return Response.json(pulls);
        case `/repos/${repo}/actions/runs`:
          return Response.json({ total_count: 0, workflow_runs: [] });
        case `/repos/${repo}/issues/7/timeline`:
          return Response.json(timeline);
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
    actor = { kind: "session", id: "asker" }
  ) {
    const created_at = new Date().toISOString();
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
    setTimeline: (rows: object[]) => {
      timeline = rows;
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
          route: "/api/v1/asks/{id}/answer",
          item,
          phase: "response",
          method: "POST",
          status: 200,
          credential: "owner-write",
          judge_session: sample.request,
          reply: { schema: "dispatch-answer", item, at: answerAt },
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
    f.setTimeline([
      {
        id: 501,
        event: "review_requested",
        created_at: at,
        actor: { login: "requester" },
        requested_team: { slug: "reviewers" },
      },
    ]);
    const pull_request = {
      number: 7,
      head: { sha: "abc123" },
      requested_reviewers: [],
      requested_teams: [],
      closed_at: at,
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
        pull_request,
        repository,
        sender,
        requested_team: { slug: "reviewers" },
      },
    });
    f.stream({
      type: "delivery",
      seq: 2,
      event_id: "close-delivery",
      event: "pull_request",
      delivered_at: at,
      payload: { action: "closed", pull_request, repository, sender: { login: "merger" } },
    });
    const deployment = { id: 92, run_attempt: 1, head_sha: "a94" };
    const environment = "fixture";
    f.stream({
      type: "delivery",
      seq: 3,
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
      seq: 4,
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
    f.stream({ type: "horizon", seq: 5, through: new Date().toISOString() });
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
      ["pending-delivery", `${repo}/actions/runs/92`, "deployments", "arrival"],
      ["approved-delivery", `${repo}/actions/runs/92`, "deployments", "close"],
    ]);
    expect(rows[1].actor.id).toBe(owner);
    expect(rows[4]).toMatchObject({
      target: "example/reviewers",
      source_at: at,
      revision: "abc123",
    });
    expect(rows[7].actor.id).toBe("owner");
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
    f.stream({ type: "horizon", seq: 6, through: new Date().toISOString() });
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
      unseenWaitingPull ? ["unknown", 2, 1, [`${repo}#78`]] : ["ok", 2, 1, []],
      ["ok", 2, 1, []],
    ]);
  } catch (error) {
    if (!controller.signal.aborted || error !== controller.signal.reason) throw error;
  } finally {
    f.stop();
  }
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
