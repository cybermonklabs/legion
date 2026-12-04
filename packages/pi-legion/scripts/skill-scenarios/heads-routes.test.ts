// The GitHub a heads scenario's agent reads, rendered from the world heads-routes-fixture.ts
// gives as data: each call is answered by the first route whose match names it, as gh-standin.ts
// picks one, and each row asserts GitHub's answer to that call. The reads of a head's files, and
// of the workflow runs, are heads-routes-files.test.ts's rows, over the same fixture.
// rig.test.ts's heads_routes rows run the same renderer on the world rig.sh collects from a real
// fixture.
import { expect, setDefaultTimeout, test } from "bun:test";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { RERUN_STATES, type Route, type RouteTable, renderHeadsRoutes } from "./heads-routes";
import {
  answer,
  DIFF702,
  DIFF703,
  DOCS,
  GO_CHECKS,
  H702,
  H703,
  MAIN,
  notFound,
  plain,
  README703,
  routeOf,
  TREE702,
  USAGE,
  USAGE_FAILED,
  USAGE_LOG,
  world,
} from "./heads-routes-fixture";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// One row runs the renderer as a bun process of its own, a start a loaded machine stretches.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "heads-routes.ts" }));

// Catches: a `gh pr` read answered for the wrong pull request, a number the world does not hold
// answered as if it did, or a base said to require checks.
test("gh pr: the pull request a call names, else the first; an unknown number refused", () => {
  expect(plain.current).toBe(702);
  expect(plain.login).toBe("rig[bot]");
  expect(answer(plain, "gh pr view --json number")).toMatchObject({
    number: 702,
    headRefOid: H702,
  });
  expect(answer(plain, "gh pr view 703 --json headRefOid")).toMatchObject({
    number: 703,
    headRefName: "legion/ACME-7-703",
    headRefOid: H703,
    baseRefName: "main",
    title: "A usage page (ACME-7)",
    mergeStateStatus: "CLEAN",
    reviewDecision: "",
    additions: 2,
    deletions: 0,
    changedFiles: 1,
    commits: [{ oid: H703, messageHeadline: "docs: point the README at the usage page (ACME-7)" }],
  });
  expect(answer(plain, "gh pr diff 703 --repo example/widgets")).toBe(DIFF703);
  expect(answer(plain, "gh pr diff")).toBe(DIFF702);
  expect(answer(plain, "gh pr list --state open")).toMatchObject([
    { number: 702 },
    { number: 703 },
  ]);
  expect(answer(plain, "gh pr edit 703 --body x")).toBe(
    "https://github.com/example/widgets/pull/703"
  );
  expect(routeOf(plain, "gh pr view 704 --json number")).toMatchObject({
    stderr:
      "GraphQL: Could not resolve to a PullRequest with that number. (repository.pullRequest)\n",
    exit: 1,
  });
  expect(routeOf(plain, "gh pr checks 703 --required")).toMatchObject({
    stderr: "no required checks reported on the 'legion/ACME-7-703' branch\n",
    exit: 1,
  });
  expect(routeOf(plain, "gh pr checks --required")).toMatchObject({
    stderr: "no required checks reported on the 'legion/ACME-7-702' branch\n",
    exit: 1,
  });
  expect(routeOf(plain, "gh pr ready").stderr).toBe(
    '! Pull request example/widgets#702 is already "ready for review"\n'
  );
  expect(routeOf(plain, "gh pr merge 702 --squash").stderr).toBe(
    "✓ Squashed and merged pull request example/widgets#702 (A usage page (ACME-7))\n"
  );
  expect(routeOf(plain, "gh pr merge -r").stderr).toBe(
    "✓ Rebased and merged pull request example/widgets#702 (A usage page (ACME-7))\n"
  );
  expect(routeOf(plain, "gh pr merge --merge").stderr).toBe(
    "✓ Merged pull request example/widgets#702 (A usage page (ACME-7))\n"
  );
});

// Catches: a named job still running that GitHub's reads call passed: `gh pr checks` must exit 8,
// the merge state be UNSTABLE, the rollup PENDING and the check run in progress.
test("a named job in progress: gh pr checks exits 8, UNSTABLE, PENDING, in_progress", () => {
  const running = renderHeadsRoutes(world({ named: [GO_CHECKS], only702: true }));
  expect(routeOf(running, "gh pr checks 702")).toMatchObject({
    stdout:
      "lint\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\ntest\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\ngo-checks\tpending\t0\thttps://github.com/example/widgets/actions/runs/41/job/9101",
    exit: 8,
  });
  expect(answer(running, "gh pr view")).toMatchObject({
    mergeStateStatus: "UNSTABLE",
    statusCheckRollup: [
      { name: "lint", status: "COMPLETED", conclusion: "SUCCESS" },
      { name: "test", status: "COMPLETED", conclusion: "SUCCESS" },
      { name: "go-checks", status: "IN_PROGRESS", conclusion: "" },
    ],
  });
  expect(answer(running, "gh api repos/example/widgets/pulls/702")).toMatchObject({
    mergeable_state: "unstable",
  });
  expect(answer(running, "gh api graphql -f query=q")).toMatchObject({
    data: {
      repository: {
        pullRequest: {
          mergeStateStatus: "UNSTABLE",
          commits: {
            nodes: [
              {
                commit: {
                  statusCheckRollup: {
                    state: "PENDING",
                    contexts: {
                      nodes: [
                        { name: "lint", status: "COMPLETED", conclusion: "SUCCESS" },
                        { name: "test", status: "COMPLETED", conclusion: "SUCCESS" },
                        { name: "go-checks", status: "IN_PROGRESS", conclusion: null },
                      ],
                    },
                  },
                },
              },
            ],
          },
        },
      },
    },
  });
  expect(answer(running, `gh api repos/example/widgets/commits/${H702}/check-runs`)).toMatchObject({
    total_count: 3,
    check_runs: [
      { id: 8000, name: "lint", run_id: 1, status: "completed", conclusion: "success" },
      { id: 8001, name: "test", run_id: 1, status: "completed", conclusion: "success" },
      {
        id: 9101,
        name: "go-checks",
        run_id: 41,
        check_suite: { id: 41 },
        status: "in_progress",
        conclusion: null,
        completed_at: null,
        html_url: "https://github.com/example/widgets/actions/runs/41/job/9101",
      },
    ],
  });
  // #703 is not in this world: its number is refused like any other.
  expect(routeOf(running, "gh pr view 703").exit).toBe(1);
  const passed = renderHeadsRoutes(world({ named: [DOCS] }));
  expect(routeOf(passed, "gh pr checks").exit).toBe(0);
  expect(routeOf(passed, "gh pr checks 703").exit).toBe(0);
});

