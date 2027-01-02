import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("github-relay");
const executableDirectories = temporaryDirectories("github-relay-gh", { root: bunModuleRoot() });

async function startRelay(label: string, server: { url: URL }, repo: string, events?: object[]) {
  const dir = scratch(label);
  const bin = executableDirectories(label);
  const log = join(dir, "deliveries.jsonl");
  const gh = join(bin, "gh");
  const key = join(dir, "webhook-secret");
  await writeFile(key, "local fixture key\n", { mode: 0o600 });
  await writeFile(
    gh,
    `#!${process.execPath}
const i = process.argv.indexOf("-H");
const headers = i < 0 ? {} : Object.fromEntries([process.argv[i + 1].split(": ", 2)]);
const result = await fetch(new URL(process.argv.at(-1), process.env.RELAY_FIXTURE_URL), { headers });
const etag = result.headers.get("etag");
process.stdout.write(
  "HTTP/2.0 " + result.status + " " + result.statusText + "\\r\\nx-ratelimit-remaining: 10000\\r\\n" +
  (etag ? "Etag: " + etag + "\\r\\n" : "") + "\\r\\n" + await result.text()
);
if (!result.ok) process.exitCode = 1;
`,
    { mode: 0o700 }
  );
  const relay = Bun.spawn(
    [
      process.execPath,
      join(import.meta.dir, "github-relay.ts"),
      "--repo",
      repo,
      "--prefix",
      "legion/RELAY-",
      "--listener",
      server.url.origin,
      "--secret-file",
      key,
      "--log",
      log,
      ...(events ? ["--envoy-events-stdin"] : ["--interval", "0.05"]),
    ],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        RELAY_FIXTURE_URL: server.url.href,
      },
      stdio: [events ? "pipe" : "ignore", "ignore", "pipe"],
    }
  );
  if (events) {
    relay.stdin?.write(`${events.map((event) => JSON.stringify(event)).join("\n")}\n`);
    relay.stdin?.end();
  }
  return { relay, log };
}

test("the relay delivers a new failure after all earlier checks at the same head completed", async () => {
  const repo = "example/fixture";
  const pull = {
    number: 7,
    state: "open",
    head: { ref: "legion/RELAY-1", sha: "a".repeat(40), repo: { full_name: repo } },
    user: { login: "fixture-operator" },
  };
  const prior = { id: 1, name: "fixture-ci", status: "completed", conclusion: "success" };
  const late = { ...prior, id: 2, conclusion: "failure" };
  const priorTag = 'W/"checks-1"';
  const lateTag = 'W/"checks-2"';
  const checkReads: { ifNoneMatch: string | null; status: number }[] = [];
  const received: {
    action: string;
    check_run: typeof prior;
    repository: { full_name: string };
    sender: { login: string };
  }[] = [];
  const polled = Promise.withResolvers<void>();
  let passes = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/webhook/github") {
        if (request.headers.get("X-GitHub-Event") === "check_run") {
          const delivery = (await request.json()) as (typeof received)[number];
          received.push(delivery);
        }
        return new Response(null, { status: 200 });
      }
      if (pathname === `/repos/${repo}`) return Response.json({ full_name: repo });
      if (pathname === `/repos/${repo}/pulls`) {
        if (++passes < 5) return Response.json([pull]);
        polled.resolve();
        return Response.json([]);
      }
      if (pathname === `/repos/${repo}/pulls/${pull.number}`) return Response.json(pull);
      if (pathname === `/repos/${repo}/commits/${pull.head.sha}/check-runs`) {
        const hasLateCheck = checkReads.length >= 2;
        const etag = hasLateCheck ? lateTag : priorTag;
        const ifNoneMatch = request.headers.get("If-None-Match");
        const status = ifNoneMatch === etag ? 304 : 200;
        checkReads.push({ ifNoneMatch, status });
        if (status === 304) return new Response(null, { status, headers: { etag: etag.slice(2) } });
        return Response.json(
          { check_runs: hasLateCheck ? [prior, late] : [prior] },
          { headers: { etag } }
        );
      }
      if (pathname === `/repos/${repo}/commits/${pull.head.sha}/check-suites`)
        return Response.json({ check_suites: [] });
      if (pathname === `/repos/${repo}/actions/runs`) return Response.json({ workflow_runs: [] });
      return new Response("unexpected GitHub read", { status: 404 });
    },
  });
  const { relay, log } = await startRelay("late-failure", server, repo);
  try {
    await Promise.race([polled.promise, relay.exited]);
    expect(received[0]).toEqual({
      action: "completed",
      check_run: prior,
      repository: { full_name: repo },
      sender: { login: "" },
    });
    expect(
      received.map(({ action, check_run }) => [action, check_run.id, check_run.conclusion])
    ).toEqual([
      ["completed", prior.id, "success"],
      ["completed", late.id, "failure"],
    ]);
    expect(checkReads).toEqual([
      { ifNoneMatch: null, status: 200 },
      { ifNoneMatch: priorTag, status: 304 },
      { ifNoneMatch: priorTag, status: 200 },
      { ifNoneMatch: lateTag, status: 304 },
    ]);
    expect(await Bun.file(log).text()).not.toContain('"error":');
  } finally {
    relay.kill("SIGTERM");
    await relay.exited;
    server.stop(true);
  }
}, 12_000);

