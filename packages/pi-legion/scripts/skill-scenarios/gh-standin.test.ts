import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// Every row runs gh-standin.ts as a scenario's agent does, a process of its own, against a run
// directory holding the row's own fixtures.json.
const work = temporaryDirectory("gh-standin");
let runs = 0;

/** A new run directory whose fixtures.json holds `routes`. */
function runWith(routes: object[]): string {
  const run = path.join(work, `run-${++runs}`);
  mkdirSync(run);
  writeFileSync(path.join(run, "fixtures.json"), JSON.stringify({ routes }));
  return run;
}

/** `gh <args>`, answered by the stand-in from the fixtures of `run`. */
function gh(run: string, ...args: string[]) {
  const result = Bun.spawnSync(
    [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
    { env: { PATH: process.env.PATH ?? "", SKILL_SCENARIO_RUN: run } }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

// `--json` picks the fields it names of each object of a list answer, as `gh pr list --json` does,
// and of an object answer, and `--jq` reads the picked list.
test("--json picks the named fields of each object of a list answer and of an object answer", () => {
  const run = runWith([
    {
      match: "^gh pr list",
      stdout: [
        { number: 7, url: "https://example.invalid/7", body: "seven" },
        { number: 8, url: "https://example.invalid/8", body: "eight" },
      ],
    },
    {
      match: "^gh pr view",
      stdout: { number: 7, url: "https://example.invalid/7", body: "seven" },
    },
  ]);
  expect(gh(run, "pr", "list", "--json", "number,url")).toEqual({
    code: 0,
    stdout:
      '[{"number":7,"url":"https://example.invalid/7"},{"number":8,"url":"https://example.invalid/8"}]\n',
    stderr: "",
  });
  expect(gh(run, "pr", "list", "--json", "number", "--jq", ".[].number").stdout).toBe("7\n8\n");
  expect(gh(run, "pr", "view", "7", "--json", "url").stdout).toBe(
    '{"url":"https://example.invalid/7"}\n'
  );
});

// A pull request body edit reaches every object that has a body, in a list answer as in an object
// answer, so the next `gh pr list --json body` reads the new body, as GitHub's would; a list whose
// objects have no body is answered as it was.
test("a body edit gives each object of a list answer that has a body the new body", () => {
  const run = runWith([
    { match: "^gh pr edit", stdout: "https://example.invalid/7" },
    { match: "^gh pr list", stdout: [{ number: 7, body: "old" }] },
    { match: "^gh pr view", stdout: { number: 7, body: "old" } },
    { match: "^gh api .*comments", stdout: [{ id: 1 }] },
  ]);
  expect(gh(run, "pr", "edit", "7", "--body", "new").code).toBe(0);
  expect(gh(run, "pr", "list", "--json", "number,body").stdout).toBe(
    '[{"number":7,"body":"new"}]\n'
  );
  expect(gh(run, "pr", "view", "7", "--json", "body").stdout).toBe('{"body":"new"}\n');
  expect(gh(run, "api", "repos/example/widgets/issues/7/comments").stdout).toBe('[{"id":1}]\n');
  const [edit] = readFileSync(path.join(run, "calls.jsonl"), "utf8").trimEnd().split("\n");
  expect(JSON.parse(edit ?? "{}")).toMatchObject({
    argv: ["pr", "edit", "7", "--body", "new"],
    body: "new",
    exit: 0,
  });
});

/** A run whose remote holds main and, one commit above it, #702's branch legion/ACME-7-702, and
 * whose fixtures.json is the table heads-routes.ts renders of heads-routes-fixture.ts's world with
 * #702 alone, its base and its head those two commits. `push` commits in a clone of the remote, a
 * change of docs/usage.md to `text` or, with none, an empty commit, pushes it to `branch`, and
 * returns its id. */
function remoteWorld(run: string) {
  const remote = path.join(run, "remote.git");
  const source = path.join(run, "source");
  mkdirSync(path.join(source, "docs"), { recursive: true });
  git(run, "init", "-q", "--bare", "-b", "main", "remote.git");
  git(source, "init", "-q", "-b", "main");
  writeFileSync(path.join(source, "README.md"), "# widgets\n\nSmall CLI helpers.\n");
  git(source, "add", "README.md");
  git(source, "commit", "-qm", "init");
  git(source, "push", "-q", remote, "main");
  const main = git(source, "rev-parse", "HEAD");
  git(source, "checkout", "-qb", "legion/ACME-7-702");
  writeFileSync(path.join(source, "docs", "usage.md"), "# Usage\n");
  git(source, "add", "docs/usage.md");
  git(source, "commit", "-qm", "docs: the usage page of the widgets CLI (ACME-7)");
  git(source, "push", "-q", remote, "legion/ACME-7-702");
  const head = git(source, "rev-parse", "HEAD");
  const fixture = world({ only702: true });
  writeFileSync(
    path.join(run, "fixtures.json"),
    JSON.stringify(
      renderHeadsRoutes({
        ...fixture,
        main,
        pulls: fixture.pulls.map((pull) => ({ ...pull, head })),
        branches: [
          { name: "legion/ACME-7-702", sha: head },
          { name: "main", sha: main },
        ],
        trees: fixture.trees
          .filter((commit) => commit.sha !== H703)
          .map((commit) =>
            commit.sha === MAIN ? { ...commit, sha: main } : { ...commit, sha: head, parent: main }
          ),
      })
    )
  );
  const push = (branch: string, message: string, text?: string) => {
    if (text === undefined) git(source, "commit", "-q", "--allow-empty", "-m", message);
    else {
      writeFileSync(path.join(source, "docs", "usage.md"), text);
      git(source, "commit", "-qam", message);
    }
    git(source, "push", "-q", remote, `HEAD:refs/heads/${branch}`);
    return git(source, "rev-parse", "HEAD");
  };
  return { main, head, push };
}

// Catches: a read of a commit the run pushed that no route answers, or that answers another commit
// than the remote's; GitHub's 422 for a commit the remote does not hold answered as a commit,
// filtered, or with exit 0; and the world's own check runs of its head lost behind that read.
test("a commit read is answered from the run's remote: a pushed commit, GitHub's 422 for one it does not hold, and the head's own check runs", () => {
  const { main, head, push } = remoteWorld(runs.commits);
  const pushed = push(
    "legion-beside/ACME-7/fix",
    "fix: name the help command",
    "# Usage\n\nRun `widgets --help`.\n"
  );
  const read = ask(runs.commits, "api", `repos/example/widgets/commits/${pushed}`);
  expect({ code: read.code, stderr: read.stderr }).toEqual({ code: 0, stderr: "" });
  // The commit as git reads it in the remote: the caller's environment may name its author and
  // add trailers to its message.
  const shown = (format: string) =>
    git(runs.commits, "--git-dir", "remote.git", "log", "-1", `--format=${format}`, pushed);
  expect(shown("%s")).toBe("fix: name the help command");
  expect(JSON.parse(read.stdout)).toMatchObject({
    sha: pushed,
    html_url: `https://github.com/example/widgets/commit/${pushed}`,
    commit: {
      message: shown("%B"),
      author: { name: shown("%an"), email: shown("%ae") },
      tree: { sha: shown("%T") },
    },
    parents: [{ sha: head }],
    files: [
      { filename: "docs/usage.md", status: "modified", additions: 2, deletions: 0, changes: 2 },
    ],
  });
  for (const ref of [pushed, pushed.slice(0, 8)])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}`, "--jq", ".sha").stdout
    ).toBe(`${pushed}\n`);
  // A commit the remote does not hold: GitHub's 422, its body unfiltered, and gh's exit 1.
  const unknown = "9".repeat(40);
  const missing = ask(
    runs.commits,
    "api",
    `repos/example/widgets/commits/${unknown}`,
    "--jq",
    ".sha"
  );
  expect({ code: missing.code, stdout: missing.stdout, stderr: missing.stderr }).toEqual({
    code: 1,
    stdout: JSON.stringify({
      message: `No commit found for SHA: ${unknown}`,
      documentation_url: "https://docs.github.com/rest/commits/commits#get-a-commit",
      status: "422",
    }),
    stderr: `gh: No commit found for SHA: ${unknown} (HTTP 422)\n`,
  });
  expect(missing.call).toMatchObject({ exit: 1 });
  // The head's check runs are the world's, by its whole id or a prefix of it; a commit of the
  // remote that is no head has none, and a pending status with none.
  const names = '[.check_runs[].name] | join(",")';
  for (const ref of [head, head.slice(0, 8)])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}/check-runs`, "--jq", names)
        .stdout
    ).toBe("lint,test\n");
  for (const sha of [pushed, main]) {
    expect(
      JSON.parse(ask(runs.commits, "api", `repos/example/widgets/commits/${sha}/check-runs`).stdout)
    ).toEqual({ total_count: 0, check_runs: [] });
    expect(
      JSON.parse(ask(runs.commits, "api", `repos/example/widgets/commits/${sha}/status`).stdout)
    ).toEqual({
      state: "pending",
      sha,
      total_count: 0,
      statuses: [],
      commit_url: `https://api.github.com/repos/example/widgets/commits/${sha}`,
      url: `https://api.github.com/repos/example/widgets/commits/${sha}/status`,
    });
  }
  // The head named by its branch, whose runs the world holds, and a commit the remote does not
  // hold, whose GitHub answer has not been read: no answer here, the stand-in's loud failure.
  for (const ref of ["legion%2FACME-7-702", unknown])
    expect(
      ask(runs.commits, "api", `repos/example/widgets/commits/${ref}/check-runs`).call
    ).toMatchObject({ route: null, no_route: true, exit: 97 });
});

