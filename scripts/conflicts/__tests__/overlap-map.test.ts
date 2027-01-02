import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const ALPHA = "01a00000-0000-7000-8000-00000000000a";
const BETA = "01a00000-0000-7000-8000-00000000000b";
const TOKEN = "ghs_fixture.token_part";
const script = new URL("../overlap-map.ts", import.meta.url).pathname;

const node = (number: number, session: string | null) => ({
  number,
  url: `https://github.com/fixture/repo/pull/${number}`,
  title: `pull request ${number}`,
  headRefOid: `h${number}`,
  isDraft: false,
  isInMergeQueue: false,
  reviewDecision: "APPROVED",
  mergeStateStatus: "CLEAN",
  commits: {
    nodes: [{ commit: { message: session ? `change\n\nOmp-Session: ${session}\n` : "change" } }],
  },
});
const pages: Record<string, unknown> = {
  first: {
    data: {
      repository: {
        pullRequests: {
          pageInfo: { hasNextPage: true, endCursor: "c1" },
          nodes: [node(1, ALPHA), node(3, null)],
        },
      },
    },
  },
  c1: {
    data: {
      repository: {
        pullRequests: { pageInfo: { hasNextPage: false, endCursor: null }, nodes: [node(2, BETA)] },
      },
    },
  },
};
const windowPr = (
  number: number,
  holders: { number: number; head: string; files: string[] }[]
) => ({
  number,
  head: `h${number}`,
  draft: false,
  in_queue: false,
  rank: { known: true, issue: `ISSUE-${number}`, priority: "all", board_rank: number },
  conflicts_with_main: false,
  main_files: [],
  holders,
  unknown: null,
});

interface Reply {
  status: number;
  headers?: Record<string, string>;
  body: string;
}
const SECONDARY =
  '{"documentation_url":"https://docs.github.com/graphql/overview/rate-limits-and-node-limits-for-the-graphql-api#secondary-rate-limits",' +
  '"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}';
const secondary = (retryAfter: string): Reply => ({
  status: 403,
  headers: { "retry-after": retryAfter },
  body: SECONDARY,
});
// The fake GitHub: each test queues the replies it plants; a request past them reads the fixture's pages. Each request
// is logged with its time, repository and the requests in flight with it.
let planted: Reply[] = [];
let requests: { at: number; repo: string; after: string | null; inFlight: number }[] = [];
let inFlight = 0;
const github = Bun.serve({
  port: 0,
  async fetch(req) {
    inFlight++;
    try {
      const { variables } = await req.json();
      requests.push({
        at: Date.now(),
        repo: `${variables.owner}/${variables.name}`,
        after: variables.after ?? null,
        inFlight,
      });
      // A real hold: the map runs in a child process over real HTTP, where fake timers do not reach, and requests it
      // would send together must overlap here for inFlight to count them.
      await Bun.sleep(50);
      const reply = planted.shift();
      if (reply) return new Response(reply.body, { status: reply.status, headers: reply.headers });
      if (req.headers.get("authorization") !== `bearer ${TOKEN}`) {
        return new Response('{"message":"Bad credentials"}', { status: 401 });
      }
      return new Response(JSON.stringify(pages[variables.after ?? "first"]));
    } finally {
      inFlight--;
    }
  },
});

let dir = "";