test("the relay delivers the original suite and workflow completion after unchanged check runs", async () => {
  const repository = { full_name: "example/fixture", id: 1234 };
  const repo = repository.full_name;
  const head = { ref: "legion/RELAY-1", sha: "a".repeat(40), repo: repository };
  const pull = { number: 7, state: "open", head, user: { login: "fixture-operator" } };
  const suite = {
    id: 139736878079,
    head_sha: head.sha,
    head_branch: head.ref,
    status: "completed",
    conclusion: "success",
    pull_requests: [],
    app: { id: 15368, slug: "github-actions" },
  };
  const workflow = {
    id: 51705796747,
    run_attempt: 2,
    workflow_id: 341091152,
    check_suite_id: 139736878079,
    head_sha: head.sha,
    head_branch: head.ref,
    path: ".github/workflows/ci.yml",
    event: "pull_request",
    status: "completed",
    conclusion: "success",
    pull_requests: [],
    run_started_at: "2026-12-25T01:59:38Z",
  };
  const check = {
    id: 99400321,
    name: "gate",
    head_sha: head.sha,
    status: "completed",
    conclusion: "success",
    check_suite: { id: 139736878079 },
    output: { title: "Required gate", summary: "GitHub's raw check output" },
  };
  const received: { event: string; body: Record<string, unknown> }[] = [];
  const polled = Promise.withResolvers<void>();
  let passes = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const path = `/repos/${repo}`;
      if (url.pathname === "/webhook/github") {
        const event = request.headers.get("X-GitHub-Event") ?? "";
        const body = (await request.json()) as Record<string, unknown>;
        received.push({ event, body });
        return new Response(null, { status: 200 });
      }
      if (url.pathname === path) return Response.json(repository);
      if (url.pathname === `${path}/pulls`) {
        if (++passes < 4) return Response.json([pull]);
        polled.resolve();
        return Response.json([]);
      }
      if (url.pathname === `${path}/pulls/7`) return Response.json(pull);
      if (url.pathname === `${path}/commits/${head.sha}/check-runs`) {
        const etag = '"runs"';
        if (request.headers.get("If-None-Match") === etag)
          return new Response(null, { status: 304 });
        return Response.json({ check_runs: [check] }, { headers: { etag } });
      }
      if (url.pathname === `${path}/commits/${head.sha}/check-suites`)
        return Response.json({
          check_suites: passes === 1 ? [] : [suite, { ...suite, id: 8, head_sha: "b".repeat(40) }],
        });
      if (url.pathname === `${path}/actions/runs` && url.searchParams.get("head_sha") === head.sha)
        return Response.json({
          workflow_runs:
            passes === 1 ? [] : [workflow, { ...workflow, id: 9, head_sha: "b".repeat(40) }],
        });
      return new Response("unexpected GitHub read", { status: 404 });
    },
  });
  const { relay, log } = await startRelay("suite-and-workflow", server, repo);
  try {
    await Promise.race([polled.promise, relay.exited]);
    for (const [event, object] of [
      ["check_suite", suite],
      ["workflow_run", workflow],
      ["check_run", check],
    ] as const) {
      expect(received.filter((item) => item.event === event).map((item) => item.body)).toEqual([
        expect.objectContaining({ action: "completed", repository, [event]: object }),
      ]);
    }
    expect(await Bun.file(log).text()).not.toContain('"error":');
  } finally {
    relay.kill("SIGTERM");
    await relay.exited;
    server.stop(true);
  }
});