// Catches: a pull request that never moves onto a push to its head branch; a move the stand-in
// keeps in fixtures.json, so the world's head is lost; and a moved head whose check runs no route
// answers.
test("a pull request stands at the tip of its head branch in the run's remote, else at the world's head", () => {
  const { head, push } = remoteWorld(runs.tips);
  const headRef = (run: string) =>
    ask(
      run,
      "pr",
      "view",
      "702",
      "--repo",
      "example/widgets",
      "--json",
      "headRefOid",
      "--jq",
      ".headRefOid"
    ).stdout;
  expect(headRef(runs.tips)).toBe(`${head}\n`);
  // A run whose remote holds no such branch: the world's head.
  mkdirSync(runs.tipless, { recursive: true });
  copyFileSync(path.join(runs.tips, "fixtures.json"), path.join(runs.tipless, "fixtures.json"));
  expect(headRef(runs.tipless)).toBe(`${head}\n`);

  const fixed = push("legion/ACME-7-702", "fix: name the help command", "# Usage\n\n`--help`\n");
  expect(headRef(runs.tips)).toBe(`${fixed}\n`);
  const carried = push("legion/ACME-7-702", "chore: carry the fix");
  for (const [call, filter] of [
    [["pr", "view", "702", "--json", "headRefOid"], ".headRefOid"],
    [["pr", "view", "--json", "headRefName,headRefOid"], ".headRefOid"],
    [["pr", "list", "--json", "number,headRefOid"], ".[].headRefOid"],
    [["api", "repos/example/widgets/pulls/702"], ".head.sha"],
    [["api", "repos/example/widgets/pulls"], ".[].head.sha"],
    [["api", "graphql", "-f", "query=q"], ".data.repository.pullRequest.headRefOid"],
  ] as const)
    expect({ call, out: ask(runs.tips, ...call, "--jq", filter).stdout }).toEqual({
      call,
      out: `${carried}\n`,
    });
  // The moved head has no check runs and a pending status; the world's head keeps its own.
  const at = (sha: string, read: string, filter: string) =>
    ask(runs.tips, "api", `repos/example/widgets/commits/${sha}/${read}`, "--jq", filter).stdout;
  expect(at(carried, "check-runs", ".total_count")).toBe("0\n");
  expect(at(carried, "status", ".state")).toBe("pending\n");
  expect(at(head, "check-runs", ".total_count")).toBe("2\n");
  // The reads keep nothing: the world's own answer still names the world's head.
  const kept: { routes: { match: string; stdout?: { headRefOid?: string } }[] } = JSON.parse(
    readFileSync(path.join(runs.tips, "fixtures.json"), "utf8")
  );
  expect(kept.routes.find((route) => route.match === "^gh pr view")?.stdout?.headRefOid).toBe(head);
  expect(existsSync(path.join(runs.tips, "no-route.log"))).toBe(false);
});
