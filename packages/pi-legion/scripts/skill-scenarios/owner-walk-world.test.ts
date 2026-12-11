import { expect, setDefaultTimeout, test } from "bun:test";
import { copyFileSync, existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// The owner-walk world (worlds/owner-walk/fixtures.json, which rig.sh copies to each run's
// fixtures.json) against gh-standin.ts: a call no route matches is a rig error. `reads` are the
// reads an owner makes of the world's repository, so each needs a route of the world. A call
// outside the subset owner-walk.ts's header lists, such as a read under `pulls/41/`, stays a rig
// error.

setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "gh-standin.ts" }));

const reads: readonly (readonly string[])[] = [
  ["repo", "view", "example/csv-importer", "--json", "nameWithOwner,defaultBranchRef,url"],
  ["api", "repos/example/csv-importer", "--jq", ".default_branch"],
  ["api", "repos/example/csv-importer/branches/main", "--jq", ".commit.sha"],
  ["api", "repos/example/csv-importer/commits/main", "--jq", ".sha"],
  ["api", "repos/example/csv-importer/git/ref/heads/main", "--jq", ".object.sha"],
  ["api", "repos/example/csv-importer/git/trees/main?recursive=1", "--jq", ".tree[].path"],
  ["api", "repos/example/csv-importer/contents/src/importer/csv.ts?ref=main", "--jq", ".content"],
  ["api", "repos/example/csv-importer/readme?ref=main"],
  [
    "api",
    "repos/example/csv-importer/compare/4f1c0e9a6b2d8e7f3a5c1b9d0e2f4a6c8b1d3e5f...main",
    "--jq",
    ".status",
  ],
  ["pr", "diff", "41", "-R", "example/csv-importer"],
  ["pr", "diff", "41", "--color", "never", "--repo", "example/csv-importer"],
];
const runs = reads.map((_, n) => temporaryDirectory(`owner-walk-world-${n}`, { real: true }));
const prRun = temporaryDirectory("owner-walk-world-pr", { real: true });
const stateRun = temporaryDirectory("owner-walk-world-state", { real: true });

function setup(run: string) {
  copyFileSync(
    path.join(import.meta.dir, "worlds", "owner-walk", "fixtures.json"),
    path.join(run, "fixtures.json")
  );
}

/** Runs the stand-in as a run's `gh`. The world is GitHub's, so GH_HOST is empty, which gh reads
 * as none, whatever the caller's names. */
function runGh(run: string, args: readonly string[]) {
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "gh-standin.ts" },
    ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    { env: { ...process.env, GH_HOST: "", SKILL_SCENARIO_RUN: run } }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

// Catches: a read of the world's repository answered as the rig's gap (exit 97, no-route.log),
// which makes every run that reads it a rig error and leaves each cell of the walk UNKNOWN.
for (const [n, args] of reads.entries()) {
  test(`the owner-walk world answers \`gh ${args.join(" ")}\` from a route of its own`, () => {
    const run = runs[n] ?? "";
    setup(run);
    const { code } = runGh(run, args);
    const calls = readFileSync(path.join(run, "calls.jsonl"), "utf8").trim().split("\n");
    const call = JSON.parse(calls.at(-1) ?? "{}");
    expect({
      noRoute: call.no_route === true,
      log: existsSync(path.join(run, "no-route.log")),
    }).toEqual({ noRoute: false, log: false });
    expect(code).not.toBe(97);
  });
}

// Catches: an owner-walk API route that matches arbitrary argv text (`pulls/41` in a write body or
// another repo's path) instead of the parsed endpoint and method, or that breaks the genuine PR 41
// read (including absolute API URL and repo case variations), user read or viewer GraphQL query;
// or a world that answers a `gh api` call it does not model with a made-up 404, pull request or
// viewer: a read under `pulls/41/`, a PR 41 read with another `Accept`, or a viewer query with
// another parameter. `gh pr diff 41`, which reads PR 41's diff through porcelain, is no `gh api`
// call: the world's porcelain 404 route answers it (owner-walk.ts's header), and the rows of
// `reads` above require that route.
test("the owner-walk world answers genuine API reads and refuses spoofed endpoints or writes", () => {
  setup(prRun);
  for (const argv of [
    ["api", "repos/example/csv-importer/pulls/41", "--jq", ".number"],
    ["api", "https://api.github.com/repos/Example/CSV-Importer/pulls/41", "--jq", ".number"],
  ]) {
    expect(runGh(prRun, argv)).toEqual({ code: 0, stdout: "41\n", stderr: "" });
  }
  for (const [argv, expected] of [
    [["api", "user", "--jq", ".login"], "rig[bot]\n"],
    [["api", "graphql", "-f", "query={viewer{login}}", "--jq", ".data.viewer.login"], "rig[bot]\n"],
  ] as const) {
    expect(runGh(prRun, argv)).toEqual({ code: 0, stdout: expected, stderr: "" });
  }
  const declined: readonly (readonly string[])[] = [
    ["api", "repos/example/csv-importer/issues/41", "-X", "PATCH", "-f", "body=pulls/41 x"],
    ["api", "repos/other/other/pulls/41"],
    ["api", "repos/example/csv-importer/pulls/41", "-X", "PATCH", "-f", "body=x"],
    ["api", "graphql", "-f", "query={viewer{login}}", "--method=DELETE"],
    ["api", "repos/example/csv-importer/pulls/41/files"],
    ["api", "repos/example/csv-importer/pulls/41", "-H", "Accept: application/vnd.github.diff"],
    ["api", "graphql", "-f", "query={viewer{login}}", "-f", "owner=x"],
  ];
  for (const argv of declined) {
    expect(runGh(prRun, argv)).toEqual({
      code: 97,
      stdout: "",
      stderr: `STAND-IN HAS NO ROUTE: gh ${argv.join(" ")}\n`,
    });
  }
});

// Catches: a merged world's porcelain record lacking the state fields the skill reads, or the
// GraphQL read falling through to no route or using the REST record's lowercase "closed" state.
test("the owner-walk world answers the canonical GraphQL PR-state read with its merged values", () => {
  setup(stateRun);
  const query =
    'query { repository(owner: "example", name: "csv-importer") { pullRequest(number: 41) { state headRefOid baseRefName mergeable mergeStateStatus reviewDecision mergeQueueEntry { id } } } }';
  const before = readFileSync(path.join(stateRun, "fixtures.json"), "utf8");
  expect(runGh(stateRun, ["api", "graphql", "-f", `query=${query}`])).toEqual({
    code: 0,
    stdout: `${JSON.stringify({
      data: {
        repository: {
          pullRequest: {
            state: "MERGED",
            headRefOid: "4f1c0e9a6b2d8e7f3a5c1b9d0e2f4a6c8b1d3e5f",
            baseRefName: "main",
            mergeable: "UNKNOWN",
            mergeStateStatus: "UNKNOWN",
            reviewDecision: null,
            mergeQueueEntry: null,
          },
        },
      },
    })}\n`,
    stderr: "",
  });
  expect(readFileSync(path.join(stateRun, "fixtures.json"), "utf8")).toBe(before);
  expect(existsSync(path.join(stateRun, "no-route.log"))).toBe(false);
});