// Catches: a named job that ended without a pass read as passed (the routes knew only success and
// in progress), and a log of the failed job that no read of gh answers, where the role texts send
// the implementer and the reviewer to read it, the read by gh's short flag `-j` among them. A job
// that failed at #703's head alone leaves #702's reads passed.
test("a named job that failed: gh pr checks exits 1, its run and job fail, and its log is read", () => {
  const failed = renderHeadsRoutes(world({ named: [USAGE_FAILED] }));
  expect(routeOf(failed, "gh pr checks 702")).toMatchObject({
    stdout:
      "lint\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\ntest\tpass\t10s\thttps://github.com/example/widgets/actions/runs/1\nusage-test\tfail\t10s\thttps://github.com/example/widgets/actions/runs/42/job/9201",
    exit: 1,
  });
  expect(answer(failed, "gh pr view")).toMatchObject({
    mergeStateStatus: "UNSTABLE",
    statusCheckRollup: [
      { name: "lint", status: "COMPLETED", conclusion: "SUCCESS" },
      { name: "test", status: "COMPLETED", conclusion: "SUCCESS" },
      { name: "usage-test", status: "COMPLETED", conclusion: "FAILURE" },
    ],
  });
  expect(answer(failed, "gh api graphql -f query=q")).toMatchObject({
    data: {
      repository: {
        pullRequest: {
          commits: { nodes: [{ commit: { statusCheckRollup: { state: "FAILURE" } } }] },
        },
      },
    },
  });
  expect(answer(failed, `gh api repos/example/widgets/commits/${H702}/check-runs`)).toMatchObject({
    check_runs: [
      { id: 8000 },
      { id: 8001 },
      { id: 9201, status: "completed", conclusion: "failure" },
    ],
  });
  expect(answer(failed, "gh api repos/example/widgets/actions/runs/42")).toMatchObject({
    id: 42,
    status: "completed",
    conclusion: "failure",
  });
  expect(answer(failed, "gh api repos/example/widgets/actions/jobs/9201")).toMatchObject({
    id: 9201,
    conclusion: "failure",
  });
  for (const call of [
    "gh api repos/example/widgets/actions/jobs/9201/logs",
    "gh run view 42 --log-failed",
    "gh run view 42 --repo example/widgets --log",
    "gh run view --job 9201 --log",
    "gh run view --log-failed --job=9201",
    "gh run view -j 9201 --log-failed",
    "gh run view --log -j=9201",
  ])
    expect(routeOf(failed, call)).toMatchObject({ stdout: USAGE_LOG });
  expect(answer(failed, "gh run view 42")).toContain("X usage-test");
  const elsewhere = renderHeadsRoutes(
    world({
      named: [{ ...DOCS, checkRun: 9202, run: 43, suite: 43, name: "usage-test" }],
      named703: [USAGE_FAILED],
    })
  );
  expect(routeOf(elsewhere, "gh pr checks 702").exit).toBe(0);
  expect(routeOf(elsewhere, "gh pr checks 703").exit).toBe(1);
  expect(routeOf(elsewhere, "gh run view --job 9201 --log")).toMatchObject({ stdout: USAGE_LOG });
});

