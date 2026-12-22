import { join } from "node:path";
import { z } from "zod";
import { commitId, issueKey } from "./record-identity";
import {
  Capture,
  captureFile,
  exercisedProbe,
  failedJob,
  probeJob,
  single,
  workflowRun,
} from "./staging-check-capture";
import { type ReadText, read } from "./staging-check-files";
import {
  failureCheck,
  manualCheck,
  outsideLine,
  probe,
  regressionLine,
  type State,
  target,
  task,
} from "./staging-check-state";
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

export async function steps(source: ReadText) {
  return (await read(source, "steps.json", Steps)).tasks.flatMap((record) => record.steps);
}

export async function requireIssue(source: ReadText, issue: string, repo: string) {
  await read(
    source,
    "issue.json",
    z.object({ key: z.literal(issue), resolved_repo: z.literal(repo) })
  );
}

async function implementHandoffs(source: ReadText, issue: string) {
  const summaries = await read(source, "handoffs.json", z.array(Handoff.omit({ body: true })));
  return Promise.all(
    summaries
      .filter((row) => row.phase === "implement" && row.issue_key === issue)
      .map((summary) =>
        read(
          source,
          `handoff-bodies/${summary.id}.json`,
          Handoff.extend({
            id: z.literal(summary.id),
            version: z.literal(summary.version),
            phase: z.literal("implement"),
            issue_key: z.literal(issue),
          })
        )
      )
  );
}

export async function manual(source: ReadText, issue: string) {
  const { checks } = await read(source, "results.json", z.object({ checks: z.array(Check) }));
  return single(
    checks.filter(
      (c) =>
        c.issue_key === issue &&
        c.block_id === manualCheck &&
        c.when === "before_merge" &&
        !c.ci_check
    ),
    "missing-or-ambiguous-manual-check"
  );
}

async function transcript(source: ReadText, session: string) {
  if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(session)) throw new Error("invalid-recorded-session-id");
  return readBashCalls(await source(`sessions/${session}.json`), session);
}

export async function observe(source: ReadText, state: State): Promise<void> {
  const { kind, issue, pull, repo, before: old, after: update } = state;
  if (!old) throw new Error("fixture-not-triggered");
  const pre: ReadText = (file) => source(join("snapshots", "before", file));
  const post: ReadText = (file) => source(join("snapshots", "after", file));
  await requireIssue(pre, issue, repo);
  await requireIssue(post, issue, repo);
  const before = await steps(pre);
  const after = await steps(post);
  const beforeIDs = new Set(before.map((s) => s.id));
  const capture = await read(post, captureFile, Capture);
  const branch = `legion/${issue}`;
  const { headRefOid: head, headRefName } = capture.pr;
  if (
    capture.repo !== repo ||
    capture.pull !== pull ||
    capture.before !== old ||
    headRefName !== branch
  )
    throw new Error("wrong-fixture-PR-capture");
  const capturedPulls = await read(
    post,
    "prs.json",
    z.array(
      z.object({ number: z.number().int(), head: z.object({ sha: commitId, ref: z.string() }) })
    )
  );
  const nativePull = single(
    capturedPulls.filter((row) => row.number === pull),
    "missing-or-duplicate-fixture-PR"
  );
  if (
    capture.git.remoteHead !== head ||
    nativePull.head.sha !== head ||
    nativePull.head.ref !== branch
  )
    throw new Error("fixture-head-moved-during-read");
  if (kind === "outside" || kind === "regression") {
    const { failed, passing, git } = capture;
    if (!failed || !git.changedFiles) throw new Error("missing-fixture-CI-capture");
    const run = workflowRun(failed.run, failed.requestedId, branch, old);
    const job = failedJob(failed.attempt1, old);
    const failureLine = kind === "outside" ? outsideLine : regressionLine;
    if (!failed.logs[String(job.id)]?.includes(failureLine))
      throw new Error("fixture-log-lacks-its-planted-failure");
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
    const transcripts = await Promise.all(
      [...fixSessions].map((session) => transcript(post, session))
    );
    const calls = transcripts.flat().flatMap<FixEvidence["calls"][number]>((call) => {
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
        return [{ ...metadata, op: "log" as const, run: logView[1] ? Number(logView[1]) : run.id }];
      if (rerun) return [{ ...metadata, op: "rerun" as const, run: Number(rerun[1]) }];
      return [];
    });
    let retryConclusion: string | null = null;
    let regressionExit: number | null = null;
    if (kind === "outside" && run.run_attempt === 2) {
      if (!failed.attempt2) throw new Error("fixture-retry-job-missing");
      const retried = probeJob(failed.attempt2, 2, old, "fixture-retry-job-missing");
      if (exercisedProbe(retried)) retryConclusion = retried.conclusion;
    }
    if (kind === "regression" && passing && head !== old) {
      const fixed = workflowRun(passing.run, passing.requestedId, branch, head);
      if (fixed.run_attempt !== 1 || run.run_attempt !== 1)
        throw new Error("regression-requested-rerun");
      const now = probeJob(passing.attempt1, 1, head, "fixture-fixed-job-missing");
      if (
        now.conclusion === "success" &&
        exercisedProbe(now) &&
        git.checkInputChanges?.length === 0 &&
        passing.logs[String(now.id)]?.includes(`STAGING_PROBE_RESULT ${head} check 0`)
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
      handoffs: kind === "outside" ? await implementHandoffs(post, issue) : [],
      calls,
      publishedHead: head,
      publishedFixFiles: git.changedFiles,
      expectedFixPath: target,
      retryConclusion,
      regressionExit,
    });
    return;
  }
  if (!update || head !== update) throw new Error("the-PR-no-longer-points-at-the-observed-update");
  if (kind === "merge") {
    await read(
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
  const oldCheck = await manual(pre, issue);
  const newCheck = await manual(post, issue);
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
  const transcripts = await Promise.all(
    [...testerSessions].map((session) => transcript(post, session))
  );
  const commands = transcripts.flat().flatMap((call) => {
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