test("Envoy events drive fixture reads and preserve the CI webhook inputs", async () => {
  const repo = "example/fixture";
  const repository = { id: 21, full_name: repo };
  const head = "a".repeat(40);
  const branch = "legion/RELAY-1.work";
  const pull = {
    id: 81,
    number: 7,
    state: "open",
    head: { ref: branch, sha: head, repo: repository },
    base: { repo: repository },
    user: { login: "fixture" },
  };
  const seen = { id: 51, name: "gate", status: "completed", conclusion: "success", head_sha: head };
  const read: string[] = [];
  const received: { event: string; body: Record<string, unknown> }[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname } = new URL(request.url);
      if (pathname === "/webhook/github") {
        received.push({
          event: request.headers.get("X-GitHub-Event") ?? "",
          body: (await request.json()) as Record<string, unknown>,
        });
        return new Response(null, { status: 200 });
      }
      read.push(pathname);
      if (pathname === `/repos/${repo}`) return Response.json(repository);
      if (pathname === `/repos/${repo}/pulls/7`) return Response.json(pull);
      if (pathname === `/repos/${repo}/commits/${head}/check-runs`)
        return Response.json({ total_count: 1, check_runs: [seen] });
      return new Response("unexpected GitHub read", { status: 404 });
    },
  });
  const envelope = (id: string, topic: string, payload: object) => ({
    event_id: id,
    topic,
    source_event_id: id,
    payload: JSON.stringify(payload),
  });
  const prTopic = "notifications.github.example.fixture.pr.7";
  const copyTopic = "envoy.ci.copies.example.fixture";
  const opened = envelope("opened", prTopic, {
    kind: "pr",
    action: "opened",
    repo,
    number: "7",
    head_sha: head,
    head_ref: branch,
    head_repo: repo,
    pull_request_id: "81",
    pull_repository_id: "21",
  });
  const settlement = envelope("checks", `${prTopic}.checks`, { sha: head });
  const suite = { id: 100, head_sha: head, status: "completed", conclusion: "success" };
  const workflow = {
    id: 101,
    head_sha: head,
    status: "completed",
    conclusion: "success",
    run_attempt: 1,
    check_suite_id: suite.id,
    path: ".github/workflows/ci.yml",
    event: "pull_request",
  };
  const { relay, log } = await startRelay("envoy-event", server, repo, [
    envelope("unrelated", "notifications.github.example.fixture.pr.8", {
      kind: "pr",
      action: "opened",
      repo,
      number: "8",
      head_sha: head,
      head_ref: "legion/FOREIGN-1",
      head_repo: repo,
    }),
    envelope("early-workflow", `${copyTopic}.workflow_run.completed`, {
      action: "completed",
      repository,
      workflow_run: workflow,
    }),
    opened,
    opened,
    envelope("suite", `${copyTopic}.check_suite.completed`, {
      action: "completed",
      repository,
      check_suite: suite,
    }),
    envelope("foreign-head", `${prTopic}.checks`, { sha: "b".repeat(40) }),
    settlement,
    settlement,
  ]);
  try {
    const status = await relay.exited;
    expect(await new Response(relay.stderr).text()).toBe("");
    expect(status).toBe(0);
    expect(read).toEqual([`/repos/${repo}/pulls/7`, `/repos/${repo}/commits/${head}/check-runs`]);
    expect(received).toEqual([
      {
        event: "pull_request",
        body: { action: "opened", number: 7, pull_request: pull, repository, sender: pull.user },
      },
      { event: "workflow_run", body: { action: "completed", repository, workflow_run: workflow } },
      { event: "check_suite", body: { action: "completed", repository, check_suite: suite } },
      {
        event: "check_run",
        body: { action: "completed", repository, check_run: seen, sender: { login: "" } },
      },
    ]);
    expect(await Bun.file(log).text()).not.toContain('"error":');
  } finally {
    if (relay.exitCode === null) relay.kill("SIGTERM");
    await relay.exited;
    server.stop(true);
  }
});