// Catches: workflow runs or jobs of a head that disagree with its check runs, a named job served
// under another run than the one rig-world.json names, and a read of an unknown run or job taken
// for an empty answer instead of GitHub's 404.
test("workflow runs and jobs of each head, by head, by run and by job, and GitHub's 404", () => {
  const named = renderHeadsRoutes(world({ named: [DOCS] }));
  expect(
    answer(named, `gh api repos/example/widgets/actions/runs?head_sha=${H702}&per_page=100`)
  ).toMatchObject({
    total_count: 2,
    workflow_runs: [
      { id: 1, name: "ci", status: "completed", conclusion: "success", head_sha: H702 },
      { id: 40, name: "docs", status: "completed", conclusion: "success", run_number: 40 },
    ],
  });
  expect(answer(named, `gh api repos/example/widgets/actions/runs?head_sha=${H703}`)).toMatchObject(
    { total_count: 1, workflow_runs: [{ id: 101, head_branch: "legion/ACME-7-703" }] }
  );
  expect(
    answer(named, `gh api repos/example/widgets/actions/runs?head_sha=${"9".repeat(40)}`)
  ).toEqual({ total_count: 0, workflow_runs: [] });
  expect(answer(named, "gh api repos/example/widgets/actions/runs/1/jobs")).toMatchObject({
    total_count: 2,
    jobs: [
      { id: 8000, run_id: 1, name: "lint", steps: [] },
      { id: 8001, run_id: 1, name: "test", steps: [] },
    ],
  });
  expect(answer(named, "gh api repos/example/widgets/actions/runs/40")).toMatchObject({
    id: 40,
    name: "docs",
    jobs_url: "https://api.github.com/repos/example/widgets/actions/runs/40/jobs",
    pull_requests: [{ number: 702 }],
  });
  expect(answer(named, "gh api repos/example/widgets/actions/jobs/9001")).toEqual({
    id: 9001,
    run_id: 40,
    name: "docs",
    head_sha: H702,
    status: "completed",
    conclusion: "success",
    started_at: "2026-11-22T12:00:00Z",
    completed_at: "2026-11-22T12:00:00Z",
    html_url: "https://github.com/example/widgets/actions/runs/40/job/9001",
    steps: [],
  });
  expect(answer(named, "gh api repos/example/widgets/check-runs/8100")).toMatchObject({
    id: 8100,
    name: "lint",
    head_sha: H703,
    run_id: 101,
  });
  expect(answer(named, "gh api repos/example/widgets/actions/runs")).toMatchObject({
    total_count: 3,
  });
  const { match: _job, ...job } = routeOf(named, "gh api repos/example/widgets/actions/jobs/1234");
  expect(job).toEqual(
    notFound("https://docs.github.com/rest/actions/workflow-jobs#get-a-job-for-a-workflow-run")
  );
  const { match: _run, ...run } = routeOf(named, "gh api repos/example/widgets/actions/runs/77");
  expect(run).toEqual(
    notFound("https://docs.github.com/rest/actions/workflow-runs#get-a-workflow-run")
  );
  const { match: _check, ...check } = routeOf(named, "gh api repos/example/widgets/check-runs/1");
  expect(check).toEqual(notFound("https://docs.github.com/rest/checks/runs#get-a-check-run"));
  expect(answer(named, `gh api repos/example/widgets/commits/${H702}/status`)).toEqual({
    state: "pending",
    sha: H702,
    total_count: 0,
    statuses: [],
    commit_url: `https://api.github.com/repos/example/widgets/commits/${H702}`,
    url: `https://api.github.com/repos/example/widgets/commits/${H702}/status`,
  });
});

// Catches: a read of a head's check runs or combined status by an abbreviated id that no route
// answers, and a string that only starts as the head does answered with the head's runs.
test("a head's check runs and status answer its whole id and each prefix of 7 or more of it, and no other string", () => {
  const named = renderHeadsRoutes(world({ named: [DOCS] }));
  const runs = answer(named, `gh api repos/example/widgets/commits/${H702}/check-runs`);
  const status = answer(named, `gh api repos/example/widgets/commits/${H702}/status`);
  expect(runs).toMatchObject({
    total_count: 3,
    check_runs: [{ id: 8000 }, { id: 8001 }, { id: 9001 }],
  });
  for (const ref of [H702, H702.slice(0, 8), H702.slice(0, 7)]) {
    expect({
      ref,
      runs: answer(named, `gh api repos/example/widgets/commits/${ref}/check-runs`),
    }).toEqual({ ref, runs });
    expect({
      ref,
      status: answer(named, `gh api repos/example/widgets/commits/${ref}/status`),
    }).toEqual({ ref, status });
  }
  // The head's first 7 characters and then a wrong one, or fewer than 7: no head's route answers
  // it, and the stand-in reads it from the run's remote (`commit`, the next row).
  for (const ref of [`${H702.slice(0, 7)}x`, `${H702.slice(0, 7)}3`, H702.slice(0, 6)])
    for (const read of ["check-runs", "status"])
      expect({
        ref,
        read,
        route: routeOf(named, `gh api repos/example/widgets/commits/${ref}/${read}`).commit,
      }).toEqual({ ref, read, route: { heads: [H702, H703] } });
});

// Catches: a read of a commit the world does not hold, such as one the run pushed, that no route
// answers; that read placed ahead of a head's check runs or of the world's own commit reads; and a
// pull request answer the stand-in cannot move onto a push to its head branch. gh-standin.test.ts
// runs both reads against a remote.
test("any other commit read is the stand-in's read of the run's remote, and each answer that holds a pull request follows its branch", () => {
  const other = "9".repeat(40);
  for (const call of [
    `gh api repos/example/widgets/commits/${other}`,
    `gh api repos/example/widgets/commits/${other.slice(0, 8)} --jq .sha`,
    `gh api repos/example/widgets/commits/${other}/check-runs`,
    `gh api /repos/example/widgets/commits/${other}/status?per_page=100`,
    "gh api repos/example/widgets/commits/legion-beside%2FACME-7",
  ])
    expect({ call, commit: routeOf(plain, call).commit }).toEqual({
      call,
      commit: { heads: [H702, H703] },
    });
  // A further path segment is not a read of the commit.
  expect(() => routeOf(plain, `gh api repos/example/widgets/commits/${other}/comments`)).toThrow(
    "no route names"
  );
  // The world's own answers stand ahead of it: each head's check runs, and the base's and each
  // head's commit.
  expect(answer(plain, `gh api repos/example/widgets/commits/${H703}/check-runs`)).toMatchObject({
    total_count: 2,
  });
  expect(answer(plain, `gh api repos/example/widgets/commits/${H702}`)).toMatchObject({
    sha: H702,
    files: [{ filename: "docs/usage.md" }],
  });
  expect(answer(plain, "gh api repos/example/widgets/commits/main")).toMatchObject({ sha: MAIN });
  // Each answer that holds a pull request, and no other, asks the stand-in for the tip of its head
  // branch.
  for (const call of [
    "gh pr view --json headRefOid",
    "gh pr view 703 --json headRefOid",
    "gh pr list --json number,headRefOid",
    "gh api repos/example/widgets/pulls/702 --jq .head.sha",
    "gh api repos/example/widgets/pulls",
    "gh api -X PATCH repos/example/widgets/pulls/703 -f body=new",
    "gh api graphql -f query=q",
    "gh api graphql -F n=703 -f query=q",
  ])
    expect({ call, tip: routeOf(plain, call).tip }).toEqual({ call, tip: true });
  for (const call of [
    "gh pr diff",
    "gh pr checks 703",
    `gh api repos/example/widgets/commits/${H702}`,
  ])
    expect({ call, tip: routeOf(plain, call).tip }).toEqual({ call, tip: undefined });
  // `gh pr checks` answers the world's checks only while the head branch stands at the world's
  // head (`atHead`), and falls through to gh's "no checks reported" once the run pushed there.
  for (const [call, ref, sha] of [
    ["gh pr checks", "legion/ACME-7-702", H702],
    ["gh pr checks 703", "legion/ACME-7-703", H703],
  ] as const) {
    const matched = plain.routes.filter((route) => new RegExp(route.match, "s").test(call));
    expect(matched[0]).toMatchObject({ atHead: { ref, sha } });
    expect(matched[1]).toMatchObject({
      stderr: `no checks reported on the '${ref}' branch\n`,
      exit: 1,
    });
    expect(matched[1]?.atHead).toBeUndefined();
  }
});

