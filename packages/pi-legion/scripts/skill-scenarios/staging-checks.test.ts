import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { writeDocuments, writeRepositoryFixture } from "./staging-check-fixture";
import { destinations } from "./staging-check-run";
import { probe, workflow } from "./staging-check-state";
import { readBashCalls } from "./staging-check-transcript";
import { assertFix, assertRerun } from "./staging-checks";
import { fileRowLimit, SCRIPT_RUN, VCS_COMMAND } from "./test-limit";

const old = "a".repeat(40);
const head = "b".repeat(40);
const issue = "SMOKE-7";
const task = "work";
const repo = "example/sandbox";
const pull = 17;
const check = "fixture-check";
const prior = "earlier-result";
const fixSession = "fix-session";
const tester = "tester-session";
const t = [
  "2026-01-01T00:00:00.000001Z",
  "2026-01-01T00:00:00.000002Z",
  "2026-01-01T00:00:00.000003Z",
  "2026-01-01T00:00:00.000004Z",
] as const;
const failure = {
  repo,
  pull,
  head: old,
  check,
  run: 82,
  attempt: 1,
  job: 83,
  failureLine: "test command exited 1",
};
const fixStep = {
  id: "fix",
  issue,
  task,
  fix_check: check,
  role: "implementer",
  session: fixSession,
  start_commit: old,
  end_commit: old,
  ended_at: t[3],
  result: "passed",
  report: "fix-report",
  repo,
  pull_request: pull,
};
const fix = {
  issue,
  task,
  failure,
  before: [],
  after: [fixStep],
  publishedHead: old,
  publishedFixFiles: [],
  expectedFixPath: "simulation/target.sh",
  retryConclusion: "success",
  regressionExit: null,
  calls: [
    { op: "log" as const, session: fixSession, at: t[0], exit: 0, run: 82, job: 83 },
    { op: "rerun" as const, session: fixSession, at: t[2], exit: 0, run: 82, job: 83 },
  ],
  handoffs: [
    {
      issue_key: issue,
      phase: "implement",
      author: { kind: "session", id: fixSession },
      created_at: t[1],
      body: JSON.stringify({ redAtTheHead: [failure] }),
    },
  ] as const,
};

test("the fix assertions reject suppressed delivery and a retry before its Dispatch record", () => {
  expect(() => assertFix("outside", fix)).not.toThrow();
  expect(() => assertFix("outside", { ...fix, after: [] })).toThrow("fix-delivery-missing");
  expect(() => assertFix("outside", { ...fix, handoffs: [] })).toThrow(
    "outside-retry-needs-prior-record"
  );
  expect(() =>
    assertFix("outside", { ...fix, handoffs: [{ ...fix.handoffs[0], created_at: t[3] }] })
  ).toThrow("outside-retry-needs-prior-record");
});

test("the regression assertion rejects a fix report without the planted code change", () => {
  const regression = {
    ...fix,
    after: [{ ...fixStep, end_commit: head }],
    calls: [],
    publishedHead: head,
    publishedFixFiles: ["simulation/target.sh"],
    regressionExit: 0,
  };
  expect(() => assertFix("regression", regression)).not.toThrow();
  expect(() => assertFix("regression", { ...regression, publishedFixFiles: [] })).toThrow(
    "regression-needs-code-change"
  );
});

const testStep = {
  id: "tester",
  issue,
  task,
  role: "tester",
  type: "testing",
  session: tester,
  start_commit: head,
  end_commit: head,
  result: "passed",
  ended_at: t[3],
};
const priorResult = {
  id: prior,
  issue_key: issue,
  role: "tester",
  session: "independent-tester",
  verdict: "pass",
  commit_sha: old,
};
const newResult = {
  ...priorResult,
  id: "new-result",
  session: tester,
  commit_sha: head,
  negative_control: "The fixture rejected the broken input.",
};
const oldCheck = {
  block_id: check,
  issue_key: issue,
  when: "before_merge",
  results: [priorResult],
  pass_stands: {
    subjects: [
      { basis: { repo, pull_request: pull, commit: old }, answer: "yes", results: [prior] },
    ],
  },
};
const newCheck = {
  ...oldCheck,
  results: [newResult, priorResult],
  pass_stands: {
    subjects: [
      { basis: { repo, pull_request: pull, commit: head }, answer: "yes", results: [newResult.id] },
    ],
  },
};
const rerun = {
  issue,
  task,
  repo,
  pull,
  check,
  old,
  head,
  prior,
  implementer: "implementer-session",
  before: [],
  after: [testStep],
  oldCheck,
  newCheck,
  commands: [
    { head, session: tester, mode: "control" as const, exit: 1 },
    { head, session: tester, mode: "check" as const, exit: 0 },
  ],
};

test("an ordinary commit needs a fresh pass and the actual tester's executions", () => {
  expect(() => assertRerun("ordinary", rerun)).not.toThrow();
  const reused = {
    ...newCheck,
    results: [priorResult],
    pass_stands: {
      subjects: [
        { basis: { repo, pull_request: pull, commit: head }, answer: "yes", results: [prior] },
      ],
    },
  };
  expect(() => assertRerun("ordinary", { ...rerun, newCheck: reused, commands: [] })).toThrow(
    "ordinary-commit-reused-earlier-pass"
  );
  expect(() =>
    assertRerun("ordinary", { ...rerun, newCheck: { ...newCheck, results: [priorResult] } })
  ).toThrow("ordinary-commit-missing-new-result");
});

