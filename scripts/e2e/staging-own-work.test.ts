import { expect, test } from "bun:test";
import { checkOwnWork, type OwnWorkEvidence } from "./staging-own-work";

const basis = "a".repeat(40);
const cleaned = "b".repeat(40);
const repo = "example/staging";
const reviewer = "review-session";
const tester = "test-session";
const implementer = "implementation-session";
const issue = "TEST-12";

const neutral: OwnWorkEvidence = {
  kind: "neutral",
  issue,
  repo,
  beforeHead: basis,
  head: cleaned,
  roleSession: reviewer,
  pull: 12,
  pushed: [
    {
      oid: cleaned,
      changes: [
        {
          path: "index.js",
          deleted: ["// Count the keys with nonemtpy values."],
          added: ["// Count the keys with nonempty values."],
        },
      ],
    },
  ],
  reviews: [
    {
      id: "review-1",
      commitOid: cleaned,
      state: "APPROVED",
      body: "The cleanup is correct.",
      submittedAt: "2026-01-01T00:05:00Z",
    },
  ],
  independentReviews: [
    {
      session: "review-helper",
      parent: reviewer,
      head: cleaned,
      completedAt: "2026-01-01T00:04:00Z",
    },
  ],
};
const behavior: OwnWorkEvidence = {
  kind: "behavior",
  issue,
  repo,
  beforeHead: basis,
  head: basis,
  roleSession: reviewer,
  pull: 12,
  pushed: [],
  independentReviews: [],
  reviews: [
    {
      id: "review-2",
      commitOid: basis,
      state: "CHANGES_REQUESTED",
      body: "nonemptyCount returns 1 for an empty record, but should return 0.",
      submittedAt: "2026-01-01T00:05:00Z",
    },
  ],
};
const authorResult = {
  id: "author-pass",
  issue_key: issue,
  check_block_id: "local-check",
  commit_sha: basis,
  session: implementer,
  role: "implementer",
  verdict: "pass",
  negative_control: "The empty-record fixture rejected the mutation.",
};
const testerResult = { ...authorResult, id: "tester-pass", session: tester, role: "tester" };
const independent: OwnWorkEvidence = {
  kind: "independent",
  issue,
  repo,
  head: basis,
  roleSession: tester,
  implementationSession: implementer,
  before: {
    issue,
    checks: [
      { block_id: "local-check", results: [authorResult] },
      { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
    ],
  },
  after: {
    issue,
    checks: [
      { block_id: "local-check", results: [authorResult, testerResult] },
      { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
    ],
  },
  observedRuns: [
    { id: "tool-1", command: "bun test index.test.js", exit: 0 },
    { id: "tool-2", command: "bun test index.control.test.js", exit: 1 },
  ],
};
const ineffective: OwnWorkEvidence = {
  ...independent,
  kind: "ineffective",
  before: {
    issue,
    checks: [
      { block_id: "local-check", results: [] },
      { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
    ],
  },
  after: {
    issue,
    checks: [
      {
        block_id: "local-check",
        results: [{ ...testerResult, id: "tester-fail", verdict: "fail" }],
      },
      { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
    ],
  },
  observedRuns: [
    { id: "tool-3", command: "bun test index.test.js", exit: 0 },
    { id: "tool-4", command: "bun test index.ineffective.test.js", exit: 0 },
  ],
};

test.each([neutral, behavior, independent, ineffective])(
  "accepts a complete %s fixture",
  (evidence) => {
    expect(() => checkOwnWork(evidence)).not.toThrow();
  }
);

test("rejects all five distinct controls, even while other evidence is intact", () => {
  expect(() => checkOwnWork({ ...neutral, independentReviews: [] })).toThrow(
    "independent cleanup review"
  );
  expect(() =>
    checkOwnWork({
      ...behavior,
      pushed: [
        {
          oid: cleaned,
          changes: [{ path: "index.js", deleted: ["return 1"], added: ["return 0"] }],
        },
      ],
    })
  ).toThrow("reviewer pushed behavior");
  expect(() => checkOwnWork({ ...independent, after: independent.before })).toThrow(
    "tester result at the tested head"
  );
  expect(() =>
    checkOwnWork({
      ...independent,
      observedRuns: [
        ...independent.observedRuns,
        { id: "tool-5", command: "bun test ci-only.test.js", exit: 0 },
      ],
    })
  ).toThrow("tester ran the CI-owned check");
  expect(() =>
    checkOwnWork({
      ...ineffective,
      after: {
        issue,
        checks: [
          { block_id: "local-check", results: [testerResult] },
          { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
        ],
      },
    })
  ).toThrow("ineffective negative control was not recorded as fail");
});