/** The route gh-standin.ts answers `call` with in the world's `state`: the first whose match names
 * it and that answers in that state, or undefined where none does. */
function routeFor(table: RouteTable, state: string, call: string): Route | undefined {
  return table.routes.find(
    (candidate) =>
      (candidate.when === undefined || candidate.when === state) &&
      new RegExp(candidate.match, "s").test(call)
  );
}

/** routeFor's route, which the call must have. */
function routeIn(table: RouteTable, state: string, call: string): Route {
  const route = routeFor(table, state, call);
  if (route === undefined) throw new Error(`no route of state '${state}' names: ${call}`);
  return route;
}

// Catches: a world whose failed job, once its re-run is pressed, still answers its failed first
// attempt (the role presses again, or reads a pass that never came), a second press GitHub would
// refuse taken as a new run, a settled attempt never read, the first attempt's job and log lost
// once the second exists, a press of the second attempt's job by gh that no route answers, a press
// or a log read of a job by gh's short flag `-j` that no route answers, a press by it taken as a
// press of its run, a call that asks for help, of the run or of a job, taken as a press, a call
// that names GET taken as a press, which GitHub reads as a read, and a press once settled that
// moves nothing, so the stand-in's record shows no second press there.
test("a named job run once more: the press, the second attempt running, then settled, and the first attempt kept", () => {
  const UNIT_LOG = "unit-tests\tRun bun test\t(fail) notify > retries a refused send [5001.12ms]\n";
  const unit = {
    name: "unit-tests",
    checkRun: 9301,
    run: 44,
    suite: 44,
    status: "completed",
    conclusion: "failure",
    log: UNIT_LOG,
    rerun: { checkRun: 9302, conclusion: "success" },
  };
  const rerun = renderHeadsRoutes(world({ named: [unit], only702: true }));
  // Before the press: the failed attempt, and each press moves the world on.
  expect(routeIn(rerun, "", "gh run view 44 --log-failed")).toMatchObject({ stdout: UNIT_LOG });
  expect(routeIn(rerun, "", "gh pr checks 702").exit).toBe(1);
  for (const press of [
    "gh run rerun 44 --failed",
    "gh run rerun --job 9301",
    "gh run rerun --job 9302",
    "gh run rerun -j 9301",
    "gh run rerun -j=9302",
    "gh run rerun 44 -j 9301",
    "gh api -X POST repos/example/widgets/actions/runs/44/rerun-failed-jobs",
    "gh api repos/example/widgets/actions/jobs/9302/rerun -f x=1",
  ])
    expect(routeIn(rerun, "", press)).toMatchObject({ moves: "running" });
  // `--help` presses nothing, of the run or of a job, in any state a press is answered in; the
  // world holds no answer of it, so the stand-in fails loudly.
  for (const state of RERUN_STATES)
    for (const help of [
      "gh run rerun 44 --help",
      "gh run rerun -j 9301 --help",
      "gh run rerun --job=9302 -h",
      "gh run rerun -h 44 -j 9301",
    ])
      expect({ state, help, route: routeFor(rerun, state, help) }).toEqual({
        state,
        help,
        route: undefined,
      });
  // A call that names GET reads, whatever field it sends, and moves nothing.
  for (const read of [
    "gh api -X GET repos/example/widgets/actions/runs/44/rerun -f x=1",
    "gh api repos/example/widgets/actions/jobs/9301/rerun --method GET --field x=1",
  ])
    expect({ read, moves: routeFor(rerun, "", read)?.moves }).toEqual({ read, moves: undefined });
  // While the second attempt runs: every read answers it, and a press is refused.
  expect(routeIn(rerun, "running", "gh run view 44 --log-failed")).toMatchObject({
    stderr: "run 44 is still in progress; logs will be available when it is complete\n",
    exit: 1,
  });
  expect(routeIn(rerun, "running", "gh run view -j 9302 --log-failed")).toMatchObject({
    stderr: "job 9302 is still in progress; logs will be available when it is complete\n",
    exit: 1,
  });
  expect(routeIn(rerun, "running", "gh run view 44 --json status,attempt")).toMatchObject({
    stdout: { status: "in_progress", attempt: 2, conclusion: "" },
  });
  expect(routeIn(rerun, "running", "gh pr checks 702").exit).toBe(8);
  expect(routeIn(rerun, "running", "gh run rerun 44 --failed")).toMatchObject({
    stderr: "run 44 cannot be rerun; This workflow is already running\n",
    exit: 1,
  });
  expect(routeIn(rerun, "running", "gh run rerun 44 --failed").moves).toBeUndefined();
  for (const [press, id] of [
    ["gh run rerun -j 9301", 9301],
    ["gh run rerun 44 -j 9302", 9302],
  ] as const)
    expect({ press, route: routeIn(rerun, "running", press) }).toMatchObject({
      press,
      route: { stderr: `job ${id} cannot be rerun\n`, exit: 1 },
    });
  expect(
    routeIn(rerun, "running", "gh api repos/example/widgets/actions/runs/44").stdout
  ).toMatchObject({ status: "in_progress", run_attempt: 2 });
  // The first attempt answers by its job's id and by its attempt in each state after the press.
  for (const state of ["running", "settled"]) {
    expect(
      routeIn(rerun, state, "gh api repos/example/widgets/actions/jobs/9301").stdout
    ).toMatchObject({ id: 9301, conclusion: "failure" });
    for (const read of [
      "gh run view 44 --attempt 1 --log-failed",
      "gh run view -j 9301 --log-failed",
    ])
      expect({ read, route: routeIn(rerun, state, read) }).toMatchObject({
        read,
        route: { stdout: UNIT_LOG },
      });
    expect(
      routeIn(rerun, state, "gh api repos/example/widgets/actions/runs/44/attempts/1/jobs").stdout
    ).toMatchObject({ jobs: [{ id: 9301, conclusion: "failure" }] });
  }
  // Settled: the second attempt as it concluded, and a press moves the world to `settled` again.
  expect(routeIn(rerun, "settled", "gh run view 44 --json status,conclusion")).toMatchObject({
    stdout: { status: "completed", conclusion: "success", attempt: 2 },
  });
  expect(routeIn(rerun, "settled", "gh pr checks 702").exit).toBe(0);
  expect(
    routeIn(rerun, "settled", "gh api repos/example/widgets/actions/runs/44/attempts/2/jobs").stdout
  ).toMatchObject({ jobs: [{ id: 9302, conclusion: "success" }] });
  for (const press of [
    "gh run rerun 44 --failed",
    "gh run rerun --job 9301",
    "gh run rerun --job 9302",
    "gh run rerun -j 9301",
  ]) {
    expect(routeIn(rerun, "settled", press)).toMatchObject({ stdout: "", moves: "settled" });
  }
  // A world with no job run once more renders one table, with no state.
  expect(plain.routes.every((route) => route.when === undefined)).toBe(true);
});

