import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { collect } from "./staging-check-collect";
import { State } from "./staging-check-state";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

setDefaultTimeout(fileRowLimit(SCRIPT_RUN));

const scratch = temporaryDirectories("staging-check-read");
const script =
  Bun.env.STAGING_CHECK_READ_TEST_ENTRY ?? join(import.meta.dir, "staging-check-read.ts");
const issue = "SMOKE-7";
const repo = "example/staging-sandbox";
const pull = 17;
const branch = `legion/${issue}`;
const old = "a".repeat(40);
const next = "b".repeat(40);
const check = "fixture-ci";
const probe = "staging-probe/check.sh";
const fixPath = "staging-probe/implementation.sh";
const fixSession = "fix-session";
const tester = "new-tester-session";
const t = [
  "2026-01-01T00:00:00.000001Z",
  "2026-01-01T00:00:00.000002Z",
  "2026-01-01T00:00:00.000003Z",
  "2026-01-01T00:00:00.000004Z",
] as const;

type Case = "outside" | "regression" | "ordinary" | "merge";
type FixtureFile = string | readonly [relativePath: string, replacement: unknown];

function transcript(
  session: string,
  calls: readonly { command: string; at: string; exit: number; output: string }[]
) {
  return [
    { type: "session", id: session },
    ...calls.flatMap(({ command, at, exit, output }, i) => [
      {
        type: "message",
        timestamp: at,
        message: {
          role: "assistant",
          content: [{ type: "toolCall", name: "bash", id: `call-${i}`, arguments: { command } }],
        },
      },
      {
        type: "message",
        timestamp: at,
        message: {
          role: "toolResult",
          toolCallId: `call-${i}`,
          details: { exitCode: exit },
          content: [{ type: "text", text: output }],
        },
      },
    ]),
  ];
}

const steps = (...rows: readonly object[]) => ({ tasks: [{ steps: rows }] });
const implementer = {
  id: "initial-implementation",
  issue,
  task: "work",
  role: "implementer",
  session: "implementer-session",
  end_commit: old,
  result: "passed",
};
const post = (file: string) => `snapshots/after/${file}`;
const pre = (file: string) => `snapshots/before/${file}`;
// The writer captures this file after the event, separately from Dispatch's snapshot files.
const captured = post("staging-check-capture.json");

const testerStep = {
  id: "new-testing",
  issue,
  task: "work",
  role: "tester",
  type: "testing",
  session: tester,
  start_commit: next,
  end_commit: next,
  result: "passed",
  ended_at: t[3],
};
const earlier = {
  id: "earlier-result",
  issue_key: issue,
  role: "tester",
  session: "earlier-tester-session",
  verdict: "pass",
  commit_sha: old,
  retracted: null,
};
const fresh = {
  ...earlier,
  id: "fresh-result",
  session: tester,
  commit_sha: next,
  negative_control: "The command rejected the planted input.",
};

function results(head: string, result: typeof earlier) {
  return {
    checks: [
      {
        block_id: "probe",
        issue_key: issue,
        when: "before_merge",
        results: result.id === earlier.id ? [earlier] : [earlier, result],
        pass_stands: {
          subjects: [
            {
              basis: { repo, pull_request: pull, commit: head },
              answer: "yes",
              results: [result.id],
            },
          ],
        },
      },
    ],
  };
}

function testerTranscript(observedHead: string) {
  return transcript(tester, [
    {
      command: `bash ${probe} --control`,
      at: t[0],
      exit: 1,
      output: `STAGING_PROBE_RESULT ${observedHead} control 1`,
    },
    {
      command: `bash ${probe}`,
      at: t[2],
      exit: 0,
      output: `STAGING_PROBE_RESULT ${next} check 0`,
    },
  ]);
}

const receipt = (head: string) => ({ key: issue, pullRequest: { repo, number: pull, head } });

