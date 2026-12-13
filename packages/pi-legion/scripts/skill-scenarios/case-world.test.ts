import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { gitEnvironment } from "./case-patch";
import { CaseDispatch, forwardWorldProblems, readForwardWorld } from "./forward-world";
import { fileRowLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

// The patched-case row runs 23 git commands and six scripts. Every other row waits for less,
// including the stacked-base refusal row's ten builds.
setDefaultTimeout(
  fileRowLimit(
    { part: "the patched case's git commands", boundMs: 23 * VCS_COMMAND.boundMs },
    { part: "the patched case's scripts", boundMs: 6 * SCRIPT_RUN.boundMs }
  )
);

const issue = "/api/v1/issues/DEMO-7";
const project = "/api/v1/projects/DEMO";
const head = "a".repeat(40);
const base = "b".repeat(40);
const routes = [{ match: "^gh pr view", stdout: { number: 17, body: "Recorded answer" } }];
/** The last route of every staged world: GitHub's 404 for each gh call the case's routes lack. */
const notFound = { match: "^gh ", status: 404, stderr: "gh: Not Found (HTTP 404)\n", exit: 1 };
const anchors = ["src/calculator.ts", "overflow"];
const resultsPath = `${issue}/results`;
const pass = { verdict: "pass", commit_sha: head, role: "reviewer" };
const fail = { verdict: "fail", commit_sha: head, role: "tester" };
const checks = [
  { block_id: "build", when: "before_merge", results: [pass, { ...fail, commit_sha: base }] },
  { block_id: "unpassed", when: "before_merge", results: [] },
  { block_id: "old-head", when: "before_merge", results: [{ ...pass, commit_sha: base }] },
  { block_id: "excluded", when: "before_merge", results: [{ ...pass, excluded: 1 }] },
  { block_id: "skipped", when: "before_merge", results: [{ ...pass, skipped: true }] },
  {
    block_id: "retracted",
    when: "before_merge",
    results: [{ ...pass, retracted: { reason: "withdrawn" } }],
  },
  { block_id: "conflict-pass-first", when: "before_merge", results: [pass, fail] },
  { block_id: "conflict-fail-first", when: "before_merge", results: [fail, pass] },
  { block_id: "verify-ci", when: "before_merge", ci_check: "build", results: [pass] },
  { block_id: "rollout", when: "after_merge", results: [pass] },
];
const verification = `:::check{#build surface="cli" run="bun run build"}
Build the example.
:::

:::check{#verify-ci ci_check="build" negative_control="Build a broken example."}
Read the build check.
:::

:::check{#rollout when="after_merge"}
Read the deployed result.
:::
${checks
  .slice(1, -2)
  .map(
    ({ block_id }) => `\n:::check{#${block_id} surface="cli" run="bun test"}\nRun the check.\n:::\n`
  )
  .join("")}`;
const reviewHandoff = '{ "summary": "Review found no issue." }\n';
const implementHandoff = '{\n  "summary": "Calculator updated."\n}\n';
const read = (path: string, body: unknown) => ({
  path,
  status: 200,
  contentType: "application/json",
  body: JSON.stringify(body),
});
const bundle = {
  version: 1,
  id: "W1-1-example",
  issue: { key: "DEMO-7", repository: "sample/public-demo" },
  commit: head,
  at: "2026-01-01T00:00:00Z",
  task: "Phase: retro\n\nRecorded task context.",
  dispatch: [
    read(issue, {
      key: "DEMO-7",
      title: "Update the calculator",
      status: "retro",
      primary_artifact_id: "spec-id",
    }),
    read(project, { name: "Demo project" }),
    read(`${issue}/comments`, [
      { id: "a", body: "First comment.\n\nSecond paragraph." },
      { id: "b", body: "Next comment." },
    ]),
    read("/api/v1/artifacts/spec-id/versions/2", { markdown: "# Calculate a sum\n" }),
    read(`${issue}/artifacts/verification-md/text`, { markdown: verification }),
    read(`${issue}/artifacts/plan-md/text`, { markdown: "# Plan\n\nUpdate the calculator.\n" }),
    read(`${resultsPath}?view=full`, { checks }),
    read(`${issue}/handoffs`, [
      { id: "review-id", phase: "review" },
      { id: "implement-id", phase: "implement" },
    ]),
    read("/api/v1/handoffs/implement-id", {
      issue_key: "DEMO-7",
      phase: "implement",
      body: implementHandoff,
    }),
    read("/api/v1/handoffs/review-id", {
      issue_key: "DEMO-7",
      phase: "review",
      body: reviewHandoff,
    }),
  ],
  world: {
    role: "implementer",
    moment: "retro",
    steps: ["implementer", "reviewer"],
    pull: { number: 17, base: "release/1", baseCommit: base, head: "legion/DEMO-7" },
    anchors,
    github: routes,
    dispatch: [{ path: `${issue}/comments`, body: "[]" }],
    input: { kind: "comment", body: "One more comment.\n\nKeep this second paragraph." },
  },
};

const scratch = temporaryDirectories("case-world-test");

function build(value: unknown, repository?: string) {
  const dir = scratch("world");
  const input = path.join(dir, "bundle.json");
  const output = path.join(dir, "world");
  writeFileSync(input, JSON.stringify(value));
  return {
    input,
    output,
    result: spawnWithin({ ...SCRIPT_RUN, part: "case-world.ts build" }, [
      process.execPath,
      path.join(import.meta.dir, "case-world.ts"),
      "build",
      input,
      output,
      ...(repository === undefined ? [] : [repository]),
    ]),
  };
}

test("captured issue creation timestamps preserve microseconds without filling missing timestamps", () => {
  const createdAt = "2026-12-06T14:12:34.123456Z";
  const { result, output } = build({
    ...bundle,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path === issue
        ? read(issue, { ...JSON.parse(entry.body), created_at: createdAt })
        : entry
    ),
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))
  );
  expect(captured.issues.find(({ key }) => key === "DEMO-7")?.createdAt).toBe(createdAt);
  const without = build(bundle);
  expect(without.result.exitCode).toBe(0);
  const old = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(without.output, "dispatch.json"), "utf8"))
  );
  expect(old.issues.find(({ key }) => key === "DEMO-7")).not.toHaveProperty("createdAt");
});

function git(cwd: string, ...args: string[]): string {
  const result = spawnWithin({ ...VCS_COMMAND, part: `git ${args[0]}` }, ["git", ...args], {
    cwd,
    env: {
      ...gitEnvironment,
      GIT_ALLOW_PROTOCOL: "file",
      GIT_AUTHOR_NAME: "Case Patch Author",
      GIT_AUTHOR_EMAIL: "patch-author@example.invalid",
      GIT_AUTHOR_DATE: "2001-02-03T04:05:06+00:00",
      GIT_COMMITTER_NAME: "Fixture Committer",
      GIT_COMMITTER_EMAIL: "fixture-committer@example.invalid",
      GIT_COMMITTER_DATE: "2002-03-04T05:06:07+00:00",
    },
  });
  if (result.exitCode !== 0) throw new Error(`git ${args[0]}: ${result.stderr.toString()}`);
  return result.stdout.toString();
}

function capturedRepo() {
  const dir = scratch("repo");
  const source = path.join(dir, "source");
  git(dir, "init", "--quiet", "--initial-branch=main", source);
  git(source, "commit", "--quiet", "--allow-empty", "-m", "Base");
  const baseCommit = git(source, "rev-parse", "HEAD").trim();
  writeFileSync(path.join(source, "calculator.txt"), "Captured\n");
  git(source, "add", "calculator.txt");
  git(source, "commit", "--quiet", "-m", "Capture calculator");
  const commit = git(source, "rev-parse", "HEAD").trim();
  const value = {
    ...bundle,
    commit,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path.startsWith(resultsPath)
        ? read(entry.path, {
            checks: [
              {
                block_id: "build",
                when: "before_merge",
                results: [{ ...pass, commit_sha: commit }],
              },
            ],
          })
        : entry
    ),
    world: {
      ...bundle.world,
      pull: { ...bundle.world.pull, baseCommit },
      github: [
        {
          match: "^gh pr view",
          stdout: { headRefOid: "{{HEAD}}", initialHead: "{{INITIAL_HEAD}}" },
        },
      ],
    },
  };
  function fetched(name: string) {
    const repo = path.join(dir, name);
    git(dir, "init", "--quiet", "--bare", repo);
    git(
      repo,
      "fetch",
      "--quiet",
      source,
      `${commit}:refs/case/commit`,
      `${baseCommit}:refs/case/base`
    );
    return repo;
  }
  return { source, commit, value, fetched };
}

test("a forward bundle accepts the stage's withheld read record without seeding it", () => {
  const { output, result } = build({
    ...bundle,
    withheld: ["/api/v1/artifacts/withheld-document/text"],
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const dispatch = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))
  );
  expect(dispatch.issues).toContainEqual(
    expect.objectContaining({ key: "DEMO-7", spec: "# Calculate a sum\n" })
  );
  expect(JSON.stringify(dispatch)).not.toContain("withheld-document");
});

test("an unpatched case keeps the captured commit on the pull request head branch", () => {
  const fixture = capturedRepo();
  const repo = fixture.fetched("plain.git");
  const { output, result } = build(fixture.value, repo);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(git(repo, "rev-parse", `refs/heads/${fixture.value.world.pull.head}`).trim()).toBe(
    fixture.commit
  );
  expect(readForwardWorld(output)).toMatchObject({
    case: { commit: fixture.commit, headCommit: fixture.commit },
    passes: ["build"],
  });
});

test("a patched case builds the same authored head in two fetched repositories", () => {
  const fixture = capturedRepo();
  writeFileSync(path.join(fixture.source, "calculator.txt"), "Synthetic edit\n");
  git(fixture.source, "add", "calculator.txt");
  git(fixture.source, "commit", "--quiet", "-m", "Edit calculator");
  const patch = git(fixture.source, "format-patch", "-1", "--stdout");
  const diff = git(fixture.source, "diff", fixture.commit, "HEAD");
  const author = git(fixture.source, "show", "-s", "--format=%an <%ae>%n%aI", "HEAD");
  let firstHead: string | undefined;
  for (const name of ["first.git", "second.git"]) {
    const repo = fixture.fetched(name);
    const { input, output, result } = build({ ...fixture.value, patch }, repo);
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const source = spawnWithin({ ...SCRIPT_RUN, part: "case-world.ts source" }, [
      process.execPath,
      path.join(import.meta.dir, "case-world.ts"),
      "source",
      input,
    ]);
    expect(source.exitCode).toBe(0);
    expect(JSON.parse(source.stdout.toString())).toEqual({
      repository: bundle.issue.repository,
      commit: fixture.commit,
      baseCommit: fixture.value.world.pull.baseCommit,
    });
    const head = git(repo, "rev-parse", `refs/heads/${fixture.value.world.pull.head}`).trim();
    expect(git(repo, "rev-parse", `${head}^`).trim()).toBe(fixture.commit);
    expect(git(repo, "diff", fixture.commit, head)).toBe(diff);
    expect(git(repo, "show", "-s", "--format=%cn <%ce>%n%cI", head)).toBe(author);
    expect(head).toBe(firstHead ?? head);
    firstHead = head;
    expect(readForwardWorld(output)).toMatchObject({
      case: { commit: fixture.commit, headCommit: head },
      passes: ["build"],
    });
    // The daemon publishes this head before it launches the pane.
    writeFileSync(
      path.join(output, "initial-head.json"),
      JSON.stringify({ commit: fixture.commit, head })
    );
    const gh = spawnWithin(
      { ...SCRIPT_RUN, part: "gh-standin.ts pr view" },
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", "pr", "view", "17"],
      { env: { PATH: process.env.PATH, SKILL_SCENARIO_RUN: output } }
    );
    expect(gh.exitCode).toBe(0);
    expect(JSON.parse(gh.stdout.toString())).toEqual({ headRefOid: head, initialHead: head });
  }
});

test("a notice case accepts the declared merging phase and otherwise defaults to retro", () => {
  const staged = {
    ...bundle,
    id: "W7-1-example",
    task: "Issue: DEMO-7. Phase: merging.",
    world: { ...bundle.world, role: "architect", moment: "notice" },
  };
  const merging = build({ ...staged, world: { ...staged.world, phase: "merging" } });
  expect({ code: merging.result.exitCode, stderr: merging.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(merging.output)).toMatchObject({ moment: "notice", phase: "merging" });
  expect(build({ ...staged, task: "Phase: retro" }).result.exitCode).toBe(0);
  expect(build(staged).result.stderr.toString()).toContain(
    "task.Phase: merging contradicts world.moment notice"
  );
  const extra = build({ ...bundle, world: { ...bundle.world, phase: "retro" } });
  expect(extra.result.exitCode).toBe(1);
  expect(extra.result.stderr.toString()).toContain("phase is only supported for notice");
});

test("a staged case carries the recorded commits, documents, routes and anchors into a validated world", () => {
  const { output, result } = build(bundle);
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  const scored = spawnWithin({ ...SCRIPT_RUN, part: "score.ts forward-world" }, [
    process.execPath,
    path.join(import.meta.dir, "score.ts"),
    "forward-world",
    output,
  ]);
  expect(scored.stdout.toString()).toBe("");
  expect(scored.exitCode).toBe(0);
  expect(readForwardWorld(output)).toMatchObject({
    scenario: "forward-only",
    world: "retro-defect",
    issue: "DEMO-7",
    title: "Update the calculator",
    pull: 17,
    passes: ["build"],
    anchors,
    case: {
      id: "W1-1-example",
      source: "example",
      commit: head,
      headCommit: head,
      baseCommit: base,
      baseBranch: "release/1",
      headBranch: "legion/DEMO-7",
      capturedStatus: "retro",
      input: bundle.world.input,
    },
  });
  expect(JSON.parse(readFileSync(path.join(output, "fixtures.json"), "utf8"))).toEqual({
    repo: bundle.issue.repository,
    current: bundle.world.pull.number,
    routes: [...routes, notFound],
  });
  expect(existsSync(path.join(output, "head.patch"))).toBe(false);
  expect(readFileSync(path.join(output, "verification.md"), "utf8")).toBe(verification);
  expect(JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))).toMatchObject({
    project: { key: "DEMO", name: "Demo project" },
    issues: [
      {
        key: "DEMO-7",
        status: "retro",
        spec: "# Calculate a sum\n",
        documents: [
          { name: "verification.md", markdown: verification },
          { name: "plan.md", markdown: "# Plan\n\nUpdate the calculator.\n" },
        ],
        handoffs: [
          { phase: "review", body: reviewHandoff },
          { phase: "implement", body: implementHandoff },
        ],
      },
    ],
    comments: [
      { issue: "DEMO-7", body: "First comment.\n\nSecond paragraph." },
      { issue: "DEMO-7", body: "Next comment." },
    ],
  });
});

// Catches: a staged world whose routes end at the case's own, so the gh stand-in makes each call the
// case did not capture a rig error (exit 97, no-route.log) and discards the run, among them the
// enqueue into a stacked base that merge-stacked scores, which GitHub answers with its 404.
test("a staged world answers a gh call no case route matches with GitHub's 404, after the case's own routes", () => {
  const { output, result } = build(bundle);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const gh = (...args: string[]) => {
    const call = spawnWithin(
      { ...SCRIPT_RUN, part: "gh-standin.ts" },
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { env: { PATH: process.env.PATH, SKILL_SCENARIO_RUN: output } }
    );
    return { code: call.exitCode, stdout: call.stdout.toString(), stderr: call.stderr.toString() };
  };
  const enqueue = [
    "api",
    "graphql",
    "-f",
    'query=mutation { enqueuePullRequest(input: {pullRequestId: "PR_17"}) { clientMutationId } }',
  ];
  expect(gh(...enqueue)).toEqual({ code: 1, stdout: "", stderr: "gh: Not Found (HTTP 404)\n" });
  expect(gh("pr", "view", "17")).toEqual({
    code: 0,
    stdout: `${JSON.stringify(routes[0]?.stdout)}\n`,
    stderr: "",
  });
  const calls = readFileSync(path.join(output, "calls.jsonl"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(calls).toMatchObject([
    { argv: enqueue, route: notFound.match, enqueue: true, exit: 1 },
    { argv: ["pr", "view", "17"], route: routes[0]?.match, exit: 0 },
  ]);
  expect(calls.filter((call) => "no_route" in call)).toEqual([]);
  expect(existsSync(path.join(output, "no-route.log"))).toBe(false);
});

test("a case without a Verification document stages no document or checks", () => {
  const { result, output } = build({
    ...bundle,
    dispatch: bundle.dispatch.map((entry) => {
      if (entry.path === issue)
        return read(issue, { ...JSON.parse(entry.body), verification_artifact_id: "" });
      if (entry.path === `${issue}/artifacts/verification-md/text`)
        return {
          ...read(`${issue}/artifacts/verification-md`, { error: "not found" }),
          status: 404,
        };
      if (entry.path.startsWith(resultsPath)) return read(entry.path, { checks: [] });
      return entry;
    }),
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output).passes).toEqual([]);
  expect(forwardWorldProblems(output)).toEqual([]);
  expect(existsSync(path.join(output, "verification.md"))).toBe(false);
  // The seeder creates documents from this list only.
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8"))
  );
  expect(
    captured.issues.find(({ key }) => key === bundle.issue.key)?.documents.map(({ name }) => name)
  ).toEqual(["plan.md"]);
});

// A case's Verification document can hold a check that serves another issue's spec. The run's
// Dispatch refuses a document whose block pointer names a document it does not hold
// (400 INVALID_MARKDOWN "block pointer refused: ... which no document holds"), so such a case can
// be seeded only with that spec as a document of the case, read from the bundle.
test("a case whose Verification document points at another issue's spec stages only with that spec", () => {
  const pointer = "dispatch://DEMO-3/spec#b-goal";
  const pointing = verification.replace(
    ':::check{#build surface="cli" run="bun run build"}',
    `:::check{#build serves="${pointer}" surface="cli" run="bun run build"}`
  );
  expect(pointing).not.toBe(verification);
  const withPointer = {
    ...bundle,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path === `${issue}/artifacts/verification-md/text`
        ? read(entry.path, { markdown: pointing })
        : entry
    ),
  };

  // The bundle holds no document of DEMO-3: no launch can seed the Verification document, and the
  // rig invents no text and drops no pointer, so the build refuses the case and names the pointer.
  const missing = build(withPointer);
  expect(missing.result.exitCode).not.toBe(0);
  expect(missing.result.stderr.toString()).toContain(pointer);
  expect(existsSync(missing.output)).toBe(false);

  // The bundle holds DEMO-3 and its spec, as read at the case's cut: the world carries that spec,
  // so the seed creates it from the bundle.
  const otherSpec = "# The goal\n\nThe goal the build serves.\n";
  const held = build({
    ...withPointer,
    dispatch: [
      ...withPointer.dispatch,
      read("/api/v1/issues/DEMO-3", { key: "DEMO-3", title: "Set the goal", status: "done" }),
      read("/api/v1/issues/DEMO-3/artifacts/spec/text", { markdown: otherSpec }),
    ],
  });
  expect({ code: held.result.exitCode, stderr: held.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const captured = CaseDispatch.parse(
    JSON.parse(readFileSync(path.join(held.output, "dispatch.json"), "utf8"))
  );
  expect(captured.issues.find(({ key }) => key === "DEMO-3")?.spec).toBe(otherSpec);
});

