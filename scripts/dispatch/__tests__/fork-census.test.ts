import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const script = join(import.meta.dir, "..", "fork-census.ts");
const repo = "example/widgets";
const issue = "TEST-42";

interface PullRequest {
  number: number;
  isCrossRepository: boolean;
  reviewDecision?: string | null;
}

interface CensusRun {
  cli: { exitCode: number; stderr: string };
  dates: string[];
  githubArgs: string;
  githubAgent: string;
  dispatchArgs: string;
  body: string;
}

function page(totalCount: number, nodes: PullRequest[], hasNextPage = false) {
  const last = nodes.at(-1);
  return {
    data: {
      repository: {
        nameWithOwner: repo,
        pullRequests: {
          totalCount,
          nodes,
          pageInfo: { hasNextPage, endCursor: last ? `cursor-${last.number}` : null },
        },
      },
    },
  };
}

function runCensus(
  response: unknown,
  {
    githubStatus = 0,
    dispatchStatus = 0,
    retryResponse,
  }: { githubStatus?: number; dispatchStatus?: number; retryResponse?: unknown } = {}
): CensusRun {
  const cwd = mkdtempSync(join(tmpdir(), "fork-census-"));
  try {
    writeFileSync(join(cwd, "github-response"), JSON.stringify(response));
    if (retryResponse !== undefined) {
      writeFileSync(join(cwd, "github-retry"), JSON.stringify(retryResponse));
    }
    writeFileSync(
      join(cwd, "gh"),
      `#!/bin/sh
printf '%s\n' "$GH_REPO" "$@" >> github-args
printf '%s' "$AGENT_SHIM_AGENT" > github-agent
if [ -e github-read ] && [ -e github-retry ]; then
  /bin/cat github-retry
else
  /bin/cat github-response
fi
: > github-read
exit ${githubStatus}
`,
      { mode: 0o700 }
    );
    writeFileSync(
      join(cwd, "dispatch"),
      `#!/bin/sh
printf '%s\n' "$@" >> dispatch-args
/bin/cat >> dispatch-body
exit ${dispatchStatus}
`,
      { mode: 0o700 }
    );
    const before = new Date().toISOString().slice(0, 10);
    const result = Bun.spawnSync([process.execPath, script, repo, issue], {
      cwd,
      env: { PATH: cwd, AGENT_SHIM_AGENT: "1" },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const after = new Date().toISOString().slice(0, 10);
    const read = (name: string) => {
      const path = join(cwd, name);
      return existsSync(path) ? readFileSync(path, "utf8") : "";
    };
    return {
      cli: { exitCode: result.exitCode, stderr: result.stderr.toString() },
      dates: [before, after],
      githubArgs: read("github-args"),
      githubAgent: read("github-agent"),
      dispatchArgs: read("dispatch-args"),
      body: read("dispatch-body"),
    };
  } finally {
    rmSync(cwd, { recursive: true });
  }
}

const approved = { isCrossRepository: true, reviewDecision: "APPROVED" };

function expectOnePost(result: CensusRun) {
  expect(result.cli).toMatchObject({ exitCode: 0 });
  expect(result.dispatchArgs.trimEnd().split("\n")).toEqual([
    "comment",
    "--issue",
    issue,
    "--body-file",
    "-",
  ]);
}

function expectNoPost(result: CensusRun) {
  expect(result.githubArgs.split("\n")[0]).toBe(repo);
  expect(result.cli.exitCode).not.toBe(0);
  expect(result.dispatchArgs).toBe("");
}

test("posts only approved fork pull requests across pages in numeric order", () => {
  const result = runCensus([
    page(
      6,
      [
        { number: 103, ...approved },
        { number: 17, isCrossRepository: false, reviewDecision: "APPROVED" },
        { number: 19, isCrossRepository: true, reviewDecision: "REVIEW_REQUIRED" },
      ],
      true
    ),
    page(6, [
      { number: 20, ...approved },
      { number: 33, isCrossRepository: true, reviewDecision: null },
      { number: 52, isCrossRepository: true, reviewDecision: "CHANGES_REQUESTED" },
    ]),
  ]);

  expectOnePost(result);
  const githubArgs = result.githubArgs.split("\n");
  expect(githubArgs[0]).toBe(repo);
  expect(githubArgs).toContain("--paginate");
  expect(githubArgs).toContain("--slurp");
  expect(githubArgs).toContain("owner=example");
  expect(githubArgs).toContain("name=widgets");
  expect(result.githubArgs).toMatch(/states:\s*OPEN\b/);
  const heading = result.body.split("\n")[0] ?? "";
  expect(result.dates).toContain(heading.match(/\d{4}-\d{2}-\d{2}/)?.[0] ?? "");
  expect(heading).toMatch(/\bUTC\b/);
  expect(heading).toMatch(/\b2\b/);
  expect(result.body.match(/\[#\d+\]\([^)]+\)/g)).toEqual([
    "[#20](https://github.com/example/widgets/pull/20)",
    "[#103](https://github.com/example/widgets/pull/103)",
  ]);
});

test("posts a count of zero for a complete empty repository", () => {
  const result = runCensus([page(0, [])]);

  expectOnePost(result);
  expect(result.body).toMatch(/\b0\b/);
  expect(result.body).not.toMatch(/\/pull\/\d+/);
});

test("preserves the scheduler's GitHub credential route", () => {
  const result = runCensus([page(0, [])]);

  expect(result.githubAgent).toBe("1");
});

test("rereads the open pull request list when its total changes between pages", () => {
  const result = runCensus([page(2, [{ number: 20, ...approved }], true), page(1, [])], {
    retryResponse: [page(1, [{ number: 103, ...approved }])],
  });

  expectOnePost(result);
  expect(result.body.match(/\[#\d+\]\([^)]+\)/g)).toEqual([
    "[#103](https://github.com/example/widgets/pull/103)",
  ]);
});

test.each<[string, unknown]>([
  ["no pages", []],
  ["a missing trailing page", [page(1, [{ number: 20, ...approved }], true)]],
  [
    "a GraphQL error alongside data",
    [{ ...page(0, []), errors: [{ message: "Something went wrong" }] }],
  ],
  ["a count that exceeds the number of rows", [page(1, [])]],
  [
    "different total counts across pages",
    [page(1, [{ number: 20, ...approved }], true), page(2, [{ number: 103, ...approved }])],
  ],
  [
    "a duplicate pull request across pages",
    [page(2, [{ number: 20, ...approved }], true), page(2, [{ number: 20, ...approved }])],
  ],
  [
    "a pull request with no review decision field",
    [page(1, [{ number: 20, isCrossRepository: true }])],
  ],
])("does not post after %s", (_name, response) => {
  expectNoPost(runCensus(response));
});

test("does not post when GitHub exits unsuccessfully with otherwise valid output", () => {
  expectNoPost(runCensus([page(0, [])], { githubStatus: 1 }));
});

test("exits unsuccessfully when Dispatch rejects the report", () => {
  const result = runCensus([page(0, [])], { dispatchStatus: 7 });

  expect(result.cli.exitCode).not.toBe(0);
  expect(result.dispatchArgs.trimEnd().split("\n")).toEqual([
    "comment",
    "--issue",
    issue,
    "--body-file",
    "-",
  ]);
  expect(result.body).toMatch(/\b0\b/);
});