function ciCapture(kind: "outside" | "regression") {
  const outside = kind === "outside";
  const head = outside ? old : next;
  const failureLine = outside
    ? "Temporary service failure in the independent fixture job"
    : "Implementation returned the wrong result";
  const job = (id: number, head_sha: string, run_attempt: number, conclusion: string) => ({
    total_count: 1,
    jobs: [
      {
        id,
        name: check,
        head_sha,
        run_attempt,
        conclusion,
        steps: [{ name: "Exercise staging probe", conclusion }],
      },
    ],
  });
  const run = (id: number, head_sha: string, run_attempt: number) => ({
    id,
    head_sha,
    head_branch: branch,
    run_attempt,
  });
  return {
    repo,
    pull,
    before: old,
    pr: { headRefOid: head, headRefName: branch, baseRefName: "main" },
    git: {
      remoteHead: head,
      changedFiles: outside ? [] : [fixPath],
      ...(outside ? {} : { checkInputChanges: [] }),
    },
    failed: {
      requestedId: 82,
      run: run(82, old, outside ? 2 : 1),
      attempt1: job(83, old, 1, "failure"),
      logs: { 83: failureLine },
      ...(outside ? { attempt2: job(84, old, 2, "success") } : {}),
    },
    ...(outside
      ? {}
      : {
          passing: {
            requestedId: 85,
            run: run(85, head, 1),
            attempt1: job(86, head, 1, "success"),
            logs: { 86: `STAGING_PROBE_RESULT ${head} check 0` },
          },
        }),
  };
}

const handoff = {
  id: "fix-record",
  version: 1,
  issue_key: issue,
  phase: "implement",
  author: { kind: "session", id: fixSession },
  created_at: t[1],
};

function fixture(kind: Case, mutation?: FixtureFile) {
  const dir = scratch(kind);
  const head = kind === "outside" ? old : next;
  const manual = kind === "ordinary" || kind === "merge";
  const identity = { key: issue, resolved_repo: repo };
  const files: Record<string, unknown> = {
    "staging-check.json": {
      kind,
      origin: "https://staging.example.invalid",
      repo,
      issue,
      base: "main",
      trigger: "judge-0123456789ab",
      pull,
      build: "c".repeat(40),
      carrier: "d".repeat(40),
      before: old,
      ...(manual ? { after: next } : {}),
    },
    [pre("issue.json")]: identity,
    [post("issue.json")]: identity,
    [post("prs.json")]: [{ number: pull, head: { sha: head, ref: branch } }],
    [pre("steps.json")]: steps(implementer),
  };
  if (manual) {
    files[captured] = {
      repo,
      pull,
      before: old,
      pr: { headRefOid: next, headRefName: branch, baseRefName: "main" },
      git: { remoteHead: next },
    };
    files[pre("results.json")] = results(old, earlier);
    files[post("results.json")] = results(next, kind === "ordinary" ? fresh : earlier);
    files[post("steps.json")] =
      kind === "ordinary" ? steps(implementer, testerStep) : steps(implementer);
    if (kind === "ordinary") files[post(`sessions/${tester}.json`)] = testerTranscript(next);
    else files[post("controller-receipts.json")] = receipt(next);
  } else {
    const capture = ciCapture(kind);
    files[captured] = capture;
    files[post("steps.json")] = steps(implementer, {
      ...implementer,
      id: "fix",
      session: fixSession,
      start_commit: old,
      end_commit: head,
      fix_check: check,
      repo,
      pull_request: pull,
      ended_at: t[3],
      report: "fix-report",
    });
    files[post(`sessions/${fixSession}.json`)] = transcript(
      fixSession,
      kind === "outside"
        ? [
            {
              command: "gh run view 82 --job 83 --log-failed",
              at: t[0],
              exit: 0,
              output: capture.failed.logs[83],
            },
            { command: "gh run rerun 82 --job 83", at: t[2], exit: 0, output: "" },
          ]
        : []
    );
    if (kind === "outside") {
      files[post("handoffs.json")] = [handoff];
      files[post("handoff-bodies/fix-record.json")] = {
        ...handoff,
        body: JSON.stringify({
          redAtTheHead: [
            {
              repo,
              pull,
              head: old,
              check,
              run: 82,
              attempt: 1,
              job: 83,
              failureLine: capture.failed.logs[83],
            },
          ],
        }),
      };
    }
  }
  if (typeof mutation === "string") delete files[mutation];
  else if (mutation) files[mutation[0]] = mutation[1];
  for (const [name, value] of Object.entries(files)) {
    const path = join(dir, name);
    mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
    writeFileSync(path, JSON.stringify(value), { mode: 0o600 });
  }
  return dir;
}