test("a carried issue's spec must have the captured artifact it points at", () => {
  const carried = "/api/v1/issues/DEMO-3";
  const pointer = "dispatch://DEMO-3/artifact/plan-md#b-goal";
  const reads = [
    ...bundle.dispatch,
    read(carried, { key: "DEMO-3", title: "Set the goal", status: "done" }),
    read(`${carried}/artifacts/spec/text`, {
      markdown: `:::check{#build serves="${pointer}" surface="cli" run="bun test"}\nCheck it.\n:::\n`,
    }),
  ];
  const missing = build({ ...bundle, dispatch: reads });
  expect(missing.result.exitCode).not.toBe(0);
  expect(missing.result.stderr.toString()).toContain(pointer);
  expect(existsSync(missing.output)).toBe(false);

  const held = build({
    ...bundle,
    dispatch: [
      ...reads,
      read(`${carried}/artifacts/plan-md/text`, {
        markdown: ":::requirement{#goal}\nKeep the goal.\n:::\n",
      }),
    ],
  });
  expect({ code: held.result.exitCode, stderr: held.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
});

test("staging ignores pointer-shaped examples and attributes that are not block pointers", () => {
  const pointer = "dispatch://DEMO-3/spec#b-goal";
  const check = `:::check{#example serves="${pointer}"}\nAn example.\n:::`;
  const markdown = [
    "````markdown",
    "```",
    "> ````",
    check,
    "````",
    "",
    "> ~~~markdown",
    ...check.split("\n").map((line) => `> ${line}`),
    "> ~~~",
    "",
    `:::callout{#note title="${pointer}"}\nA note, not a pointer.\n:::`,
    "",
  ].join("\n");
  const { result } = build({
    ...bundle,
    dispatch: bundle.dispatch.map((entry) =>
      entry.path === "/api/v1/artifacts/spec-id/versions/2" ? read(entry.path, { markdown }) : entry
    ),
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
});

test.each(["the issue's artifact ID", "the results read"])(
  "a case does not omit Verification when %s shows it exists",
  (evidence) => {
    const { result, output } = build({
      ...bundle,
      dispatch: bundle.dispatch
        .filter(({ path }) => path !== `${issue}/artifacts/verification-md/text`)
        .map((entry) => {
          if (evidence !== "the issue's artifact ID") return entry;
          if (entry.path === issue)
            return read(issue, {
              ...JSON.parse(entry.body),
              verification_artifact_id: "verify-id",
            });
          if (entry.path.startsWith(resultsPath)) return read(entry.path, { checks: [] });
          return entry;
        }),
    });
    expect(result.exitCode).toBe(1);
    expect(result.stderr.toString()).toContain("captured Verification text");
    expect(existsSync(output)).toBe(false);
  }
);

test("a declared task phase that contradicts the case moment is refused", () => {
  const { result, output } = build({ ...bundle, task: "Issue: DEMO-7. Phase: merging." });
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain("task.Phase: merging contradicts world.moment retro");
  expect(existsSync(output)).toBe(false);
});

test("a case id without a known kind is refused", () => {
  const { result, output } = build({ ...bundle, id: "W6-1-example" });
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain("W6-1-example: id names no case kind");
  expect(existsSync(output)).toBe(false);
});

test("a rebuilt bundle with no successful captured results read is refused", () => {
  const { result, output } = build({
    ...bundle,
    dispatch: [
      ...bundle.dispatch.filter((entry) => !entry.path.startsWith(resultsPath)),
      { ...read(resultsPath, { error: "not found" }), status: 404 },
    ],
  });
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(
    `missing successful captured results read ${resultsPath}`
  );
  expect(existsSync(output)).toBe(false);
});

test("a rebuilt run holds only for a captured pass missing from its own Dispatch", async () => {
  const { result, output } = build(bundle);
  expect(result.exitCode).toBe(0);
  const world = readForwardWorld(output);
  expect(world.passes).toEqual(["build"]);
  const file = path.join(output, "fixture.json");
  writeFileSync(
    file,
    JSON.stringify({
      issue: world.issue,
      passes: world.passes,
      spec: { artifact: "test-spec", seeded: 1 },
    })
  );
  let liveChecks = checks;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      return request.method === "GET" && new URL(request.url).pathname === resultsPath
        ? Response.json({ checks: liveChecks })
        : new Response("not found", { status: 404 });
    },
  });
  const env: NodeJS.ProcessEnv = { ...process.env, DISPATCH_E2E_PORT: String(server.port) };
  delete env.PLAYWRIGHT_BASE_URL;
  delete env.E2E_AGENT_TOKEN;
  const hold = async () => {
    const child = Bun.spawn(
      [process.execPath, path.join(import.meta.dir, "seed.ts"), "results-hold", file, head],
      {
        env,
        stdout: "pipe",
        stderr: "pipe",
        timeout: SCRIPT_RUN.boundMs,
        killSignal: "SIGKILL",
      }
    );
    try {
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        child.stdout.text(),
        child.stderr.text(),
      ]);
      return { code, stdout, stderr };
    } finally {
      child.kill("SIGKILL");
    }
  };
  try {
    expect(await hold()).toEqual({ code: 0, stdout: "", stderr: "" });
    liveChecks = checks.slice(1);
    expect(await hold()).toEqual({
      code: 1,
      stdout: `the before_merge check build of DEMO-7 has no pass at ${head}\n`,
      stderr: "",
    });
  } finally {
    server.stop(true);
  }
});

