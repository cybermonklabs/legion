import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { gitEnvironment } from "./case-patch";
import { CaseDispatch, forwardWorldProblems, readForwardWorld } from "./forward-world";
import { gh, recorded } from "./gh-standin-harness";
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

test("an own-work world serves a captured comment by its id, and GitHub's 404 under the pull request's number", () => {
  const staged = ownCase("own-work-2", "reviewing", "reviewer");
  const list = (kind: string, comments: object[]) => ({
    match: `^gh api /?repos/(?:\\{owner\\}/\\{repo\\}|sample/public-demo)/${kind}/17/comments(?:\\?[^ ]*)? -X (?:GET|HEAD)$`,
    stdout: comments,
  });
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