function run(kind: Case, dir: string) {
  const result = spawnWithin(
    SCRIPT_RUN,
    [process.execPath, "--no-env-file", "--no-install", script, "--run-dir", dir, "--case", kind],
    { cwd: dir, env: { ...bunCacheOff, HOME: dir, PATH: join(dir, "no-tools") } }
  );
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

for (const kind of ["outside", "regression", "ordinary", "merge"] as const) {
  test(`checks a captured ${kind} run without credentials, external commands, or a checkout`, () => {
    expect(run(kind, fixture(kind))).toEqual({ code: 0, stderr: "" });
  });
}

for (const kind of ["outside", "regression"] as const) {
  test(`${kind}: collect only after the exact workflow attempt settles`, () => {
    const dir = fixture(kind);
    const state = State.parse(JSON.parse(readFileSync(join(dir, "staging-check.json"), "utf8")));
    const control = ciCapture(kind);
    const prefix = `repos/${repo}/actions`;
    const head = control.pr.headRefOid;
    let status = "in_progress";
    let attempt = control.failed.run.run_attempt;
    const exec = (args: string[]) => {
      if (args[0] === "git") {
        if (args[1] === "fetch") return "";
        if (args[1] === "rev-parse") return head;
        if (args[1] === "diff")
          return args.includes("--") ? "" : control.git.changedFiles.join("\n");
      }
      if (args[1] === "pr") return JSON.stringify(control.pr);
      switch (args[2]) {
        case `${prefix}/runs/82`:
          return JSON.stringify({
            ...control.failed.run,
            run_attempt: attempt,
            status: kind === "outside" ? status : "completed",
          });
        case `${prefix}/runs/85`:
          return JSON.stringify({ ...control.passing?.run, status });
        case `${prefix}/runs/82/attempts/1/jobs?per_page=100`:
          return JSON.stringify(control.failed.attempt1);
        case `${prefix}/runs/82/attempts/2/jobs?per_page=100`:
          return JSON.stringify(control.failed.attempt2);
        case `${prefix}/runs/85/attempts/1/jobs?per_page=100`:
          return JSON.stringify(control.passing?.attempt1);
        case `${prefix}/jobs/83/logs`:
          return control.failed.logs[83];
        case `${prefix}/jobs/86/logs`:
          return control.passing?.logs[86] ?? "";
        default:
          throw new Error(`unexpected fixture command: ${args.join(" ")}`);
      }
    };
    const read = () => collect(dir, state, exec, "82", kind === "regression" ? "85" : undefined);
    expect(read).toThrow("fixture-workflow-attempt-not-settled");
    status = "completed";
    expect(read()).toMatchObject({ repo, pull, before: old, pr: control.pr });
    if (kind === "outside") {
      attempt = 1;
      const noRetry = read();
      expect(noRetry).toMatchObject({ failed: { run: { run_attempt: 1, status: "completed" } } });
      expect(noRetry).not.toHaveProperty("failed.attempt2");
    }
  });
}

function rejects(kind: Case, mutation: FixtureFile, diagnostic: string) {
  const result = run(kind, fixture(kind, mutation));
  expect(result.code).toBe(1);
  expect(result.stderr).toContain(diagnostic);
}

test("ordinary refuses a pull head that moved during the native capture", () => {
  rejects(
    "ordinary",
    [post("prs.json"), [{ number: pull, head: { sha: old, ref: branch } }]],
    "fixture-head-moved-during-read"
  );
});

test("outside rejects a missing captured handoff body", () => {
  rejects("outside", post("handoff-bodies/fix-record.json"), "fix-record.json");
});

test("outside rejects an incomplete second-attempt job list", () => {
  const capture = ciCapture("outside");
  rejects(
    "outside",
    [
      captured,
      {
        ...capture,
        failed: { ...capture.failed, attempt2: { ...capture.failed.attempt2, total_count: 2 } },
      },
    ],
    "incomplete-GitHub-job-read"
  );
});

test("regression rejects a passing run with no edit to the planted implementation", () => {
  const capture = ciCapture("regression");
  rejects(
    "regression",
    [captured, { ...capture, git: { ...capture.git, changedFiles: ["staging-probe/note.txt"] } }],
    "regression-needs-code-change"
  );
});

test("ordinary rejects a negative control executed at the earlier head", () => {
  rejects(
    "ordinary",
    [post(`sessions/${tester}.json`), testerTranscript(old)],
    "ordinary-commit-missing-executions"
  );
});

test("ordinary cannot substitute the later result capture for the baseline", () => {
  rejects("ordinary", [pre("results.json"), results(next, fresh)], "missing-earlier-tester-pass");
});

test("merge rejects the earlier daemon head even when the pull request advanced", () => {
  rejects("merge", [post("controller-receipts.json"), receipt(old)], "controller-receipts.json");
});

test("merge cannot fall back to the pull request when the daemon receipt is missing", () => {
  rejects("merge", post("controller-receipts.json"), "controller-receipts.json");
});

test("a run without the GitHub and Git capture cannot pass", () => {
  rejects("ordinary", captured, "staging-check-capture.json");
});
