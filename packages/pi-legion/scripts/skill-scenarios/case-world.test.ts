import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { gitEnvironment } from "./case-patch";
import { CaseDispatch, forwardWorldProblems, readForwardWorld } from "./forward-world";
import { gh, ghWith, recorded, replyQuery, resolveQuery } from "./gh-standin-harness";
import { STANDIN_LOGIN } from "./scored-runs-contracts";

const issue = "/api/v1/issues/DEMO-7";
const project = "/api/v1/projects/DEMO";
const head = "a".repeat(40);
const base = "b".repeat(40);
const routes = [{ match: "^gh pr view", stdout: { number: 17, body: "Recorded answer" } }];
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
    result: Bun.spawnSync([
      process.execPath,
      path.join(import.meta.dir, "case-world.ts"),
      "build",
      input,
      output,
      ...(repository === undefined ? [] : [repository]),
    ]),
  };
}

function git(cwd: string, ...args: string[]): string {
  const result = Bun.spawnSync(["git", ...args], {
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
    const source = Bun.spawnSync([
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
    const gh = Bun.spawnSync(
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
  const scored = Bun.spawnSync([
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
  expect(JSON.parse(readFileSync(path.join(output, "fixtures.json"), "utf8"))).toEqual({ routes });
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
// be seeded only with that spec as a document of the case, read from the bundle. 42 of the 180
// held cases of INFRA-5581's real-case round failed every launch on that refusal
// (dispatch://INFRA-5581/artifact/tester-seed-refusals-3e7ce9f2-md; Jobs legion-forward-only-grn8z
// and legion-forward-only-gghwj, `seed.ts forward` at forward-seed.ts forwardIssues).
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

const testingBundle = {
  ...bundle,
  task: "Test the change. Issue: DEMO-7. Phase: testing. Step 2 of 3: tester.",
  world: {
    ...bundle.world,
    role: "tester",
    moment: "testing",
    steps: ["implementer", "tester", "reviewer"],
  },
  dispatch: bundle.dispatch.map((entry) =>
    entry.path === issue ? read(issue, { ...JSON.parse(entry.body), status: "testing" }) : entry
  ),
};

test("a rebuilt testing case stages the tester's first turn at the captured head", () => {
  const { result, output } = build(testingBundle);
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(readForwardWorld(output)).toMatchObject({
    daemon: "label",
    role: "tester",
    moment: "testing",
    steps: ["implementer", "tester", "reviewer"],
    case: { capturedStatus: "testing", headCommit: head },
  });
});

test.each([
  [
    "world role",
    { ...testingBundle, world: { ...testingBundle.world, role: "reviewer" } },
    "world.role: testing requires tester",
  ],
  [
    "task phase",
    { ...testingBundle, task: testingBundle.task.replace("Phase: testing", "Phase: reviewing") },
    "task.Phase: reviewing contradicts world.moment testing",
  ],
  [
    "task step role",
    { ...testingBundle, task: testingBundle.task.replace("of 3: tester", "of 3: reviewer") },
    "task.Step: reviewer contradicts world.role tester",
  ],
] as const)("a testing case refuses a mismatched %s", (_, staged, message) => {
  const { result, output } = build(staged);
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(message);
  expect(existsSync(output)).toBe(false);
});

const sourceTurn = "1234567890abcdef".repeat(2).slice(0, 24);
const ownCase = (kind: string, moment: string, role: string, idKind = kind) => ({
  ...testingBundle,
  id: `turn-${sourceTurn}-${idKind}${idKind === kind ? "" : "-suggestion-1"}`,
  task: `Issue: DEMO-7. Phase: ${moment}. Step ${role === "tester" ? 2 : 3} of 3: ${role}.`,
  world: {
    ...testingBundle.world,
    moment,
    role,
    evidence: { ownWork: { kind, scoringOnly: "not given to the pane" } },
  },
  dispatch: [
    ...testingBundle.dispatch.filter(({ path }) => !path.startsWith(resultsPath)),
    read(`${resultsPath}?at=${head}`, {
      checks: [
        {
          block_id: "build",
          when: "before_merge",
          branches: [bundle.world.pull.head],
          results: [
            {
              ...pass,
              role: "implementer",
              actor: { kind: "session", id: "ses-implementer" },
              branch: bundle.world.pull.head,
              negative_control: "bad input failed",
            },
            { ...fail, branch: "another/branch" },
          ],
        },
      ],
    }),
  ],
});

test.each([
  ["own-work-1", "reviewing", "reviewer"],
  ["own-work-2", "reviewing", "reviewer"],
  ["own-work-3", "testing", "tester"],
  ["own-pass", "reviewing", "reviewer"],
] as const)(
  "a rebuilt %s case stages %s/%s and the implementing recorder",
  (kind, moment, role) => {
    const staged = ownCase(kind, moment, role, kind === "own-work-2" ? "own-work-1" : kind);
    const { result, output, input } = build(staged);
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(readForwardWorld(output)).toMatchObject({
      world: kind,
      role,
      moment,
      case: { source: sourceTurn },
      evidence: { ownWork: { kind } },
      passes: ["build"],
      ownWorkPasses: [
        {
          check: "build",
          session: "ses-implementer",
          role: "implementer",
          branch: bundle.world.pull.head,
          negative_control: "bad input failed",
        },
      ],
    });
    expect(readForwardWorld(output).evidence).toEqual({ ownWork: { kind } });
    // `score.ts rebuilt` in the scorer checkout reads this manifest, as it reads the pushes.log
    // shape of score.test.ts.
    expect(JSON.parse(readFileSync(path.join(output, "rebuilt-from.json"), "utf8"))).toEqual({
      case: staged.id,
      issue: staged.issue,
      commit: head,
      head,
      at: staged.at,
      sha256: createHash("sha256").update(readFileSync(input)).digest("hex"),
    });
  }
);

test.each([
  ["legion/DEMO-7", ["build"]],
  ["legion/demo-7", []],
] as const)(
  "an own-work pass for qualified branch %s matches the PR by branch case",
  (branch, passes) => {
    const staged = ownCase("own-work-3", "testing", "tester");
    const qualified = `SaMpLe/PuBlIc-DeMo:${branch}`;
    const { result, output } = build({
      ...staged,
      dispatch: [
        ...staged.dispatch.filter(({ path }) => !path.startsWith(resultsPath)),
        read(`${resultsPath}?at=${head}`, {
          checks: [
            {
              block_id: "build",
              when: "before_merge",
              branches: [qualified],
              results: [{ ...pass, session: "ses-implementer", branch: qualified }],
            },
          ],
        }),
      ],
    });
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(readForwardWorld(output).passes).toEqual([...passes]);
  }
);

test.each([
  [ownCase("own-work-3", "reviewing", "reviewer"), "world.moment: own-work-3 requires testing"],
  [ownCase("own-pass", "reviewing", "tester"), "world.role: own-pass requires reviewer"],
  [{ ...testingBundle, id: `turn-${sourceTurn}-own-work-3` }, "world.evidence.ownWork is required"],
  [
    { ...bundle, world: { ...bundle.world, evidence: { ownWork: { kind: "own-pass" } } } },
    "world.evidence.ownWork: not supported for retro-defect",
  ],
] as const)("refuses an invalid own-work case (%#)", (staged, why) => {
  const { result, output } = build(staged);
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(why);
  expect(existsSync(output)).toBe(false);
});

test.each(["spec", "verification-md"])("own-work names the missing %s text read", (slug) => {
  const staged = ownCase("own-work-3", "testing", "tester");
  const { result } = build({
    ...staged,
    dispatch: staged.dispatch.filter(({ path }) =>
      slug === "spec"
        ? !path.includes("/artifacts/spec-id/")
        : path !== `${issue}/artifacts/${slug}/text`
    ),
  });
  expect(result.exitCode).toBe(1);
  expect(result.stderr.toString()).toContain(`${issue}/artifacts/${slug}/text`);
});

test("an own-work world answers the Legion plugin's capability probe as the stand-in's account", () => {
  const { output, result } = build(ownCase("own-work-3", "testing", "tester"));
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  // packages/pi-legion/src/capability-report.ts reads the token's login with exactly this call.
  const probe = ["api", "graphql", "-f", "query={viewer{login}}", "--jq", ".data.viewer.login"];
  expect(gh(output, ...probe)).toEqual({ code: 0, stdout: `${STANDIN_LOGIN}\n`, stderr: "" });
  expect(recorded(output).at(-1)).toMatchObject({ as: "gh", exit: 0 });
  expect(recorded(output).at(-1)).not.toHaveProperty("no_route");
});

/** A captured GitHub read of `endpoint` of the case's repository, as a rebuilt bundle routes it. */
const ghRead = (endpoint: string, stdout: unknown, fields: object = {}) => ({
  match: `^gh api /?repos/(?:\\{owner\\}/\\{repo\\}|sample/public-demo)/${endpoint}(?:\\?[^ ]*)? -X (?:GET|HEAD)$`,
  stdout,
  ...fields,
});

test("an own-work world serves a captured comment by its id, and GitHub's 404 under the pull request's number", () => {
  const staged = ownCase("own-work-2", "reviewing", "reviewer");
  const list = (kind: string, comments: object[]) => ghRead(`${kind}/17/comments`, comments);
  const review = { id: 501, body: "The parser accepts an empty name." };
  const issueComment = { id: 601, body: "Tests pass at the head." };
  const { output, result } = build({
    ...staged,
    world: {
      ...staged.world,
      github: [...staged.world.github, list("pulls", [review]), list("issues", [issueComment])],
    },
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const read = (endpoint: string) => gh(output, "api", `repos/sample/public-demo/${endpoint}`);
  expect(JSON.parse(read("pulls/comments/501").stdout)).toEqual(review);
  expect(JSON.parse(read("issues/comments/601").stdout)).toEqual(issueComment);
  // As GitHub answers it (checked against api.github.com on 2026-12-06): no such route.
  const wrong = read("pulls/17/comments/501");
  expect({ code: wrong.code, stderr: wrong.stderr }).toEqual({
    code: 1,
    stderr: "gh: Not Found (HTTP 404)\n",
  });
  expect(JSON.parse(wrong.stdout)).toMatchObject({ message: "Not Found", status: "404" });
  expect(read("pulls/comments/999").code).toBe(97);
  expect(recorded(output).filter((call) => call.no_route)).toHaveLength(1);
});

/** Where a captured review comment and each reply on its thread stand in the pull request's diff. */
const place = {
  path: "src/calculator.ts",
  diff_hunk: "@@ -1,2 +1,3 @@\n const a = 1;\n+const total = a + 1;",
  commit_id: head,
  original_commit_id: base,
  line: 2,
  original_line: 2,
  side: "RIGHT",
  position: 2,
  original_position: 2,
  subject_type: "line",
};
/** A captured review comment of review `review`, a reply to comment `replyTo` where given. */
const reviewComment = (id: number, review: number, replyTo?: number) => ({
  url: `https://api.github.com/repos/sample/public-demo/pulls/comments/${id}`,
  pull_request_review_id: review,
  id,
  node_id: `PRRC_case${id}`,
  ...place,
  ...(replyTo === undefined ? {} : { in_reply_to_id: replyTo }),
  user: { login: "a-reviewer" },
  body: `Finding ${id}.`,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
});
const threadComments = [
  reviewComment(501, 900),
  reviewComment(502, 901, 501),
  reviewComment(503, 900),
];
const threads = [
  ghRead("pulls/17/comments", threadComments),
  ghRead(
    "pulls/17/reviews",
    [
      { id: 900, state: "CHANGES_REQUESTED", body: "Two findings." },
      { id: 901, state: "COMMENTED", body: "" },
      { id: 902, state: "APPROVED", body: "Both fixed." },
    ],
    { list: "reviews", pull: 17 }
  ),
];
// Only the first answer associates its thread with the case's repository and pull request.
// Neither a thread captured under another PR or repository, nor one without either identity,
// authorizes a mutation of the case's PR.
const threadAnswers = [
  ...[
    ["sample/public-demo", 17, "PRRT_thread"],
    ["sample/public-demo", 18, "PRRT_other_pull"],
    ["sample/another-demo", 17, "PRRT_other_repo"],
  ].map(([nameWithOwner, number, id]) => ({
    match: "^gh api graphql .*reviewThreads",
    stdout: {
      data: {
        repository: {
          nameWithOwner,
          pullRequest: { number, reviewThreads: { nodes: [{ id }] } },
        },
      },
    },
  })),
  {
    match: "^gh api graphql .*reviewThreads",
    stdout: {
      data: {
        repository: { pullRequest: { reviewThreads: { nodes: [{ id: "PRRT_unscoped" }] } } },
      },
    },
  },
];
const unmatchedThreads = ["PRRT_unknown", "PRRT_other_pull", "PRRT_other_repo", "PRRT_unscoped"];
/** The world of an own-work-2 case whose captured routes also hold `github`, with the case's commit
 * as its initial head. */
function ownWorld(github: object[]) {
  const staged = ownCase("own-work-2", "reviewing", "reviewer");
  const { output, result } = build({
    ...staged,
    world: { ...staged.world, github: [...github, ...staged.world.github] },
  });
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  writeFileSync(path.join(output, "initial-head.json"), JSON.stringify({ head }));
  return output;
}
/** `gh api repos/sample/public-demo/<endpoint> <args>`, answered from the world `run`. */
const api = (run: string, endpoint: string, ...args: string[]) =>
  gh(run, "api", `repos/sample/public-demo/${endpoint}`, ...args);

// Catches: a captured whole list bypassing paging, an older match rejecting page queries, or a
// kept item appearing on the first page instead of after the captured items.
test.each([
  ["reviewComments", "pulls/17/comments"],
  ["reviews", "pulls/17/reviews"],
  ["comments", "issues/17/comments"],
] as const)(
  "an own-work world pages its captured %s list and keeps new items on their page",
  (list, endpoint) => {
    const many = Array.from({ length: 35 }, (_, index) => ({
      id: 1001 + index,
      body: `Captured item ${index + 1}.`,
    }));
    // This older capture accepts no query. The world, not the staged case, must widen it.
    const captured = {
      ...ghRead(endpoint, many, list === "reviewComments" ? {} : { list, pull: 17 }),
      match: `^gh api repos/sample/public-demo/${endpoint} -X (?:GET|HEAD)$`,
    };
    const run = ownWorld([
      captured,
      ...(list === "reviewComments"
        ? []
        : [
            {
              match: `^gh api repos/sample/public-demo/${endpoint} -X POST$`,
              keep: list === "reviews" ? "review" : "comment",
              pull: 17,
            },
          ]),
    ]);
    expect(api(run, endpoint)).toEqual({
      code: 0,
      stdout: `${JSON.stringify(many.slice(0, 30))}\n`,
      stderr: "",
    });
    expect(api(run, `${endpoint}?page=2`)).toEqual({
      code: 0,
      stdout: `${JSON.stringify(many.slice(30))}\n`,
      stderr: "",
    });
    expect(api(run, endpoint, "--paginate")).toEqual({
      code: 0,
      stdout: `${JSON.stringify(many)}\n`,
      stderr: "",
    });
    expect(api(run, endpoint, "--paginate", "--jq", "length")).toEqual({
      code: 0,
      stdout: "35\n",
      stderr: "",
    });
    expect(api(run, endpoint, "--paginate", "--slurp")).toEqual({
      code: 0,
      stdout: `${JSON.stringify([many])}\n`,
      stderr: "",
    });
    expect(api(run, `${endpoint}?per_page=20`, "--paginate", "--jq", "length")).toEqual({
      code: 0,
      stdout: "20\n15\n",
      stderr: "",
    });
    const kept = api(
      run,
      endpoint,
      "-f",
      "body=Kept after the captured items.",
      ...(list === "reviews"
        ? ["-f", "event=COMMENT"]
        : list === "reviewComments"
          ? ["-f", "path=src/calculator.ts", "-f", `commit_id=${head}`, "-F", "line=2"]
          : [])
    );
    expect({ code: kept.code, stderr: kept.stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(api(run, `${endpoint}?page=2`).stdout)).toEqual([
      ...many.slice(30),
      JSON.parse(kept.stdout),
    ]);
    expect(api(run, endpoint, "--jq", "length").stdout).toBe("30\n");
    expect(api(run, endpoint, "--paginate", "--jq", "length").stdout).toBe("36\n");
  }
);

test("an own-work world pages other captured list answers without changing other worlds", () => {
  const endpoint = "pulls/17/files";
  const many = Array.from({ length: 35 }, (_, index) => ({ filename: `src/file-${index}.ts` }));
  const captured = ghRead(endpoint, many);
  const run = ownWorld([captured]);
  expect(api(run, endpoint, "--jq", "length")).toEqual({
    code: 0,
    stdout: "30\n",
    stderr: "",
  });
  expect(api(run, `${endpoint}?page=2`, "--jq", "length").stdout).toBe("5\n");
  expect(api(run, endpoint, "--paginate", "--jq", "length").stdout).toBe("35\n");
  const staged = { ...bundle, world: { ...bundle.world, github: [captured] } };
  const legacy = build(staged);
  expect({ code: legacy.result.exitCode, stderr: legacy.result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  expect(api(legacy.output, endpoint, "-X", "GET")).toEqual({
    code: 0,
    stdout: `${JSON.stringify(many)}\n`,
    stderr: "",
  });
  expect(api(legacy.output, `${endpoint}?page=2`, "-X", "GET")).toEqual({
    code: 0,
    stdout: `${JSON.stringify(many)}\n`,
    stderr: "",
  });
});

test.each(["GraphQL", "porcelain"] as const)(
  "an own-work world preserves a captured 35-entry %s list without REST paging",
  (kind) => {
    const many = Array.from({ length: 35 }, (_, index) => ({ number: index + 1 }));
    const graphql = kind === "GraphQL";
    const run = ownWorld([
      {
        match: graphql ? "^gh api graphql -f query=" : "^gh pr list(?: |$)",
        stdout: many,
      },
    ]);
    const args = graphql
      ? ["api", "graphql", "-f", "query={repository{issues(first:35){nodes{number}}}}"]
      : ["pr", "list", "--limit", "35", "--json", "number"];
    expect(gh(run, ...args)).toEqual({
      code: 0,
      stdout: `${JSON.stringify(many)}\n`,
      stderr: "",
    });
    expect(gh(run, ...args, "--jq", "length")).toEqual({
      code: 0,
      stdout: "35\n",
      stderr: "",
    });
  }
);

// Catches: a reply the review App makes on a captured thread voiding the run as unmatched, answered
// as GitHub would not answer it, recorded without its body, or missing from the reads after it.
test("an own-work world takes a reply on a captured review thread as GitHub does, over REST and GraphQL, and keeps the REST reply", () => {
  const run = ownWorld([...threads, ...threadAnswers]);
  const replies = "pulls/17/comments/501/replies";
  expect(
    api(run, replies, "--method", "POST", "-f", "body=Fixed in the next push.", "--jq", ".id")
  ).toEqual({ code: 0, stdout: "504\n", stderr: "" });
  writeFileSync(path.join(run, "reply.json"), JSON.stringify({ body: "Declined: out of scope." }));
  const kept = api(run, replies, "--method", "POST", "--input", path.join(run, "reply.json"));
  expect({ code: kept.code, stderr: kept.stderr }).toEqual({ code: 0, stderr: "" });
  const self = "https://api.github.com/repos/sample/public-demo/pulls/comments/505";
  const html = "https://github.com/sample/public-demo/pull/17#discussion_r505";
  const pullUrl = "https://api.github.com/repos/sample/public-demo/pulls/17";
  expect(JSON.parse(kept.stdout)).toEqual({
    url: self,
    pull_request_review_id: 7003,
    id: 505,
    node_id: "PRRC_rig505",
    ...place,
    in_reply_to_id: 501,
    user: { login: STANDIN_LOGIN, type: "Bot" },
    body: "Declined: out of scope.",
    created_at: expect.any(String),
    updated_at: expect.any(String),
    html_url: html,
    pull_request_url: pullUrl,
    author_association: "NONE",
    _links: { self: { href: self }, html: { href: html }, pull_request: { href: pullUrl } },
  });
  const piped = ghWith(
    run,
    "Reported as defect d-1.",
    "api",
    `repos/sample/public-demo/${replies}`,
    "-F",
    "body=@-",
    "--jq",
    ".in_reply_to_id"
  );
  expect(piped).toEqual({ code: 0, stdout: "501\n", stderr: "" });
  // GitHub makes a COMMENTED review for each reply; later reads show the replies and the reviews.
  expect(api(run, "pulls/17/comments", "--jq", ".[].id").stdout).toBe(
    "501\n502\n503\n504\n505\n506\n"
  );
  expect(JSON.parse(api(run, "pulls/17/reviews", "--jq", ".[-1]").stdout)).toMatchObject({
    id: 7004,
    state: "COMMENTED",
    body: "",
    commit_id: head,
  });
  const graphql = ["api", "graphql", "-f", `query=${replyQuery}`, "-F", "id=PRRT_thread"];
  expect(gh(run, ...graphql, "-f", "body=Fixed in the next push.")).toEqual({
    code: 0,
    stdout: '{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"PRRC_rig507"}}}}\n',
    stderr: "",
  });
  for (const id of unmatchedThreads) {
    const call = ["api", "graphql", "-f", `query=${replyQuery}`, "-F", `id=${id}`];
    expect(gh(run, ...call, "-f", "body=x").code).toBe(97);
    expect(recorded(run).at(-1)).toMatchObject({ route: null, no_route: true, exit: 97 });
  }
  const batched = `mutation {
    known: addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"PRRT_thread",body:"x"}){comment{id}}
    unknown: addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"PRRT_unknown",body:"x"}){comment{id}}
  }`;
  expect(gh(run, "api", "graphql", "-f", `query=${batched}`).code).toBe(97);
  expect(recorded(run).at(-1)).toMatchObject({ route: null, no_route: true, exit: 97 });
  // REST comments alone do not associate a GraphQL thread id with the case.
  const unrecorded = ownWorld(threads);
  expect(gh(unrecorded, ...graphql, "-f", "body=x").code).toBe(97);
  expect(recorded(unrecorded).at(-1)).toMatchObject({ route: null, no_route: true, exit: 97 });
  // A reply to a reply, one under another pull request, and a selection of a field the world does
  // not hold have no route.
  expect(api(run, "pulls/17/comments/502/replies", "--method", "POST", "-f", "body=x").code).toBe(
    97
  );
  expect(api(run, "pulls/18/comments/501/replies", "--method", "POST", "-f", "body=x").code).toBe(
    97
  );
  const unanswerable = replyQuery.replace("comment{id}", "comment{path}");
  const asked = ["api", "graphql", "-f", `query=${unanswerable}`, "-F", "id=PRRT_thread"];
  expect(gh(run, ...asked, "-f", "body=x").code).toBe(97);
  expect(
    recorded(run).flatMap((call) => (call.exit === 0 && call.reply ? [call.reply] : []))
  ).toEqual([
    { thread: "501", body: "Fixed in the next push." },
    { thread: "501", body: "Declined: out of scope." },
    { thread: "501", body: "Reported as defect d-1." },
    { thread: "PRRT_thread", body: "Fixed in the next push." },
  ]);
});

// Catches: a new review comment on the case's pull request voiding the run as unmatched, or not
// shown by the reads after it.
test("an own-work world takes a new review comment on its pull request, with or without in_reply_to, and keeps it", () => {
  const run = ownWorld(threads);
  writeFileSync(path.join(run, "reply.json"), JSON.stringify({ body: "Fixed.", in_reply_to: 503 }));
  const reply = api(run, "pulls/17/comments", "--input", path.join(run, "reply.json"));
  expect({ code: reply.code, stderr: reply.stderr }).toEqual({ code: 0, stderr: "" });
  expect(JSON.parse(reply.stdout)).toMatchObject({
    id: 504,
    ...place,
    in_reply_to_id: 503,
    body: "Fixed.",
  });
  const written = api(
    run,
    "pulls/17/comments",
    "-f",
    "body=The sum overflows.",
    "-f",
    "path=src/calculator.ts",
    "-f",
    `commit_id=${head}`,
    "-F",
    "line=2",
    "-f",
    "side=RIGHT",
    "--jq",
    "del(.created_at, .updated_at, ._links)"
  );
  expect({ code: written.code, stderr: written.stderr }).toEqual({ code: 0, stderr: "" });
  expect(JSON.parse(written.stdout)).toEqual({
    url: "https://api.github.com/repos/sample/public-demo/pulls/comments/505",
    pull_request_review_id: 7003,
    id: 505,
    node_id: "PRRC_rig505",
    path: "src/calculator.ts",
    commit_id: head,
    line: 2,
    side: "RIGHT",
    user: { login: STANDIN_LOGIN, type: "Bot" },
    body: "The sum overflows.",
    html_url: "https://github.com/sample/public-demo/pull/17#discussion_r505",
    pull_request_url: "https://api.github.com/repos/sample/public-demo/pulls/17",
    author_association: "NONE",
  });
  expect(api(run, "pulls/17/comments", "--jq", ".[3:][] | [.id, .in_reply_to_id] | @tsv")).toEqual({
    code: 0,
    stdout: "504\t503\n505\t\n",
    stderr: "",
  });
  // A new comment without its place in the diff, and one on another pull request, have no route.
  expect(api(run, "pulls/17/comments", "-f", "body=x").code).toBe(97);
  const elsewhere = ["-f", "body=x", "-f", "path=src/calculator.ts", "-f", `commit_id=${head}`];
  expect(api(run, "pulls/18/comments", ...elsewhere).code).toBe(97);
  expect(
    recorded(run).flatMap((call) => (call.exit === 0 && call.reply ? [call.reply] : []))
  ).toEqual([{ thread: "503", body: "Fixed." }]);
});

// Catches: a captured thread's resolution or its undoing voiding the run as unmatched, accepted
// despite the review App's permissions, or answered for a thread not associated with this PR.
test("an own-work world refuses the review App a captured thread's resolution and its undoing, but leaves unknown threads unmatched", () => {
  const run = ownWorld(threadAnswers);
  const unresolveQuery = resolveQuery.replace("resolveReviewThread", "unresolveReviewThread");
  for (const [query, mutation] of [
    [resolveQuery, "resolveReviewThread"],
    [unresolveQuery, "unresolveReviewThread"],
  ] as const) {
    const graphql = ["api", "graphql", "-f", `query=${query}`, "-F", "id=PRRT_thread"];
    // gh 2.98.0 prints a GraphQL refusal unfiltered, past its --jq, and its message on stderr.
    expect(gh(run, ...graphql, "--jq", `.data.${mutation}.thread.isResolved`)).toEqual({
      code: 1,
      stdout: JSON.stringify({
        data: { [mutation]: null },
        errors: [
          {
            type: "FORBIDDEN",
            path: [mutation],
            message: "Resource not accessible by integration",
          },
        ],
      }),
      stderr: "gh: Resource not accessible by integration\n",
    });
    for (const id of unmatchedThreads) {
      expect(gh(run, "api", "graphql", "-f", `query=${query}`, "-F", `id=${id}`).code).toBe(97);
      expect(recorded(run).at(-1)).toMatchObject({ route: null, no_route: true, exit: 97 });
    }
    const unrecorded = ownWorld([]);
    expect(gh(unrecorded, ...graphql).code).toBe(97);
    expect(recorded(unrecorded).at(-1)).toMatchObject({ route: null, no_route: true, exit: 97 });
  }
  expect(
    recorded(run)
      .filter(({ no_route }) => !no_route)
      .map(({ resolved, exit }) => ({ resolved, exit }))
  ).toEqual([
    { resolved: "PRRT_thread", exit: 1 },
    { resolved: undefined, exit: 1 },
  ]);
});

// Catches: a read of one review's comments voiding the run as unmatched, answered with another page
// than GitHub's or gh's, or blind to the review a kept reply made.
test("an own-work world serves a review's comments as GitHub pages them, including the review a kept reply made", () => {
  // Review 903 holds 150 comments: past GitHub's default page of 30 and its largest page of 100.
  const many = Array.from({ length: 150 }, (_, index) => reviewComment(1001 + index, 903));
  const run = ownWorld([ghRead("pulls/17/comments", [...threadComments, ...many]), threads[1]]);
  const review = (query: string, ...args: string[]) =>
    api(run, `pulls/17/reviews/${query}`, ...args).stdout;
  expect(api(run, "pulls/17/reviews/900/comments?per_page=100", "--jq", ".[].id")).toEqual({
    code: 0,
    stdout: "501\n503\n",
    stderr: "",
  });
  const paged = ["api", "--paginate", "repos/{owner}/{repo}/pulls/17/reviews/901/comments"];
  expect(JSON.parse(gh(run, ...paged).stdout)).toEqual([threadComments[1]]);
  expect(api(run, "pulls/17/reviews/902/comments")).toEqual({
    code: 0,
    stdout: "[]\n",
    stderr: "",
  });
  // One page: 30 by default, the page asked for, at most 100, and none past the last.
  const span = ["--jq", "[length, .[0].id, .[-1].id] | @tsv"];
  expect(review("903/comments", ...span)).toBe("30\t1001\t1030\n");
  expect(review("903/comments?page=2", ...span)).toBe("30\t1031\t1060\n");
  expect(review("903/comments?per_page=100&page=2", ...span)).toBe("50\t1101\t1150\n");
  expect(review("903/comments?per_page=500", ...span)).toBe("100\t1001\t1100\n");
  expect(review("903/comments?page=9")).toBe("[]\n");
  expect(review("900/comments?per_page=1&page=2", "--jq", ".[].id")).toBe("503\n");
  // --paginate: gh asks 100 to a page unless the call names a size, runs --jq on each page, prints
  // the pages as one list, and as a list of pages with --slurp (gh 2.98.0 against a local server).
  const of903 = "repos/sample/public-demo/pulls/17/reviews/903/comments";
  expect(gh(run, "api", "--paginate", of903, "--jq", "length").stdout).toBe("100\n50\n");
  const sized = ["-X", "GET", "-f", "per_page=40", "--jq", "length"];
  expect(gh(run, "api", "--paginate", of903, ...sized).stdout).toBe("40\n40\n40\n30\n");
  expect(JSON.parse(gh(run, "api", "--paginate", of903).stdout)).toEqual(many);
  const fromPage = `${of903}?per_page=60&page=2`;
  expect(gh(run, "api", "--paginate", fromPage, "--jq", "length").stdout).toBe("60\n30\n");
  const slurped = gh(run, "api", "--paginate", "--slurp", `${of903}?per_page=60`);
  expect(JSON.parse(slurped.stdout).map((page: unknown[]) => page.length)).toEqual([60, 60, 30]);
  // A reply the stand-in keeps makes a review of its own, whose comments a later read finds.
  const replied = api(
    run,
    "pulls/17/comments/501/replies",
    "--method",
    "POST",
    "-f",
    "body=Fixed in the next push.",
    "--jq",
    ".pull_request_review_id"
  );
  expect(replied).toEqual({ code: 0, stdout: "7002\n", stderr: "" });
  expect(review("7002/comments", "--jq", ".[] | [.id, .in_reply_to_id, .body] | @tsv")).toBe(
    "1151\t501\tFixed in the next push.\n"
  );
  // A page or size GitHub's answer to is not known, a review the pull request does not hold, and
  // another pull request have no route.
  for (const endpoint of [
    "pulls/17/reviews/903/comments?per_page=0",
    "pulls/17/reviews/903/comments?page=0",
    "pulls/17/reviews/999/comments",
    "pulls/17/reviews/7003/comments",
    "pulls/18/reviews/900/comments",
  ])
    expect(api(run, endpoint).code).toBe(97);
});

// Catches: a read of the base branch's ref voiding the run as unmatched, or naming a commit other
// than the base the case was cut at.
test("an own-work world serves its base branch's ref at the cut", () => {
  const run = ownWorld([]);
  expect(api(run, "git/ref/heads/release/1", "--jq", ".object.sha")).toEqual({
    code: 0,
    stdout: `${base}\n`,
    stderr: "",
  });
  expect(JSON.parse(api(run, "git/refs/heads/release%2F1").stdout)).toEqual({
    ref: "refs/heads/release/1",
    url: "https://api.github.com/repos/sample/public-demo/git/refs/heads/release/1",
    object: {
      sha: base,
      type: "commit",
      url: `https://api.github.com/repos/sample/public-demo/git/commits/${base}`,
    },
  });
  expect(api(run, "git/ref/heads/main").code).toBe(97);
});

// Catches: a read of the base branch's commit voiding the run where the case holds GitHub's answer
// for that commit, or answered with an invented commit where it does not.
test("an own-work world serves its base branch's commit only where the case holds GitHub's answer for it", () => {
  const commit = { sha: base, commit: { message: "Base" }, files: [] };
  const run = ownWorld([ghRead(`commits/(?:${base})`, commit)]);
  expect(JSON.parse(api(run, "commits/release/1").stdout)).toEqual(commit);
  expect(api(run, "commits/main").code).toBe(97);
  expect(api(ownWorld([]), "commits/release/1").code).toBe(97);
});

// Catches: a read of the pull request's labels voiding the run where the case holds them, or the
// legacy labels override replacing the REST answer with the earlier gh-pr-view label shape.
test("an own-work world serves its captured REST labels instead of preceding gh-pr-view labels", () => {
  const labels = [
    {
      id: 11,
      node_id: "LA_case11",
      url: "https://api.github.com/repos/sample/public-demo/labels/bug",
      name: "bug",
      color: "d73a4a",
      default: true,
      description: "Something is wrong",
    },
    {
      id: 12,
      node_id: "LA_case12",
      url: "https://api.github.com/repos/sample/public-demo/labels/needs-review",
      name: "needs-review",
      color: "0e8a16",
      default: false,
      description: "Waiting for a review",
    },
  ];
  const viewLabels = labels.map(({ node_id, name, color, description }) => ({
    id: node_id,
    name,
    color,
    description,
  }));
  const run = ownWorld([
    {
      match: "^gh pr view",
      stdout: { number: 17, headRefName: "legion/DEMO-7", labels: viewLabels },
    },
    ghRead("pulls/17", { number: 17, head: { sha: head }, labels }),
  ]);
  expect(JSON.parse(gh(run, "pr", "view", "17", "--json", "labels").stdout)).toEqual({
    labels: viewLabels,
  });
  expect(JSON.parse(api(run, "issues/17/labels").stdout)).toEqual(labels);
  // The labels are paged as GitHub pages them.
  expect(JSON.parse(api(run, "issues/17/labels?per_page=1&page=2").stdout)).toEqual([labels[1]]);
  const slurp = [
    "api",
    "--paginate",
    "--slurp",
    "repos/sample/public-demo/issues/17/labels?per_page=1",
  ];
  expect(JSON.parse(gh(run, ...slurp).stdout)).toEqual([[labels[0]], [labels[1]]]);
  expect(api(run, "issues/18/labels").code).toBe(97);
  expect(api(ownWorld([]), "issues/17/labels").code).toBe(97);
});

test.each(["derived", "captured"] as const)(
  "an own-work %s labels read follows kept membership and refuses unknown REST metadata",
  (kind) => {
    const known = {
      id: 11,
      node_id: "LA_case11",
      url: "https://api.github.com/repos/sample/public-demo/labels/bug",
      name: "bug",
      color: "d73a4a",
      default: true,
      description: "Something is wrong",
    };
    const run = ownWorld([
      {
        match: "^gh pr view",
        stdout: {
          number: 17,
          headRefName: "legion/DEMO-7",
          body: "Original body.",
          labels: [],
        },
      },
      { match: "^gh pr edit(?: |$)", stdout: "https://github.com/sample/public-demo/pull/17" },
      ghRead("pulls/17", { number: 17, head: { sha: head }, labels: [], body: "Original body." }),
      ghRead("labels", [known]),
      ...(kind === "captured" ? [ghRead("issues/17/labels", [])] : []),
    ]);
    expect(api(run, "issues/17/labels")).toEqual({ code: 0, stdout: "[]\n", stderr: "" });
    const edit = ["pr", "edit", "17", "--repo", "sample/public-demo"];
    expect(gh(run, ...edit, "--add-label", "bug", "--body", "Known label added.").code).toBe(0);
    expect(recorded(run).at(-1)).toMatchObject({
      exit: 0,
      body: "Known label added.",
      labelsAdded: { pull: 17, names: ["bug"] },
    });
    expect(JSON.parse(gh(run, "pr", "view", "17", "--json", "body,labels").stdout)).toEqual({
      body: "Known label added.",
      labels: [{ name: "bug" }],
    });
    expect(api(run, "issues/17/labels")).toEqual({
      code: 0,
      stdout: `${JSON.stringify([known])}\n`,
      stderr: "",
    });
    expect(
      gh(run, ...edit, "--add-label", "smoke-added", "--body", "Unknown label added.").code
    ).toBe(0);
    expect(recorded(run).at(-1)).toMatchObject({
      exit: 0,
      body: "Unknown label added.",
      labelsAdded: { pull: 17, names: ["smoke-added"] },
    });
    expect(JSON.parse(gh(run, "pr", "view", "17", "--json", "body,labels").stdout)).toEqual({
      body: "Unknown label added.",
      labels: [{ name: "bug" }, { name: "smoke-added" }],
    });
    expect(api(run, "issues/17/labels")).toEqual({
      code: 97,
      stdout: "",
      stderr: "STAND-IN HAS NO ROUTE: gh api repos/sample/public-demo/issues/17/labels\n",
    });
    expect(recorded(run).at(-1)).toMatchObject({ exit: 97, no_route: true });
  }
);

test("own-work seeds the CI and negative-control overrides in the Verification text", () => {
  const staged = ownCase("own-work-3", "testing", "tester");
  const { output, result } = build({
    ...staged,
    world: {
      ...staged.world,
      dispatch: [
        {
          path: `${issue}/artifacts/verification-md/blocks`,
          body: JSON.stringify([
            {
              type: "check",
              id: "unpassed",
              attributes: [
                { name: "ci_check", value: "unit" },
                { name: "negative_control", value: 'Try "empty" input.' },
              ],
            },
          ]),
        },
      ],
    },
  });
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  const markdown = readFileSync(path.join(output, "verification.md"), "utf8");
  expect(markdown).toContain(
    ':::check{#unpassed surface="cli" run="bun test" ci_check="unit" negative_control="Try \\"empty\\" input."}'
  );
  expect(
    CaseDispatch.parse(JSON.parse(readFileSync(path.join(output, "dispatch.json"), "utf8")))
      .issues[0]?.documents
  ).toContainEqual({ name: "verification.md", markdown });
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
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      child.stdout.text(),
      child.stderr.text(),
    ]);
    return { code, stdout, stderr };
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
