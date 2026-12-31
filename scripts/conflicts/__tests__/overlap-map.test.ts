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
    join(dir, "gh"),
    `#!/bin/sh
[ "$1 $2" = 'api graphql' ] || exit 2
[ -z "$OVERLAP_TEST_NO_GH" ] || { echo 'gh was called' >&2; exit 9; }
after=first
for arg in "$@"; do
  case "$arg" in after=*) after=\${arg#after=} ;; esac
done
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
});

afterAll(async () => {
  await rm(dir, { recursive: true, force: true });
});

async function overlapMap(helper: string, env: Record<string, string>, tag: string) {
  await writeFile(join(dir, "gh-app-token"), `#!/bin/sh\n${helper}\n`, { mode: 0o755 });
  const out = join(dir, tag);
  const proc = Bun.spawn(
    [
      process.execPath,
      "--preload",
      join(dir, "fetch-stub.ts"),
      script,
      "--window",
      join(dir, "window.json"),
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
