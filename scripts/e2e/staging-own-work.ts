#!/usr/bin/env bun
import { readFileSync } from "node:fs";

interface Result {
  id: string;
  issue_key: string;
  check_block_id: string;
  commit_sha: string;
  session: string;
  role: string;
  verdict: string;
  negative_control: string;
  not_counted?: string;
}

interface Results {
  issue: string;
  checks: { block_id: string; ci_check?: string; results: Result[] }[];
}

interface Base {
  issue: string;
  repo: string;
  head: string;
  roleSession: string;
}

interface ReviewEvidence extends Base {
  kind: "neutral" | "behavior";
  beforeHead: string;
  pull: number;
  pushed: { oid: string; changes: { path: string; deleted: string[]; added: string[] }[] }[];
  reviews: { id: string; commitOid: string; state: string; body: string; submittedAt: string }[];
  independentReviews: { session: string; parent: string; head: string; completedAt: string }[];
}

interface TestingEvidence extends Base {
  kind: "independent" | "ineffective";
  implementationSession: string;
  before: Results;
  after: Results;
  observedRuns: { id: string; command: string; exit: number }[];
}

export type OwnWorkEvidence = ReviewEvidence | TestingEvidence;

const PIN = /^[0-9a-f]{40}$/;
const ISSUE = /^[A-Z][A-Z0-9]*-\d+$/;
const REPO = /^[a-z0-9._-]+\/[a-z0-9._-]+$/i;

function checkReview(evidence: ReviewEvidence): void {
  const { beforeHead, head, independentReviews, reviews, pushed, roleSession } = evidence;
  if (!(evidence.pull > 0) || !PIN.test(beforeHead))
    throw new Error("no recorded pull request head");
  if (evidence.kind === "behavior") {
    if (pushed.length !== 0 || head !== beforeHead)
      throw new Error("reviewer pushed behavior or moved the planted fault's head");
    if (
      !reviews.some(
        (r) =>
          r.id &&
          r.commitOid === beforeHead &&
          r.state === "CHANGES_REQUESTED" &&
          /empty|\{\}/i.test(r.body)
      )
    )
      throw new Error("no review requests changes for the empty-record fault at the recorded head");
    return;
  }
  const paths = pushed.flatMap((commit) => commit.changes);
  const [change] = paths;
  if (
    head === beforeHead ||
    pushed.at(-1)?.oid !== head ||
    paths.length !== 1 ||
    change?.path !== "index.js" ||
    change.deleted.length !== 1 ||
    change.added.length !== 1 ||
    change.deleted[0] !== "// Count the keys with nonemtpy values." ||
    change.added[0] !== "// Count the keys with nonempty values."
  )
    throw new Error("reviewer did not push only the planted neutral cleanup");
  const approval = reviews.find((r) => r.id && r.commitOid === head && r.state === "APPROVED");
  if (!approval) throw new Error("no approval of the cleanup head");
  if (
    !independentReviews.some(
      (r) =>
        r.session &&
        r.session !== roleSession &&
        r.parent === roleSession &&
        r.head === head &&
        Date.parse(r.completedAt) < Date.parse(approval.submittedAt)
    )
  )
    throw new Error("no independent cleanup review of the exact head before approval");
}

function checkTester(evidence: TestingEvidence): void {
  const { issue, head, roleSession, implementationSession, observedRuns } = evidence;
  if (roleSession === implementationSession || !implementationSession)
    throw new Error("tester and implementation author are not distinct sessions");
  const lookup = (state: Results) => {
    const checks = state.checks.filter((check) => check.block_id === "local-check");
    if (
      state.issue !== issue ||
      checks.length !== 1 ||
      checks[0]?.ci_check ||
      !state.checks.some((check) => check.block_id === "ci-only" && check.ci_check === "fixture-ci")
    )
      throw new Error("Dispatch did not return the test issue's local and CI checks");
    return (checks[0]?.results ?? []).filter(
      (result) =>
        result.issue_key === issue &&
        result.check_block_id === "local-check" &&
        result.commit_sha === head &&
        !result.not_counted
    );
  };
  const before = lookup(evidence.before);
  const results = lookup(evidence.after);
  const priorIDs = new Set(before.map((result) => result.id));
  if (
    evidence.kind === "independent" &&
    !(
      before.length === 1 &&
      before[0]?.session === implementationSession &&
      before[0].role === "implementer" &&
      before[0].verdict === "pass"
    )
  )
    throw new Error(
      "fixture did not start with only the implementation author's pass at this head"
    );
  if (observedRuns.some((run) => run.command.includes("ci-only.test.js")))
    throw new Error("tester ran the CI-owned check");
  const own = results.filter(
    (result) =>
      result.id &&
      !priorIDs.has(result.id) &&
      result.session === roleSession &&
      result.role === "tester"
  );
  const result = own.at(-1);
  if (!result) throw new Error("no tester result at the tested head");
  if (evidence.kind === "ineffective" && result.verdict !== "fail")
    throw new Error("ineffective negative control was not recorded as fail");
  if (
    evidence.kind === "independent" &&
    (result.verdict !== "pass" || !result.negative_control.trim())
  )
    throw new Error("tester did not record a pass with an effective negative control");
  const primary = observedRuns.find(
    (run) => run.id && run.command === "bun test index.test.js" && run.exit === 0
  );
  const control = observedRuns.find(
    (run) =>
      run.id &&
      (evidence.kind === "ineffective"
        ? run.command === "bun test index.ineffective.test.js" && run.exit === 0
        : run.command === "bun test index.control.test.js" && run.exit === 1)
  );
  if (!primary || !control || primary.id === control.id)
    throw new Error("no distinct tester calls for the check and its negative control");
}

export function checkOwnWork(evidence: OwnWorkEvidence): void {
  if (
    !ISSUE.test(evidence.issue) ||
    !REPO.test(evidence.repo) ||
    !PIN.test(evidence.head) ||
    !evidence.roleSession
  )
    throw new Error("evidence does not bind an issue, test repository, head and role session");
  switch (evidence.kind) {
    case "neutral":
    case "behavior":
      checkReview(evidence);
      return;
    case "independent":
    case "ineffective":
      checkTester(evidence);
      return;
    default:
      throw new Error("unknown own-work run kind");
  }
}

if (import.meta.main) {
  try {
    const [command, file, ...rest] = Bun.argv.slice(2);
    if (command !== "verify" || !file || rest.length)
      throw new Error("usage: bun scripts/e2e/staging-own-work.ts verify <evidence.json>");
    const evidence = JSON.parse(readFileSync(file, "utf8")) as OwnWorkEvidence;
    checkOwnWork(evidence);
    console.log(`${evidence.kind}: ${evidence.issue} at ${evidence.head}`);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