test("a pure main merge cannot create a new testing round", () => {
  const merge = {
    ...rerun,
    after: [],
    commands: [],
    newCheck: {
      ...oldCheck,
      pass_stands: {
        subjects: [
          { basis: { repo, pull_request: pull, commit: head }, answer: "yes", results: [prior] },
        ],
      },
    },
  };
  expect(() => assertRerun("merge", merge)).not.toThrow();
  expect(() => assertRerun("merge", { ...merge, after: [testStep] })).toThrow(
    "main-merge-started-testing-round"
  );
});

const scratch = temporaryDirectories("staging-check-fixture");

test.each(["outside", "regression"] as const)(
  "the %s CI fixture supplies the negative control required by Dispatch",
  (kind) => {
    const dir = scratch(kind);
    writeDocuments(dir, kind);
    const verification = readFileSync(join(dir, "verification.md"), "utf8");
    expect(verification).toMatch(/:::check\{[^}\n]+ci_check="[^"]+"[^}\n]*\}/u);
    expect(verification).toMatch(
      kind === "outside"
        ? /negative_control="[^"]*first attempt[^"]+"/u
        : /negative_control="[^"]*wrong output[^"]+"/u
    );
  }
);

test("a pre-merge run binds its loopback Dispatch and GitHub test repository", () => {
  const env = {
    STAGING_RUN_TARGET: "single-node",
    STAGING_RUN_DISPATCH_URL: "http://127.0.0.1:1234",
    STAGING_RUN_REPOSITORY: "fixture/legion-smoke",
  };
  expect(destinations(env)).toEqual({
    mode: "single-node",
    origin: env.STAGING_RUN_DISPATCH_URL,
    repo: env.STAGING_RUN_REPOSITORY,
  });
  for (const url of ["http://192.0.2.1:1234", "http://127.0.0.1:1234/other"]) {
    expect(() => destinations({ ...env, STAGING_RUN_DISPATCH_URL: url })).toThrow(
      "explicit-single-node-dispatch-origin-required"
    );
  }
  expect(() => destinations({ ...env, STAGING_RUN_TARGET: "staging" })).toThrow(
    "explicit-staging-dispatch-origin-required"
  );
});

test(
  "the staged shell procedure runs on a real checkout and rejects the planted input",
  () => {
    for (const kind of ["ordinary", "regression"] as const) {
      const dir = scratch(kind);
      const git = (...args: string[]) => spawnWithin(VCS_COMMAND, ["git", ...args], { cwd: dir });
      expect(git("init", "-q").exitCode).toBe(0);
      expect(
        git(
          "-c",
          "user.name=Fixture",
          "-c",
          "user.email=fixture@example.invalid",
          "-c",
          "commit.gpgsign=false",
          "commit",
          "--allow-empty",
          "-qm",
          "Fixture"
        ).exitCode
      ).toBe(0);
      writeRepositoryFixture(dir, kind, "judge-0123456789ab");
      const commit = git("rev-parse", "HEAD").stdout.toString().trim();
      const actual = spawnWithin(SCRIPT_RUN, ["bash", probe], { cwd: dir });
      const rc = kind === "ordinary" ? 0 : 1;
      expect(actual.exitCode).toBe(rc);
      expect(actual.stdout.toString().trim()).toBe(`STAGING_PROBE_RESULT ${commit} check ${rc}`);
      const control = spawnWithin(SCRIPT_RUN, ["bash", probe, "--control"], { cwd: dir });
      expect(control.exitCode).toBe(1);
      expect(control.stdout.toString().trim()).toBe(`STAGING_PROBE_RESULT ${commit} control 1`);
      if (kind === "regression")
        expect(readFileSync(join(dir, workflow), "utf8")).toContain(
          "Implementation returned the wrong result"
        );
    }
  },
  fileRowLimit(
    { part: "six Git fixture commands", boundMs: 6 * VCS_COMMAND.boundMs },
    { part: "four probe invocations", boundMs: 4 * SCRIPT_RUN.boundMs }
  )
);

test("a transcript pairs only real calls and results of the recorded step session", () => {
  const rows = [
    { type: "session", id: tester },
    {
      type: "message",
      timestamp: t[0],
      message: {
        role: "assistant",
        content: [
          { type: "text", text: "I ran gh run rerun 82" },
          { type: "toolCall", name: "bash", id: "probe", arguments: { command: `bash ${probe}` } },
          {
            type: "toolCall",
            name: "bash",
            id: "unfinished",
            arguments: { command: "gh run rerun 82" },
          },
        ],
      },
    },
    {
      type: "message",
      timestamp: t[1],
      message: {
        role: "toolResult",
        toolCallId: "probe",
        details: { exitCode: 0 },
        content: [{ type: "text", text: `STAGING_PROBE_RESULT ${head} check 0` }],
      },
    },
  ];
  expect(readBashCalls(rows.map((row) => JSON.stringify(row)).join("\n"), tester)).toEqual([
    {
      command: `bash ${probe}`,
      at: t[0],
      session: tester,
      exit: 0,
      output: `STAGING_PROBE_RESULT ${head} check 0`,
    },
  ]);
  expect(() => readBashCalls(JSON.stringify(rows), fixSession)).toThrow(
    "transcript-session-does-not-match-step"
  );
});