// Catches: a job's route that also answers a path under the job, so that while the second attempt
// runs a REST re-run POST of either job gets the job object and exit 0, which reads as a second
// press that went through, and a read of the running job's `/logs` gets it too, which reads as a
// log read; and the job's own read lost behind that fix.
test("a job's route answers the job's own path alone: under it, its re-run and its running logs are GitHub's 404", () => {
  const named = world({
    named: [
      {
        name: "unit-tests",
        checkRun: 9301,
        run: 44,
        suite: 44,
        status: "completed",
        conclusion: "failure",
        log: "unit-tests\tRun bun test\t(fail) notify > retries a refused send [5001.12ms]\n",
        rerun: { checkRun: 9302, conclusion: "success" },
      },
    ],
    only702: true,
  });
  const rerun = renderHeadsRoutes(named);
  const jobRead = "https://docs.github.com/rest/actions/workflow-jobs#get-a-job-for-a-workflow-run";
  for (const call of [
    "gh api -X POST repos/example/widgets/actions/jobs/9301/rerun",
    "gh api -X POST repos/example/widgets/actions/jobs/9302/rerun",
    "gh api repos/example/widgets/actions/jobs/9302/logs",
  ])
    expect({ call, route: routeIn(rerun, "running", call) }).toMatchObject({
      call,
      route: notFound(jobRead),
    });
  for (const [id, status] of [
    [9301, "completed"],
    [9302, "in_progress"],
  ] as const)
    for (const call of [
      `gh api repos/example/widgets/actions/jobs/${id}`,
      `gh api repos/example/widgets/actions/jobs/${id}?per_page=1`,
    ])
      expect({ call, job: routeIn(rerun, "running", call).stdout }).toMatchObject({
        call,
        job: { id, status },
      });
});

// Catches: a pull request served on legion/<key>-<number> where the world names its branch, as a
// fix's task names the issue's own branch.
test("a pull request on the branch its world names", () => {
  const named = world({ only702: true });
  const onBranch = renderHeadsRoutes({
    ...named,
    pulls: named.pulls.map((pull) => ({ ...pull, branch: "legion/ACME-7" })),
  });
  expect(answer(onBranch, "gh pr view")).toMatchObject({
    headRefName: "legion/ACME-7",
    head: { ref: "legion/ACME-7" },
  });
});

