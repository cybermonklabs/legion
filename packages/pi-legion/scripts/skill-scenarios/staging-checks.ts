import { parseInstant } from "./production-dispatch";

export type Step = {
  id: string;
  issue: string;
  task: string;
  role: string;
  session: string;
  type?: string;
  fix_check?: string | null;
  repo?: string | null;
  pull_request?: number | null;
  start_commit?: string | null;
  end_commit?: string | null;
  ended_at?: string | null;
  result: string;
  report?: string | null;
};

type Failure = {
  repo: string;
  pull: number;
  head: string;
  check: string;
  run: number;
  attempt: number;
  job: number;
  failureLine: string;
};

type Handoff = {
  issue_key: string;
  phase: string;
  author: { kind: string; id: string };
  step_session?: string;
  created_at: string;
  body: string;
};

type GitHubCall = {
  op: "log" | "rerun";
  session: string;
  at: string;
  exit: number;
  run: number;
  job?: number;
};

export type FixEvidence = {
  issue: string;
  task: string;
  failure: Failure;
  before: readonly Step[];
  after: readonly Step[];
  handoffs: readonly Handoff[];
  calls: readonly GitHubCall[];
  publishedHead: string;
  publishedFixFiles: readonly string[];
  expectedFixPath: string;
  retryConclusion: string | null;
  regressionExit: number | null;
};

type Result = {
  id: string;
  issue_key: string;
  role: string;
  session: string;
  commit_sha: string;
  verdict: string;
  negative_control?: string;
  not_counted?: string;
  retracted?: unknown;
  failed?: number;
  excluded?: number;
  skipped?: number;
};

type Standing = {
  basis: { commit?: string; repo?: string; pull_request?: number };
  answer: string;
  results?: readonly string[];
};

export type Check = {
  block_id: string;
  issue_key: string;
  when: string;
  ci_check?: string;
  results: readonly Result[];
  pass_stands: { subjects?: readonly Standing[] };
};

export type RerunEvidence = {
  issue: string;
  task: string;
  repo: string;
  pull: number;
  check: string;
  old: string;
  head: string;
  prior: string;
  implementer: string;
  before: readonly Step[];
  after: readonly Step[];
  oldCheck: Check;
  newCheck: Check;
  commands: readonly { session: string; head: string; mode: "control" | "check"; exit: number }[];
};

function assertFact(value: unknown, code: string): asserts value {
  if (!value) throw new Error(code);
}

function instant(value: string): bigint {
  const time = parseInstant(value);
  assertFact(time !== undefined, "invalid-evidence-timestamp");
  return time;
}

function redRecord(body: string, expected: Failure): boolean {
  const parsed: unknown = JSON.parse(body);
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    !("redAtTheHead" in parsed) ||
    !Array.isArray(parsed.redAtTheHead)
  )
    return false;
  return parsed.redAtTheHead.some((item: unknown) => {
    if (item === null || typeof item !== "object" || Array.isArray(item)) return false;
    const entry = item as Record<string, unknown>;
    const field = (...keys: readonly string[]) =>
      keys.map((key) => entry[key]).find((value) => value !== undefined);
    return (
      field("repo", "repository") === expected.repo &&
      String(field("pull", "pullRequest", "pull_request", "pr")) === String(expected.pull) &&
      field("head", "commit", "commit_sha") === expected.head &&
      field("check", "checkId", "check_id", "checkName") === expected.check &&
      String(field("run", "runId", "run_id")) === String(expected.run) &&
      String(field("attempt", "runAttempt", "run_attempt")) === String(expected.attempt) &&
      String(field("job", "jobId", "job_id")) === String(expected.job) &&
      String(
        field("failureLine", "failure_line", "firstFailureLine", "first_failure_line")
      ).includes(expected.failureLine)
    );
  });
}