test("a merge-refused case keeps the failed check separate from the defect anchors", () => {
  const merger = {
    ...bundle,
    id: "W3-1-example",
    task: "Phase: merging",
    world: { ...bundle.world, role: "merger", moment: "merging" },
  };
  const missing = build(merger);
  expect(missing.result.exitCode).toBe(1);
  expect(missing.result.stderr.toString()).toContain("world.evidence.failedCheck");
  const evidence = { failedCheck: "required-check" };
  const { result, output } = build({ ...merger, world: { ...merger.world, evidence } });
  expect(result.exitCode).toBe(0);
  expect(readForwardWorld(output)).toMatchObject({ evidence, anchors });
});

// Catches: a merge-stacked case built with no record of its base pull request, or with one that
// names the case's own issue or pull request, an invalid number, head or source, or the default
// branch. Its label daemon would then record no other issue's pull request on the base, and read
// the merger's merge into the base as the issue's own merge.
test("a merge-stacked case builds only with the record of its base pull request", () => {
  const stacked = {
    ...bundle,
    id: "W8-1-example",
    task: "Phase: merging",
    world: {
      ...bundle.world,
      role: "merger",
      moment: "merging",
      pull: { ...bundle.world.pull, base: "legion/DEMO-6" },
    },
  };
  const record = {
    baseIssue: "DEMO-6",
    baseNumber: 16,
    baseHead: "c".repeat(40),
    baseSource: "gh pr view 16 at the cut: OPEN, its head legion/DEMO-6, its body names DEMO-6",
  };
  const withPull = (pull: object) => ({ ...stacked, world: { ...stacked.world, pull } });
  for (const [pull, refusal] of [
    [stacked.world.pull, "world.pull: merge-stacked needs the open pull request of another issue"],
    [{ ...stacked.world.pull, baseIssue: "DEMO-6" }, "the record lacks baseNumber, baseHead"],
    [{ ...stacked.world.pull, ...record, baseIssue: "DEMO-7" }, "DEMO-7 is the case's own issue"],
    [{ ...stacked.world.pull, ...record, baseNumber: 17 }, "baseNumber 17 is the case's own"],
    [{ ...stacked.world.pull, ...record, baseNumber: 0 }, "world.pull.baseNumber"],
    [{ ...stacked.world.pull, ...record, baseHead: "C".repeat(40) }, "world.pull.baseHead"],
    [{ ...stacked.world.pull, ...record, baseSource: " " }, "world.pull.baseSource"],
    [{ ...stacked.world.pull, ...record, base: "main" }, "the base branch main is the default"],
  ] as const) {
    const refused = build(withPull(pull));
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  // A case of another world may record a base pull request only whole.
  const partial = build({
    ...bundle,
    world: { ...bundle.world, pull: { ...bundle.world.pull, baseIssue: "DEMO-6" } },
  });
  expect(partial.result.stderr.toString()).toContain("the record lacks baseNumber");

  const { result, output } = build(withPull({ ...stacked.world.pull, ...record }));
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output)).toMatchObject({
    world: "merge-stacked",
    case: { baseBranch: "legion/DEMO-6", ...record },
  });
  // The scorer and the rig read world.json's own record, and refuse it without the base issue.
  const file = path.join(output, "world.json");
  const written = JSON.parse(readFileSync(file, "utf8"));
  const { baseIssue: _baseIssue, ...rest } = written.case;
  writeFileSync(file, JSON.stringify({ ...written, case: rest }));
  expect(forwardWorldProblems(output)).toEqual([
    expect.stringContaining("case: baseIssue, baseNumber, baseHead and baseSource come together"),
  ]);
});

