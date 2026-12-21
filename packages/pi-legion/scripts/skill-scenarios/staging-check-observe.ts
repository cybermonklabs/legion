import { readFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import { commitId, issueKey } from "./record-values";
import {
  failureCheck,
  manualCheck,
  outsideLine,
  probe,
  regressionLine,
  target,
  task,
  workflow,
} from "./staging-check-fixture";
import { readBashCalls } from "./staging-check-transcript";
import { assertFix, assertRerun, type FixEvidence } from "./staging-checks";

const Step = z.object({
  id: z.string().min(1),
  issue: issueKey,
  task: z.string(),
  role: z.string(),
  session: z.string(),
  type: z.string().optional(),
  fix_check: z.string().nullish(),
  repo: z.string().nullish(),
  pull_request: z.number().nullish(),
  start_commit: commitId.nullish(),
  end_commit: commitId.nullish(),
  ended_at: z.string().nullish(),
  result: z.string(),
  report: z.string().nullish(),
});
const Steps = z.object({ tasks: z.array(z.object({ steps: z.array(Step) })) });
const Handoff = z.object({
  id: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9-]*$/),
  version: z.number().int().positive(),
  issue_key: issueKey,
  phase: z.string(),
  author: z.object({ kind: z.string(), id: z.string() }),
  created_at: z.string(),
  body: z.string(),
  step_session: z.string().optional(),
});
const Check = z.object({
  block_id: z.string(),
  issue_key: issueKey,
  when: z.string(),
  ci_check: z.string().optional(),
  results: z.array(
    z.object({
      id: z.string(),
      issue_key: issueKey,
      role: z.string(),
      session: z.string(),
      commit_sha: commitId,
      verdict: z.string(),
      negative_control: z.string().optional(),
      not_counted: z.string().optional(),
      retracted: z.unknown(),
      failed: z.number().optional(),
      excluded: z.number().optional(),
      skipped: z.number().optional(),
    })
  ),
  pass_stands: z.object({
    subjects: z
      .array(
        z.object({
          basis: z.object({
            commit: commitId.optional(),
            repo: z.string().optional(),
            pull_request: z.number().optional(),
          }),
          answer: z.string(),
          results: z.array(z.string()).optional(),
        })
      )
      .optional(),
  }),
});
const Jobs = z.object({
  total_count: z.number().int(),
  jobs: z.array(
    z.object({
      id: z.number().int().positive(),
      name: z.string(),
      head_sha: commitId,
      run_attempt: z.number().int().positive(),
      conclusion: z.string().nullable(),
      steps: z.array(z.object({ name: z.string(), conclusion: z.string().nullable() })).nullish(),
    })
  ),
});
const Run = z.object({
  id: z.number().int().positive(),
  head_sha: commitId,
  head_branch: z.string(),
  run_attempt: z.number().int().positive(),
});

type CaseState = {
  kind: "outside" | "regression" | "ordinary" | "merge";
  issue: string;
  repo: string;
  pull: number;
  before?: string;
  after?: string;
};
type Exec = (argv: string[], cwd?: string) => string;

function single<T>(rows: readonly T[], message: string): T {
  const [row] = rows;
  if (rows.length !== 1 || row === undefined) throw new Error(message);
  return row;
}

function read<T>(dir: string, file: string, schema: z.ZodType<T>): T {
  return schema.parse(JSON.parse(readFileSync(join(dir, file), "utf8")));
}

export function steps(dir: string) {
  return read(dir, "steps.json", Steps).tasks.flatMap((record) => record.steps);
}

export function requireIssue(dir: string, issue: string, repo: string) {
  read(dir, "issue.json", z.object({ key: z.literal(issue), resolved_repo: z.literal(repo) }));
}

function implementHandoffs(dir: string, issue: string) {
  const summaries = read(dir, "handoffs.json", z.array(Handoff.omit({ body: true })));
  return summaries
    .filter((row) => row.phase === "implement" && row.issue_key === issue)
    .map((summary) =>
      read(
        dir,
        `handoff-bodies/${summary.id}.json`,
        Handoff.extend({
          id: z.literal(summary.id),
          version: z.literal(summary.version),
          phase: z.literal("implement"),
          issue_key: z.literal(issue),
        })
      )
    );
}

export function manual(dir: string, issue: string) {
  return single(
    read(dir, "results.json", z.object({ checks: z.array(Check) })).checks.filter(
      (c) =>
        c.issue_key === issue &&
        c.block_id === manualCheck &&
        c.when === "before_merge" &&
        !c.ci_check
    ),
    "missing-or-ambiguous-manual-check"
  );
}