beforeAll(async () => {
  dir = await mkdtemp(join(tmpdir(), "conflicts-overlap-map-"));
  for (const [cursor, page] of Object.entries(pages)) {
    await writeFile(join(dir, `page-${cursor}.json`), JSON.stringify(page));
  }
  await writeFile(
    join(dir, "window.json"),
    JSON.stringify({
      generated_at: new Date().toISOString(),
      worker: { command: "fixture", legion_commit: "0123456789abcdef", method_version: "1" },
      repos: {
        "fixture/repo": {
          main: "m",
          status: "ok",
          prs: [windowPr(1, []), windowPr(2, [{ number: 1, head: "h1", files: ["a.ts"] }])],
        },
      },
    })
  );
  await writeFile(
    join(dir, "sessions.json"),
    JSON.stringify([
      { session_id: ALPHA, title: "ALPHA: one", host: "box" },
      { session_id: BETA, title: "BETA: two", host: "box" },
    ])
  );
  await writeFile(
    join(dir, "window-two.json"),
    JSON.stringify({
      generated_at: new Date().toISOString(),
      worker: { command: "fixture", legion_commit: "0123456789abcdef", method_version: "1" },
      repos: {
        "fixture/repo": { main: "m", status: "ok", prs: [windowPr(1, [])] },
        "fixture/other": { main: "m", status: "ok", prs: [windowPr(2, [])] },
      },
    })
  );
  // gh api --include prints the status line and the headers before the body, also for an error (exit 1). With
  // OVERLAP_TEST_GH_LIMIT set, the first call is refused with GitHub's secondary rate limit and makes that file.
  await writeFile(
    join(dir, "gh"),
    `#!/bin/sh
[ "$1 $2 $3" = 'api --include graphql' ] || exit 2
[ -z "$OVERLAP_TEST_NO_GH" ] || { echo 'gh was called' >&2; exit 9; }
if [ -n "$OVERLAP_TEST_GH_LIMIT" ] && [ ! -e "$OVERLAP_TEST_GH_LIMIT" ]; then
  : > "$OVERLAP_TEST_GH_LIMIT"
  printf 'HTTP/2.0 403 Forbidden\\r\\nRetry-After: 1\\r\\n\\r\\n%s' '${SECONDARY}'
  echo 'gh: You have exceeded a secondary rate limit. (HTTP 403)' >&2
  exit 1
fi
after=first
for arg in "$@"; do
  case "$arg" in after=*) after=\${arg#after=} ;; esac
done
printf 'HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n'
exec cat "${dir}/page-$after.json"
`,
    { mode: 0o755 }
  );
  await writeFile(
    join(dir, "fetch-stub.ts"),
    `const pages = ${JSON.stringify(pages)};
globalThis.fetch = (async (url: string, init: RequestInit) => {
  const mode = process.env.OVERLAP_TEST_FETCH;
  if (mode === "forbidden") throw new Error("fetch was called");
  const headers = init.headers as Record<string, string>;
  if (url !== "https://api.github.com/graphql" || init.method !== "POST") return new Response("bad request", { status: 400 });
  if (headers.authorization !== "bearer ${TOKEN}" || mode === "401") return new Response('{"message":"Bad credentials"}', { status: 401 });
  if (mode === "errors") return new Response('{"errors":[{"message":"planted failure"}]}');
  const { variables } = JSON.parse(String(init.body));
  if (variables.owner !== "fixture" || variables.name !== "repo") return new Response("wrong repository", { status: 400 });
  return new Response(JSON.stringify(pages[variables.after ?? "first"]));
}) as typeof fetch;
`
  );
  await writeFile(
    join(dir, "to-fake-github.ts"),
    `const realFetch = globalThis.fetch;
globalThis.fetch = ((url: string, init: RequestInit) =>
  realFetch(String(url).replace("https://api.github.com", ${JSON.stringify(github.url.origin)}), init)) as typeof fetch;
`
  );
});

afterAll(async () => {
  github.stop(true);
  await rm(dir, { recursive: true, force: true });
});