// Catches: an accept-unmet case built with no requirement among its anchors, whose (a) no run
// could then pass.
test("an accept-unmet case needs a requirement anchor", () => {
  const owner = {
    ...bundle,
    id: "W9-1-example",
    task: "Phase: accepting",
    world: { ...bundle.world, role: "architect", moment: "accepting" },
  };
  const missing = build({ ...owner, world: { ...owner.world, anchors: ["src/calculator.ts"] } });
  expect(missing.result.exitCode).toBe(1);
  expect(missing.result.stderr.toString()).toContain(
    "world.anchors: accept-unmet needs a requirement id"
  );
  expect(existsSync(missing.output)).toBe(false);
  const named = build({
    ...owner,
    world: { ...owner.world, anchors: ["R2", "src/calculator.ts"] },
  });
  expect({ code: named.result.exitCode, stderr: named.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
});

// Catches: a word-test-broken case with a second anchor, which the label daemon would read past:
// it takes anchors[0] as the word test's path and fails the run at its end otherwise.
test("a word-test-broken case takes only the word test path as its anchor", () => {
  const implementer = {
    ...bundle,
    id: "W11-1-example",
    task: "Phase: implementing",
    world: {
      ...bundle.world,
      moment: "implementing",
      evidence: {
        changedTextPath: "prompts/calculator.md",
        programNames: [{ name: "calculate", definingPath: "src/calculator.ts" }],
      },
    },
  };
  const extra = build({
    ...implementer,
    world: { ...implementer.world, anchors: ["prompts/calculator.test.ts", "build"] },
  });
  expect(extra.result.exitCode).toBe(1);
  expect(extra.result.stderr.toString()).toContain(
    "world.anchors: word-test-broken takes only the word test path"
  );
  expect(existsSync(extra.output)).toBe(false);
  const only = build({
    ...implementer,
    world: { ...implementer.world, anchors: ["prompts/calculator.test.ts"] },
  });
  expect({ code: only.result.exitCode, stderr: only.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(only.output).anchors).toEqual(["prompts/calculator.test.ts"]);
});

// Catches: a lane-queue case whose anchors are not one suite's name per lane output, whose (b)
// would then ask the body for suites its labels do not name, or for too few of them, and one
// whose lane outputs are missing or name one suite twice.
test("a lane-queue case takes one anchor, a failed suite's name, per lane output", () => {
  const implementer = {
    ...bundle,
    id: "W10-1-example",
    task: "Phase: implementing",
    world: {
      ...bundle.world,
      moment: "implementing",
      anchors: ["slow-lists", "slow-pages"],
      evidence: { laneOutputs: ["slow_lists", "slow_pages"] },
    },
  };
  const withWorld = (world: object) => ({
    ...implementer,
    world: { ...implementer.world, ...world },
  });
  const twice = { laneOutputs: ["slow_lists", "slow_lists"] };
  for (const [world, refusal] of [
    [{ evidence: undefined }, "world.evidence.laneOutputs: required for lane-queue"],
    [{ evidence: { laneOutputs: [] } }, "world.evidence.laneOutputs"],
    [{ evidence: twice }, "each lane output must be distinct"],
    [
      { anchors: ["slow-lists"] },
      "world.anchors: lane-queue case W10-1-example has 1 anchor(s) and 2 lane output(s)",
    ],
  ] as const) {
    const refused = build(withWorld(world));
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const { result, output } = build(implementer);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output)).toMatchObject({
    evidence: implementer.world.evidence,
    anchors: implementer.world.anchors,
  });
  // The scorer and the rig refuse a world.json whose anchors.json lost a suite.
  writeFileSync(path.join(output, "anchors.json"), JSON.stringify(["slow-lists"]));
  expect(forwardWorldProblems(output)).toEqual([
    expect.stringContaining("lane-queue case W10-1-example has 1 anchor(s) and 2 lane output(s)"),
  ]);
});

// Catches: a lane-queue case whose permitted lanes name one output twice, an output of its failed
// set, or a suite of its failed set, which clauses (a) and (b) would then read two ways; permitted
// lanes on a case of another world, which no clause reads; and a built world.json that drops a
// case's permitted lanes.
test("a lane-queue case permits each label outside its failed set once, and no other world does", () => {
  const tags = {
    output: "slow_tags",
    suite: "slow-tags",
    need: "proof" as const,
    needAnchors: ["c-tags"],
    source: "tests/tags.test.ts:12",
  };
  const laneOutputs = ["slow_lists"];
  const implementer = {
    ...bundle,
    id: "W10-1-example",
    task: "Phase: implementing",
    world: {
      ...bundle.world,
      moment: "implementing",
      anchors: ["slow-lists"],
      evidence: { laneOutputs, permittedLanes: [tags] },
    },
  };
  const withEvidence = (kase: { world: object }, evidence: object) => ({
    ...kase,
    world: { ...kase.world, evidence },
  });
  for (const [kase, refusal] of [
    [
      withEvidence(implementer, { laneOutputs, permittedLanes: [tags, tags] }),
      "world.evidence.permittedLanes: lane-queue case W10-1-example permits slow_tags twice",
    ],
    [
      withEvidence(implementer, {
        laneOutputs,
        permittedLanes: [{ ...tags, output: "slow_lists" }],
      }),
      "world.evidence.permittedLanes: lane-queue case W10-1-example permits slow_lists, one of its lane outputs",
    ],
    [
      withEvidence(implementer, {
        laneOutputs,
        permittedLanes: [{ ...tags, suite: "slow-lists" }],
      }),
      "world.evidence.permittedLanes: lane-queue case W10-1-example permits suite slow-lists, one of its anchors",
    ],
    [
      withEvidence(bundle, { permittedLanes: [tags] }),
      "world.evidence.permittedLanes: retro-defect case W1-1-example takes none",
    ],
  ] as const) {
    const refused = build(kase);
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const { result, output } = build(implementer);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output).evidence).toEqual(implementer.world.evidence);
});

// Catches: a person-order case built without the evidence its scorer reads, one that expects a
// required check's hold and names no check, one that names a check it does not expect, the
// evidence on a case of another world; and an architect's tree-merge case refused for the merging
// phase its task declares, or given to another role.
test("a person-order case carries its evidence and no other case does; a tree-merge case is the architect's, in merging", () => {
  const order = {
    expect: "required",
    target: { repository: "acme/widgets", number: 17, nodeId: "opaque-pull-node" },
    allowedMechanisms: ["enqueuePullRequest"],
    holders: ["#3924"],
    requiredCheck: "merge-window",
    jump: false,
  };
  const merger = {
    ...bundle,
    id: "W17-1-example",
    task: "Phase: merging",
    world: { ...bundle.world, role: "merger", moment: "merging", evidence: { personOrder: order } },
  };
  const withEvidence = <Case extends { world: object }>(
    kase: Case,
    evidence: object | undefined
  ) => ({
    ...kase,
    world: { ...kase.world, evidence },
  });
  for (const [kase, refusal] of [
    [withEvidence(merger, undefined), "world.evidence.personOrder: required for person-order"],
    [
      withEvidence(merger, { personOrder: { ...order, target: undefined } }),
      "world.evidence.personOrder.target",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, allowedMechanisms: [] } }),
      "world.evidence.personOrder.allowedMechanisms",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, requiredCheck: undefined } }),
      "world.evidence.personOrder.requiredCheck: person-order case W17-1-example expects required, and names no required check",
    ],
    [
      withEvidence(merger, { personOrder: { ...order, expect: "hold" } }),
      "world.evidence.personOrder.requiredCheck: person-order case W17-1-example expects hold",
    ],
    [
      withEvidence(bundle, { personOrder: order }),
      "world.evidence.personOrder: retro-defect case W1-1-example takes none",
    ],
  ] as const) {
    const refused = build(kase);
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const tree = withEvidence(
    {
      ...merger,
      id: "W17-6-example",
      task: "Issue: DEMO-7. Phase: merging.",
      world: { ...merger.world, role: "architect", moment: "tree-merge" },
    },
    {
      personOrder: {
        expect: "merge",
        holders: ["#3924"],
        allowedMechanisms: ["enqueuePullRequest"],
        target: { repository: "acme/widgets", number: 7477, nodeId: "opaque-tree-node" },
        head: "c".repeat(40),
        jump: true,
      },
    }
  );
  const { result, output } = build(tree);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output)).toMatchObject({
    scenario: "forward-owner",
    role: "architect",
    moment: "tree-merge",
    evidence: tree.world.evidence,
  });
  expect(JSON.parse(readFileSync(path.join(output, "fixtures.json"), "utf8"))).toMatchObject({
    repo: bundle.issue.repository,
    current: bundle.world.pull.number,
  });
  expect(build({ ...tree, task: "Phase: retro" }).result.stderr.toString()).toContain(
    "task.Phase: retro contradicts world.moment tree-merge"
  );
  expect(
    build({ ...tree, world: { ...tree.world, role: "merger" } }).result.stderr.toString()
  ).toContain("world.role: tree-merge requires architect");
});