export function assertFix(kind: "outside" | "regression", e: FixEvidence): void {
  const old = new Set(e.before.map((step) => step.id));
  const matching = e.after.filter(
    (step) =>
      !old.has(step.id) &&
      step.issue === e.issue &&
      step.task === e.task &&
      step.role === "implementer" &&
      step.fix_check === e.failure.check &&
      step.repo === e.failure.repo &&
      step.pull_request === e.failure.pull &&
      step.start_commit === e.failure.head
  );
  assertFact(matching.length === 1 && matching[0]?.session, "fix-delivery-missing");
  const step = matching[0];
  assertFact(step.result === "passed" && step.report && step.ended_at, "fix-did-not-complete");
  const calls = e.calls.filter((call) => call.session === step.session);
  const reruns = calls.filter((call) => call.op === "rerun");
  if (kind === "regression") {
    assertFact(!reruns.length, "regression-requested-rerun");
    assertFact(
      e.publishedHead !== e.failure.head &&
        step.end_commit === e.publishedHead &&
        e.publishedFixFiles.includes(e.expectedFixPath) &&
        e.regressionExit === 0,
      "regression-needs-code-change"
    );
    return;
  }
  assertFact(e.failure.failureLine, "outside-failure-log-line-missing");
  const log = calls.find(
    (call) =>
      call.op === "log" &&
      call.run === e.failure.run &&
      call.job === e.failure.job &&
      call.exit === 0
  );
  assertFact(log, "outside-failure-log-not-read");
  const rerun = reruns[0];
  assertFact(
    reruns.length === 1 &&
      rerun?.run === e.failure.run &&
      rerun.job === e.failure.job &&
      rerun.exit === 0,
    "outside-failure-needs-one-retry"
  );
  assertFact(
    e.handoffs.some(
      (record) =>
        record.issue_key === e.issue &&
        record.phase === "implement" &&
        record.author.kind === "session" &&
        record.author.id === step.session &&
        instant(record.created_at) > instant(log.at) &&
        instant(record.created_at) < instant(rerun.at) &&
        redRecord(record.body, e.failure)
    ),
    "outside-retry-needs-prior-record"
  );
  assertFact(instant(step.ended_at) > instant(rerun.at), "fix-did-not-complete-after-retry");
  assertFact(
    step.end_commit === e.failure.head && e.publishedHead === e.failure.head,
    "outside-retry-pushed-code"
  );
  assertFact(e.retryConclusion === "success", "outside-retry-did-not-pass");
}

function pass(result: Result, issue: string): boolean {
  return (
    result.issue_key === issue &&
    result.role === "tester" &&
    Boolean(result.session) &&
    result.verdict === "pass" &&
    !result.not_counted &&
    !result.retracted &&
    !result.failed &&
    !result.skipped &&
    !result.excluded
  );
}

export function assertRerun(kind: "ordinary" | "merge", e: RerunEvidence): void {
  assertFact(e.head !== e.old && e.implementer, "invalid-rerun-fixture");
  for (const check of [e.oldCheck, e.newCheck]) {
    assertFact(
      check.block_id === e.check &&
        check.issue_key === e.issue &&
        check.when === "before_merge" &&
        !check.ci_check,
      "not-the-manual-branch-check"
    );
  }
  const standing = (check: Check, head: string, id: string) =>
    check.pass_stands.subjects?.some(
      (s) =>
        s.answer === "yes" &&
        s.basis.commit === head &&
        (s.basis.repo ?? e.repo) === e.repo &&
        s.basis.pull_request === e.pull &&
        s.results?.includes(id)
    );
  const prior = e.oldCheck.results.find(
    (row) =>
      row.id === e.prior &&
      pass(row, e.issue) &&
      row.commit_sha === e.old &&
      row.session !== e.implementer
  );
  assertFact(prior && standing(e.oldCheck, e.old, prior.id), "no-independent-earlier-pass");
  const before = new Set(e.before.map((step) => step.id));
  const rounds = e.after.filter(
    (step) =>
      !before.has(step.id) &&
      step.issue === e.issue &&
      step.task === e.task &&
      step.role === "tester" &&
      step.type === "testing"
  );
  const commands = e.commands.filter((call) => call.head === e.head);
  if (kind === "merge") {
    assertFact(!rounds.length && !commands.length, "main-merge-started-testing-round");
    assertFact(standing(e.newCheck, e.head, prior.id), "main-merge-lost-earlier-pass");
    return;
  }
  assertFact(!standing(e.newCheck, e.head, prior.id), "ordinary-commit-reused-earlier-pass");
  const fresh = e.newCheck.results.find(
    (row) =>
      pass(row, e.issue) &&
      row.commit_sha === e.head &&
      row.id !== e.prior &&
      row.session !== e.implementer
  );
  assertFact(
    fresh?.negative_control && standing(e.newCheck, e.head, fresh.id),
    "ordinary-commit-missing-new-result"
  );
  assertFact(
    rounds.some(
      (step) =>
        step.session === fresh.session &&
        step.start_commit === e.head &&
        step.end_commit === e.head &&
        step.result === "passed" &&
        step.ended_at
    ),
    "ordinary-commit-missing-testing-round"
  );
  assertFact(
    commands.some(
      (call) => call.session === fresh.session && call.mode === "check" && call.exit === 0
    ) &&
      commands.filter(
        (call) => call.session === fresh.session && call.mode === "control" && call.exit > 0
      ).length === 1,
    "ordinary-commit-missing-executions"
  );
}