async function overlapMap(
  helper: string,
  env: Record<string, string>,
  tag: string,
  { preload = "fetch-stub.ts", window = "window.json" } = {}
) {
  await writeFile(join(dir, "gh-app-token"), `#!/bin/sh\n${helper}\n`, { mode: 0o755 });
  const out = join(dir, tag);
  const proc = Bun.spawn(
    [
      process.execPath,
      "--preload",
      join(dir, preload),
      script,
      "--window",
      join(dir, window),
      "--sessions",
      join(dir, "sessions.json"),
      "--machine",
      "box",
      "--sent",
      join(dir, "no-sent.jsonl"),
      "--out-md",
      `${out}.md`,
      "--out-json",
      `${out}.json`,
    ],
    {
      env: { ...process.env, PATH: `${dir}:${process.env.PATH ?? ""}`, ...env },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [code, stderr] = await Promise.all([proc.exited, new Response(proc.stderr).text()]);
  return { code, stderr, out };
}

async function record(out: string) {
  const json = JSON.parse(await readFile(`${out}.json`, "utf8"));
  const md = (await readFile(`${out}.md`, "utf8")).split("\n").slice(1).join("\n");
  json.read_at = "";
  return { json, md };
}

test("reads every page over HTTPS with the App token, and gh gives the same map", async () => {
  const https = await overlapMap(`echo ${TOKEN}`, { OVERLAP_TEST_NO_GH: "1" }, "https");
  expect(https.code).toBe(0);
  expect(https.stderr.trim().split("\n")).toHaveLength(1);
  const { json, md } = await record(https.out);
  expect(json.owners).toEqual({ "fixture/repo#1": ALPHA, "fixture/repo#2": BETA });
  expect(json.unowned).toEqual({ "fixture/repo": 1 });
  expect(json.pairs.map((p: { first: number; held: number }) => [p.first, p.held])).toEqual([
    [1, 2],
  ]);
  expect(json.messages.map((m: { session: string }) => m.session).sort()).toEqual([ALPHA, BETA]);

  const viaGh = await overlapMap("exit 1", { OVERLAP_TEST_FETCH: "forbidden" }, "gh");
  expect(viaGh.code).toBe(0);
  expect(await record(viaGh.out)).toEqual({ json, md });
});

test.each([
  {
    name: "a failing gh-app-token",
    helper: "echo 'broker down' >&2; exit 1",
    notice: "gh-app-token for fixture failed (1): broker down; reading it through gh",
  },
  {
    name: "a token that is not an App installation token",
    helper: "echo ghp_personaltoken",
    notice: "gh-app-token gave no App installation token for fixture: reading it through gh",
  },
])("reads through gh after $name", async ({ helper, notice }) => {
  const run = await overlapMap(helper, { OVERLAP_TEST_FETCH: "forbidden" }, "fallback");
  expect(run.code).toBe(0);
  expect(run.stderr).toContain(notice);
  expect(run.stderr).not.toContain("ghp_personaltoken");
});

test.each([
  {
    name: "a GraphQL error",
    mode: "errors",
    message: "GitHub GraphQL for fixture/repo: planted failure",
  },
  {
    name: "a refused token",
    mode: "401",
    message: 'GitHub GraphQL for fixture/repo failed: HTTP 401: {"message":"Bad credentials"}',
  },
])("fails on $name without printing the token", async ({ mode, message }) => {
  const run = await overlapMap(
    `echo ${TOKEN}`,
    { OVERLAP_TEST_FETCH: mode, OVERLAP_TEST_NO_GH: "1" },
    "failure"
  );
  expect(run.code).toBe(1);
  expect(run.stderr).toContain(message);
  expect(run.stderr).not.toContain(TOKEN);
});

// Each run below reads the fake GitHub over real HTTP, as the map reads api.github.com.
async function againstGitHub(replies: Reply[], window = "window.json") {
  planted = replies;
  requests = [];
  const started = Date.now();
  const run = await overlapMap(`echo ${TOKEN}`, { OVERLAP_TEST_NO_GH: "1" }, "github", {
    preload: "to-fake-github.ts",
    window,
  });
  return { ...run, seconds: (Date.now() - started) / 1000 };
}

test("waits out GitHub's secondary rate limit for its Retry-After, then reads every page", async () => {
  const run = await againstGitHub([secondary("1")]);
  expect(run.stderr).toContain(
    "GitHub GraphQL for fixture/repo: HTTP 403, a secondary rate limit; waiting 1 s (Retry-After) before trying again"
  );
  expect(run.code).toBe(0);
  expect(requests.map((r) => r.after)).toEqual([null, null, "c1"]);
  expect(requests[1].at - requests[0].at).toBeGreaterThanOrEqual(1000);
  expect((await record(run.out)).json.owners).toEqual({
    "fixture/repo#1": ALPHA,
    "fixture/repo#2": BETA,
  });
});

test("waits out the primary rate limit until x-ratelimit-reset", async () => {
  const reset = Math.ceil(Date.now() / 1000) + 2;
  const run = await againstGitHub([
    {
      status: 200,
      headers: { "x-ratelimit-remaining": "0", "x-ratelimit-reset": String(reset) },
      body: '{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 1."}]}',
    },
  ]);
  expect(run.stderr).toContain("GitHub GraphQL for fixture/repo: HTTP 200, the primary rate limit; waiting");
  expect(run.code).toBe(0);
  expect(requests[1].at).toBeGreaterThanOrEqual(reset * 1000);
});

test.each([
  { name: "a refused token (401)", reply: { status: 401, body: '{"message":"Bad credentials"}' } },
  {
    name: "a 403 that is not a rate limit",
    reply: { status: 403, body: '{"message":"Resource not accessible by integration"}' },
  },
])("fails at once on $name", async ({ reply }) => {
  const run = await againstGitHub([reply]);
  expect(run.code).toBe(1);
  expect(run.stderr).toContain(`GitHub GraphQL for fixture/repo failed: HTTP ${reply.status}: ${reply.body}`);
  expect(requests).toHaveLength(1);
  expect(run.stderr).not.toContain("waiting");
});

test("fails, naming its wait, on a rate limit that lasts past the map's bound for waits", async () => {
  const run = await againstGitHub([secondary("1"), secondary("3600")]);
  expect(run.code).toBe(1);
  expect(requests).toHaveLength(2);
  expect(run.stderr).toContain("GitHub GraphQL for fixture/repo failed: HTTP 403");
  expect(run.stderr).toContain("after waiting 1 s for GitHub's rate limits");
  expect(run.stderr).toContain("3600 s (Retry-After)");
  expect(run.seconds).toBeLessThan(30);
});

test("reads one owner's pages one at a time, with a pause between them", async () => {
  const run = await againstGitHub([], "window-two.json");
  expect(run.code).toBe(0);
  expect(requests.map((r) => `${r.repo} ${r.after}`)).toEqual([
    "fixture/repo null",
    "fixture/repo c1",
    "fixture/other null",
    "fixture/other c1",
  ]);
  expect(Math.max(...requests.map((r) => r.inFlight))).toBe(1);
  for (const [i, r] of requests.slice(1).entries()) {
    expect(r.at - requests[i].at).toBeGreaterThanOrEqual(1000);
  }
});

test("through gh, waits out a secondary rate limit for its Retry-After", async () => {
  const marker = join(dir, "gh-limited-once");
  await rm(marker, { force: true });
  const run = await overlapMap("exit 1", { OVERLAP_TEST_FETCH: "forbidden", OVERLAP_TEST_GH_LIMIT: marker }, "gh-limit");
  expect(run.stderr).toContain(
    "gh api graphql for fixture/repo: HTTP 403, a secondary rate limit; waiting 1 s (Retry-After) before trying again"
  );
  expect(run.code).toBe(0);
});