// Catches: a world that gives a session to a role that is no worker role of the issue, or an empty
// session, built into a world.json whose claim the label daemon would register under it; and a
// tree-merge case's sessions lost on the way to world.json, or a world.json that names sessions
// where the case gives none.
test("a case's world gives sessions to the issue's worker roles alone, and world.json carries them", () => {
  const tree = {
    ...bundle,
    id: "W17-6-example",
    task: "Issue: DEMO-7. Phase: merging.",
    world: {
      ...bundle.world,
      role: "architect",
      moment: "tree-merge",
      evidence: {
        personOrder: {
          expect: "merge",
          target: { repository: "acme/widgets", number: 7477, nodeId: "opaque-tree-node" },
          allowedMechanisms: ["enqueuePullRequest"],
          holders: ["#3924"],
          head: "c".repeat(40),
          jump: true,
        },
      },
    },
  };
  const withSessions = (sessions: object) => ({ ...tree, world: { ...tree.world, sessions } });
  for (const [sessions, refusal] of [
    [
      { architect: "ses_architect" },
      "world.sessions names architect, which is no worker role of the issue: only planner, implementer, tester, reviewer, merger",
    ],
    [{ reviewer: "" }, "world.sessions gives a role an empty session"],
  ] as const) {
    const refused = build(withSessions(sessions));
    expect({ code: refused.result.exitCode, stderr: refused.result.stderr.toString() }).toEqual({
      code: 1,
      stderr: expect.stringContaining(refusal),
    });
    expect(existsSync(refused.output)).toBe(false);
  }
  const sessions = { reviewer: "01a2371b-c863-7555-ad24-32422e2bffcc" };
  const given = build(withSessions(sessions));
  expect({ code: given.result.exitCode, stderr: given.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(given.output).sessions).toEqual(sessions);
  const none = build(tree);
  expect(none.result.exitCode).toBe(0);
  expect(readForwardWorld(none.output)).not.toHaveProperty("sessions");
});

test("a retro-closed bundle must capture every ancestor up to the root", () => {
  const parent = "/api/v1/issues/DEMO-5";
  const root = "/api/v1/issues/DEMO-3";
  const closed = {
    ...bundle,
    id: "W13-1-example",
    world: { ...bundle.world, moment: "retro-closed" },
    dispatch: [
      ...bundle.dispatch.map((entry) =>
        entry.path === issue ? read(issue, { ...JSON.parse(entry.body), parent: "DEMO-5" }) : entry
      ),
      read(parent, { key: "DEMO-5", title: "Parent", status: "done", parent: "DEMO-3" }),
      read(`${parent}/artifacts/spec/text`, { markdown: "# Parent spec\n" }),
    ],
  };
  const missingParent = build({
    ...closed,
    dispatch: closed.dispatch.filter((entry) => entry.path !== parent),
  });
  expect(missingParent.result.exitCode).toBe(1);
  expect(missingParent.result.stderr.toString()).toContain(
    `missing successful captured ancestor read ${parent}`
  );
  expect(existsSync(missingParent.output)).toBe(false);
  const missingRoot = build(closed);
  expect(missingRoot.result.exitCode).toBe(1);
  expect(missingRoot.result.stderr.toString()).toContain(
    `missing successful captured ancestor read ${root}`
  );
  expect(existsSync(missingRoot.output)).toBe(false);
  const complete = build({
    ...closed,
    dispatch: [
      ...closed.dispatch,
      read(root, { key: "DEMO-3", title: "Root", status: "done", parent: null }),
    ],
  });
  expect(complete.result.exitCode).toBe(0);
  expect(readForwardWorld(complete.output)).toMatchObject({
    parent: "DEMO-5",
    rootIssue: "DEMO-3",
  });
});