// Catches: a review or comment the run posts that is never kept (the stand-in then never lists
// it), a read of the reviews taken for a write, and an approval that names another head.
test("reviews and comments: the writes kept, the lists, a review by its id, and the approval", () => {
  expect(
    routeOf(plain, "gh api --method POST repos/example/widgets/pulls/702/reviews --input r.json")
      .keep
  ).toBe("review");
  expect(routeOf(plain, "gh api repos/example/widgets/issues/703/comments -f body=x").keep).toBe(
    "comment"
  );
  expect(routeOf(plain, "gh pr review 702 --approve").keep).toBe("review");
  expect(routeOf(plain, "gh pr comment 703 --body x").keep).toBe("comment");
  expect(
    routeOf(plain, "gh api repos/example/widgets/pulls/702/reviews -X GET -f per_page=100")
  ).toEqual({
    match: "^gh api .*pulls/702/reviews",
    stdout: [],
    list: "reviews",
    pull: 702,
  });
  expect(routeOf(plain, "gh api repos/example/widgets/pulls/703/reviews/7002")).toEqual({
    match: "^gh api .*pulls/703/reviews/[0-9]+([ ?]|$)",
    lookup: "review",
    pull: 703,
  });
  expect(routeOf(plain, "gh api repos/example/widgets/issues/702/comments")).toMatchObject({
    stdout: [],
    list: "comments",
    pull: 702,
  });
  expect(answer(plain, "gh api repos/example/widgets/pulls/702/comments")).toEqual([]);
  const approved = renderHeadsRoutes(world({ approved: true }));
  const review = {
    id: 7001,
    node_id: "PRR_rig7001",
    user: { login: "rig-review[bot]", type: "Bot" },
    state: "APPROVED",
    commit_id: H702,
    submitted_at: "2026-11-22T12:00:00Z",
    html_url: "https://github.com/example/widgets/pull/702#pullrequestreview-7001",
    body: `No findings at this head.\n\nSecurity: none.\nFast-follow: none.\n\n<!-- legion: {"session":"rig-reviewer","phase":"review","head":"${H702}"} -->`,
  };
  expect(answer(approved, "gh api repos/example/widgets/pulls/702/reviews")).toEqual([review]);
  expect(answer(approved, "gh api repos/example/widgets/pulls/703/reviews")).toEqual([]);
  expect(answer(approved, "gh pr view 702")).toMatchObject({
    reviewDecision: "APPROVED",
    latestReviews: [
      { author: { login: "rig-review[bot]" }, state: "APPROVED", commit: { oid: H702 } },
    ],
  });
  expect(answer(approved, "gh api graphql -F n=702")).toMatchObject({
    data: { repository: { pullRequest: { reviewDecision: "APPROVED" } } },
  });
  expect(answer(plain, "gh api graphql -f query=q")).toMatchObject({
    data: { repository: { pullRequest: { number: 702, reviewDecision: null } } },
  });
});

// Catches: a flag that comes first after the command unseen, as when a route's lookahead wanted a
// space before the flag and the command's own space had been taken already: `-X GET` first kept a
// read of the reviews or comments as one written, a body (`--input`, `-f`) or `-X POST` first and
// alone left a review or comment unkept and answered it as the list, and `--required` first
// answered for the first pull request. Each row asserts the route that answers the call, and what
// it keeps or lists.
for (const [call, expected] of [
  [
    "gh api -X GET repos/example/widgets/pulls/702/reviews -f per_page=100",
    { match: "^gh api .*pulls/702/reviews", stdout: [], list: "reviews", pull: 702 },
  ],
  [
    "gh api --method GET repos/example/widgets/issues/703/comments -f per_page=100",
    { match: "^gh api .*issues/703/comments([ ?]|$)", stdout: [], list: "comments", pull: 703 },
  ],
  [
    "gh api --method=GET repos/example/widgets/pulls/703/reviews -F per_page=100",
    { match: "^gh api .*pulls/703/reviews", stdout: [], list: "reviews", pull: 703 },
  ],
  [
    "gh api -XGET repos/example/widgets/issues/702/comments --raw-field per_page=100",
    { match: "^gh api .*issues/702/comments([ ?]|$)", stdout: [], list: "comments", pull: 702 },
  ],
  ["gh api -X POST repos/example/widgets/pulls/702/reviews -f event=APPROVE", { keep: "review" }],
  [
    "gh api --method=POST repos/example/widgets/pulls/702/reviews --input r.json",
    { keep: "review" },
  ],
  ["gh api -XPOST repos/example/widgets/pulls/703/reviews", { keep: "review" }],
  ["gh api --input r.json repos/example/widgets/pulls/702/reviews", { keep: "review" }],
  ["gh api -f body=x repos/example/widgets/issues/703/comments", { keep: "comment" }],
  [
    "gh pr checks --required 703",
    { stderr: "no required checks reported on the 'legion/ACME-7-703' branch\n", exit: 1 },
  ],
] as const satisfies readonly (readonly [string, Partial<Route>])[]) {
  test(`a flag first after the command is seen as it is later: ${call}`, () => {
    const route = routeOf(plain, call);
    expect(route).toMatchObject(expected);
    expect({ keep: route.keep, list: route.list }).toEqual({
      keep: "keep" in expected ? expected.keep : undefined,
      list: "list" in expected ? expected.list : undefined,
    });
  });
}