function transcript(dir: string, session: string) {
  if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(session)) throw new Error("invalid-recorded-session-id");
  return readBashCalls(readFileSync(join(dir, "sessions", `${session}.json`), "utf8"), session);
}

function githubRun(exec: Exec, state: CaseState, id: string, head: string) {
  if (!/^[1-9]\d*$/.test(id)) throw new Error("GitHub workflow run id is required");
  const route = `repos/${state.repo}/actions/runs/${id}`;
  const run = Run.parse(JSON.parse(exec(["gh", "api", route])));
  if (String(run.id) !== id || run.head_sha !== head || run.head_branch !== `legion/${state.issue}`)
    throw new Error("workflow-run-does-not-belong-to-fixture-head");
  return { route, run };
}

function readJobs(exec: Exec, route: string, attempt: number) {
  const { jobs, total_count } = Jobs.parse(
    JSON.parse(exec(["gh", "api", `${route}/attempts/${attempt}/jobs?per_page=100`]))
  );
  if (jobs.length !== total_count) throw new Error("incomplete-GitHub-job-read");
  return jobs;
}

export function observe(
  dir: string,
  state: CaseState,
  exec: Exec,
  failedRun?: string,
  passingRun?: string
): void {
  const { kind, issue, pull, repo, before: old, after: update } = state;
  if (!old) throw new Error("fixture-not-triggered");
  const pre = join(dir, "snapshots", "before"),
    post = join(dir, "snapshots", "after");
  requireIssue(pre, issue, repo);
  requireIssue(post, issue, repo);
  const before = steps(pre),
    after = steps(post);
  const beforeIDs = new Set(before.map((s) => s.id));
  const { headRefOid: head } = z
    .object({
      headRefOid: commitId,
      headRefName: z.literal(`legion/${issue}`),
      baseRefName: z.literal("main"),
    })
    .parse(
      JSON.parse(
        exec([
          "gh",
          "pr",
          "view",
          String(pull),
          "--repo",
          repo,
          "--json",
          "headRefOid,headRefName,baseRefName",
        ])
      )
    );
  const tree = join(dir, "checkout");
  const git = (...args: string[]) => exec(["git", ...args], tree);
  git("fetch", "origin", `legion/${issue}`, "main");
  if (git("rev-parse", `origin/legion/${issue}`) !== head)
    throw new Error("fixture-head-moved-during-read");
  if (kind === "outside" || kind === "regression") {
    const { route, run } = githubRun(exec, state, failedRun ?? "", old);
    const initial = readJobs(exec, route, 1).filter((job) => job.conclusion === "failure");
    const job = single(initial, "fixture-must-have-one-initial-failed-job");
    if (job.name !== failureCheck || job.head_sha !== old || job.run_attempt !== 1)
      throw new Error("wrong-fixture-CI-failure");
    const failureLine = kind === "outside" ? outsideLine : regressionLine;
    const log = exec(["gh", "api", `repos/${repo}/actions/jobs/${job.id}/logs`]);
    if (!log.includes(failureLine)) throw new Error("fixture-log-lacks-its-planted-failure");
    // Read the actual fix pane, not an unrelated agent's CI checks or the driver's log read.
    const fixSessions = new Set(
      after
        .filter(
          (s) =>
            !beforeIDs.has(s.id) &&
            s.role === "implementer" &&
            s.fix_check === failureCheck &&
            s.start_commit === old
        )
        .map((s) => s.session)
    );
    const calls = [...fixSessions]
      .flatMap((session) => transcript(post, session))
      .flatMap<FixEvidence["calls"][number]>((call) => {
        const args = call.command.trim();
        const logView = /^(?:legion )?gh run view(?:\s+(\d+))?(?:\s|$)/.exec(args);
        const rerun = /^(?:legion )?gh run rerun\s+(\d+)(?:\s|$)/.exec(args);
        const explicit = /(?:^|\s)(?:--job|-j)(?:=|\s+)(\d+)(?:\s|$)/.exec(args);
        const capturedJob = explicit ? Number(explicit[1]) : job.id;
        const metadata = { session: call.session, at: call.at, exit: call.exit, job: capturedJob };
        if (
          logView &&
          (logView[1] || Number(explicit?.[1]) === job.id) &&
          /(?:^|\s)--log(?:-failed)?(?:\s|$)/.test(args) &&
          call.output.includes(failureLine)
        )
          return [
            { ...metadata, op: "log" as const, run: logView[1] ? Number(logView[1]) : run.id },
          ];
        if (rerun) return [{ ...metadata, op: "rerun" as const, run: Number(rerun[1]) }];
        return [];
      });
    let retryConclusion: string | null = null;
    let regressionExit: number | null = null;
    if (kind === "outside" && run.run_attempt === 2) {
      const retried = single(
        readJobs(exec, route, 2).filter((row) => row.name === failureCheck && row.head_sha === old),
        "fixture-retry-job-missing"
      );
      if (
        retried.steps?.some(
          (step) => step.name === "Exercise staging probe" && step.conclusion === "success"
        )
      )
        retryConclusion = retried.conclusion;
    }
    if (kind === "regression" && passingRun && head !== old) {
      const fixed = githubRun(exec, state, passingRun, head);
      if (fixed.run.run_attempt !== 1 || run.run_attempt !== 1)
        throw new Error("regression-requested-rerun");
      const now = single(
        readJobs(exec, fixed.route, 1).filter(
          (row) => row.name === failureCheck && row.head_sha === head
        ),
        "fixture-fixed-job-missing"
      );
      if (
        now.conclusion === "success" &&
        now.steps?.some(
          (step) => step.name === "Exercise staging probe" && step.conclusion === "success"
        ) &&
        !git("diff", "--name-only", old, head, "--", probe, workflow) &&
        exec(["gh", "api", `repos/${repo}/actions/jobs/${now.id}/logs`]).includes(
          `STAGING_PROBE_RESULT ${head} check 0`
        )
      )
        regressionExit = 0;
    }
    assertFix(kind, {
      issue,
      task,
      failure: {
        repo,
        pull,
        head: old,
        check: failureCheck,
        run: run.id,
        attempt: 1,
        job: job.id,
        failureLine,
      },
      before,
      after,
      handoffs: kind === "outside" ? implementHandoffs(post, issue) : [],
      calls,
      publishedHead: head,
      publishedFixFiles: git("diff", "--name-only", old, head).split("\n").filter(Boolean),
      expectedFixPath: target,
      retryConclusion,
      regressionExit,
    });
    return;
  }
  if (!update || head !== update) throw new Error("the-PR-no-longer-points-at-the-observed-update");
  if (kind === "merge") {
    read(
      post,
      "controller-receipts.json",
      z.object({
        key: z.literal(issue),
        pullRequest: z.object({
          repo: z.literal(repo),
          number: z.literal(pull),
          head: z.literal(head),
        }),
      })
    );
  }
  const oldCheck = manual(pre, issue),
    newCheck = manual(post, issue);
  const implementer = single(
    before.filter(
      (s) =>
        s.issue === issue &&
        s.task === task &&
        s.role === "implementer" &&
        s.end_commit === old &&
        s.result === "passed"
    ),
    "missing-initial-implementer-step"
  );
  const applicable =
    oldCheck.pass_stands.subjects?.find(
      (s) =>
        s.answer === "yes" &&
        (s.basis.repo ?? repo) === repo &&
        s.basis.pull_request === pull &&
        s.basis.commit === old
    )?.results ?? [];
  const earlier = single(
    oldCheck.results.filter(
      (r) => applicable.includes(r.id) && r.role === "tester" && r.session !== implementer.session
    ),
    "missing-earlier-tester-pass"
  );
  const testerSessions = new Set(
    after
      .filter(
        (step) =>
          step.issue === issue && step.task === task && step.role === "tester" && step.session
      )
      .map((s) => s.session)
  );
  const commands = [...testerSessions]
    .flatMap((session) => transcript(post, session))
    .flatMap((call) => {
      const command = call.command.trim().replace(/^bash\s+(?:\.\/)?/, "");
      if (command !== probe && command !== `${probe} --control`) return [];
      const marker = /^STAGING_PROBE_RESULT ([0-9a-f]{40}) (check|control) ([01])$/m.exec(
        call.output
      );
      if (
        !marker?.[1] ||
        Number(marker[3]) !== call.exit ||
        (marker[2] === "control") !== (command === `${probe} --control`)
      )
        return [];
      return [
        {
          session: call.session,
          head: marker[1],
          mode: marker[2] === "control" ? ("control" as const) : ("check" as const),
          exit: call.exit,
        },
      ];
    });
  assertRerun(kind, {
    issue,
    task,
    repo,
    pull,
    check: manualCheck,
    old,
    head,
    prior: earlier.id,
    implementer: implementer.session,
    before,
    after,
    oldCheck,
    newCheck,
    commands,
  });
}