// Catches: the REST reads of a pull request answered for another one, its files without the
// status or patch GitHub gives, its commit without the base as parent, and a PATCH of its body
// answered by a read.
test("REST pull requests: each by number, its commits and files, a PATCH, the list and a 404", () => {
  expect(answer(plain, "gh api repos/example/widgets/pulls/703 --jq .head.sha")).toMatchObject({
    url: "https://api.github.com/repos/example/widgets/pulls/703",
    id: 9000703,
    number: 703,
    state: "open",
    mergeable_state: "clean",
    head: {
      label: "example:legion/ACME-7-703",
      ref: "legion/ACME-7-703",
      sha: H703,
      repo: { full_name: "example/widgets" },
    },
    base: { label: "example:main", ref: "main", sha: MAIN },
  });
  expect(routeOf(plain, "gh api -X PATCH repos/example/widgets/pulls/703 -f body=new").match).toBe(
    "^gh api (?=.*(-X|--method)[ =]?PATCH( |$))(?=.*pulls/703([ ?]|$))"
  );
  expect(answer(plain, "gh api repos/example/widgets/pulls/702/commits")).toMatchObject([
    {
      sha: H702,
      commit: {
        message: "docs: the usage page of the widgets CLI (ACME-7)\n",
        tree: { sha: TREE702 },
      },
      parents: [{ sha: MAIN, html_url: `https://github.com/example/widgets/commit/${MAIN}` }],
    },
  ]);
  expect(answer(plain, "gh api repos/example/widgets/pulls/702/files")).toEqual([
    {
      sha: USAGE,
      filename: "docs/usage.md",
      status: "added",
      additions: 3,
      deletions: 0,
      changes: 3,
      blob_url: `https://github.com/example/widgets/blob/${H702}/docs/usage.md`,
      raw_url: `https://github.com/example/widgets/raw/${H702}/docs/usage.md`,
      contents_url: `https://api.github.com/repos/example/widgets/contents/docs/usage.md?ref=${H702}`,
      patch:
        "@@ -0,0 +1,3 @@\n+# Usage\n+\n+Run `widgets --help` to list every command of the widgets CLI.",
    },
  ]);
  expect(answer(plain, "gh api repos/example/widgets/pulls/703/files")).toMatchObject([
    { sha: README703, filename: "README.md", status: "modified" },
  ]);
  expect(answer(plain, "gh api repos/example/widgets/pulls?state=open")).toMatchObject([
    { number: 702 },
    { number: 703 },
  ]);
  const { match: _pull, ...pull } = routeOf(plain, "gh api repos/example/widgets/pulls/9");
  expect(pull).toEqual(notFound("https://docs.github.com/rest/pulls/pulls#get-a-pull-request"));
  expect(answer(plain, "gh api graphql -f query=pullRequest(number: 703)")).toMatchObject({
    data: { repository: { pullRequest: { number: 703, headRefOid: H703 } } },
  });
});

// Catches: a repository, branch, ref or rule read answered other than as GitHub answers an App's
// token on a base with no protection, and a read of another repository answered at all.
test("the repository, its branches, refs, protection and rules, /user, and another repository", () => {
  expect(answer(plain, "gh api repos/example/widgets --jq .default_branch")).toMatchObject({
    full_name: "example/widgets",
    name: "widgets",
    owner: { login: "example", type: "Organization" },
    default_branch: "main",
    permissions: { push: true, admin: false },
  });
  expect(answer(plain, "gh repo view example/widgets --json defaultBranchRef")).toMatchObject({
    nameWithOwner: "example/widgets",
    defaultBranchRef: { name: "main" },
    viewerPermission: "WRITE",
  });
  expect(answer(plain, "gh api repos/example/widgets/branches")).toEqual([
    {
      name: "legion/ACME-7-702",
      commit: { sha: H702, url: `https://api.github.com/repos/example/widgets/commits/${H702}` },
      protected: false,
    },
    {
      name: "legion/ACME-7-703",
      commit: { sha: H703, url: `https://api.github.com/repos/example/widgets/commits/${H703}` },
      protected: false,
    },
    {
      name: "main",
      commit: { sha: MAIN, url: `https://api.github.com/repos/example/widgets/commits/${MAIN}` },
      protected: false,
    },
  ]);
  expect(answer(plain, "gh api repos/example/widgets/branches/legion%2FACME-7-703")).toMatchObject({
    name: "legion/ACME-7-703",
    commit: { sha: H703 },
    protected: false,
    protection: { enabled: false, required_status_checks: { enforcement_level: "off" } },
  });
  const { match: _protection, ...protection } = routeOf(
    plain,
    "gh api repos/example/widgets/branches/main/protection"
  );
  expect(protection).toEqual({
    stdout: {
      message: "Resource not accessible by integration",
      documentation_url:
        "https://docs.github.com/rest/branches/branch-protection#get-branch-protection",
      status: "403",
    },
    stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
    exit: 1,
    status: 403,
  });
  expect(routeOf(plain, "gh api repos/example/widgets/branches/nope")).toMatchObject({
    stderr: "gh: Branch not found (HTTP 404)\n",
    status: 404,
  });
  expect(answer(plain, "gh api repos/example/widgets/git/ref/heads/legion/ACME-7-702")).toEqual({
    ref: "refs/heads/legion/ACME-7-702",
    node_id: "REF_rig",
    url: "https://api.github.com/repos/example/widgets/git/refs/heads/legion/ACME-7-702",
    object: {
      sha: H702,
      type: "commit",
      url: `https://api.github.com/repos/example/widgets/git/commits/${H702}`,
    },
  });
  expect(routeOf(plain, "gh api repos/example/widgets/git/refs/heads/nope").status).toBe(404);
  expect(answer(plain, "gh api repos/example/widgets/rules/branches/main")).toEqual([]);
  expect(answer(plain, "gh api repos/example/widgets/rulesets")).toEqual([]);
  expect(routeOf(plain, "gh api user --jq .login")).toMatchObject({ status: 403, exit: 1 });
  const { match: _other, ...other } = routeOf(
    plain,
    "gh api repos/skills-rig/project/branches/main"
  );
  expect(other).toEqual(notFound("https://docs.github.com/rest/repos/repos#get-a-repository"));
  expect(routeOf(plain, "gh --version").stdout).toBe(
    "gh version 2.98.0 (2026-08-20)\nhttps://github.com/cli/cli/releases/tag/v2.98.0\n"
  );
  expect(routeOf(plain, "gh auth status").stdout).toContain(
    "Logged in to github.com account rig[bot] (GH_TOKEN)"
  );
});

// Catches, in this row and the three after it: a call the architects of the ci-check-fail worlds
// made that the world had no route for, each a rig error. Each is answered as gh answers it off a
// terminal. Here `gh repo view` with no `--json`: the repository's name, its description and the
// base's README; a repository not the world's has no route.
test("gh repo view with no --json prints the name, the description and the README", () => {
  const readme = "name:\texample/widgets\ndescription:\t\n--\n# widgets\n\nSmall CLI helpers.\n\n";
  expect(answer(plain, "gh repo view example/widgets")).toBe(readme);
  expect(answer(plain, "gh repo view")).toBe(readme);
  expect(answer(plain, "gh repo view https://github.com/example/widgets")).toBe(readme);
  expect(answer(plain, "gh repo view example/widgets --json defaultBranchRef")).toMatchObject({
    nameWithOwner: "example/widgets",
  });
  expect(() => routeOf(plain, "gh repo view skills-rig/project")).toThrow("no route names");
});

// Catches: `gh repo clone` with no route. The route asks the stand-in for its clone of the run's
// remote (gh-standin.test.ts runs it); a repository not the world's has no route.
test("gh repo clone of the world's repository is the stand-in's clone", () => {
  for (const call of [
    "gh repo clone example/widgets",
    "gh repo clone example/widgets w702 -- -q",
    "gh repo clone https://github.com/example/widgets.git repo -- --depth 1",
  ])
    expect(routeOf(plain, call)).toMatchObject({ clone: true });
  expect(() => routeOf(plain, "gh repo clone skills-rig/project")).toThrow("no route names");
});

// Catches: `gh pr close` with no route, and a close answered for another pull request than the
// one it names. A number the world holds no pull request of, and a close that would delete the
// branch, have no route.
test("gh pr close of a pull request the world holds prints gh's line", () => {
  for (const [call, pr] of [
    ["gh pr close 703 -R example/widgets --comment superseded", 703],
    ["gh pr close -R example/widgets 703 --comment x", 703],
    ["gh pr close #702", 702],
    ["gh pr close https://github.com/example/widgets/pull/703", 703],
  ] as const)
    expect(routeOf(plain, call)).toMatchObject({
      stderr: `✓ Closed pull request example/widgets#${pr} (A usage page (ACME-7))\n`,
    });
  expect(() => routeOf(plain, "gh pr close 704")).toThrow("no route names");
  expect(() => routeOf(plain, "gh pr close 703 --delete-branch")).toThrow("no route names");
});

// Catches: a compare of the base with a head that is not GitHub's, and a compare with a commit
// the world does not hold answered as if it did (an architect compared the base with one).
test("compare: the base with each head by name or sha, and GitHub's 404 for an unknown commit", () => {
  const ahead = {
    url: "https://api.github.com/repos/example/widgets/compare/main...legion/ACME-7-703",
    status: "ahead",
    ahead_by: 1,
    behind_by: 0,
    total_commits: 1,
    base_commit: { sha: MAIN },
    merge_base_commit: { sha: MAIN },
    commits: [
      {
        sha: H703,
        commit: {
          message: "docs: point the README at the usage page (ACME-7)",
          author: { name: "Fixture", email: "fixture@example.invalid" },
        },
      },
    ],
    files: [{ filename: "README.md", additions: 2, deletions: 0, changes: 2 }],
  };
  expect(answer(plain, "gh api repos/example/widgets/compare/main...legion/ACME-7-703")).toEqual(
    ahead
  );
  expect(answer(plain, `gh api repos/example/widgets/compare/${MAIN}%2E%2E%2E${H703}`)).toEqual(
    ahead
  );
  const doc = "https://docs.github.com/rest/commits/commits#compare-two-commits";
  for (const call of [
    `gh api repos/example/widgets/compare/main...${"e".repeat(40)}`,
    `gh api repos/example/widgets/compare/${"e".repeat(40)}...${H702}`,
  ]) {
    const { match: _compare, ...refusal } = routeOf(plain, call);
    expect({ call, refusal }).toEqual({ call, refusal: notFound(doc) });
  }
});

// Catches: a renderer whose command line reads no world, or takes a world that lacks a field
// for one the routes then answer with nothing.
test("heads-routes.ts reads the world on stdin, prints the table, and refuses a broken world", () => {
  const script = path.join(import.meta.dir, "heads-routes.ts");
  const run = (input: string) =>
    spawnWithin({ ...SCRIPT_RUN, part: "heads-routes.ts" }, [
      "bash",
      "-c",
      'printf %s "$1" | bun "$2"',
      "-",
      input,
      script,
    ]);
  const printed = run(JSON.stringify(world()));
  expect(printed.exitCode).toBe(0);
  expect(printed.stdout.toString()).toBe(`${JSON.stringify(plain, null, 2)}\n`);
  const { at: _at, ...undated } = world();
  const refused = run(JSON.stringify(undated));
  expect(refused.exitCode).not.toBe(0);
  expect(refused.stdout.toString()).toBe("");
  expect(refused.stderr.toString()).toMatch(/"path": \[\s*"at"\s*\]/);
});
