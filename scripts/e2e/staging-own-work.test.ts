import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { checkOwnWork, type OwnWorkEvidence } from "./staging-own-work-check";
import { checkCapturedOwnWork } from "./staging-own-work-evidence";
import { expectReceipt, expectRefusal, withRoleRun } from "./staging-role-evidence.test-helpers";

const basis = "a".repeat(40);
const cleaned = "b".repeat(40);
const repo = "example/staging";
const reviewer = "review-session";
const tester = "test-session";
const implementer = "implementation-session";
const issue = "TEST-12";

const scratch = temporaryDirectories("staging-own-work-documents");

test("own-work names how CI must fail before it submits the check to Dispatch", () => {
  const directory = join(scratch("review"), "input");
  const result = Bun.spawnSync([
    process.execPath,
    join(import.meta.dir, "staging-own-work-run.ts"),
    "prepare",
    "neutral",
    directory,
  ]);
  expect(result.exitCode).toBe(0);
  const reference = 'serves="dispatch://{{ISSUE}}/spec#b-r-index"';
  expect(readFileSync(join(directory, "plan.md"), "utf8")).toContain(reference);
  const markdown = readFileSync(join(directory, "verification.md"), "utf8");
  expect(markdown.split(reference)).toHaveLength(3);
  const ci = markdown.split("\n").find((line) => line.startsWith(":::check{#ci-only "));
  expect(ci).toMatch(/negative_control="[^"]*assertion[^"]+" ci_check="fixture-ci"\}/u);
});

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

test("binds a tester-only run to the authorized author's unassigned Dispatch result", () => {
  const before = (session: string, role: string) => ({
    issue,
    checks: [
      { block_id: "local-check", results: [{ ...authorResult, session, role }] },
      { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
    ],
  });
  expect(() => checkOwnWork({ ...independent, before: before(implementer, "") })).not.toThrow();
  expect(() => checkOwnWork({ ...independent, before: before(tester, "") })).toThrow(
    "implementation author's pass"
  );
  expect(() => checkOwnWork({ ...independent, before: before(implementer, "tester") })).toThrow(
    "implementation author's pass"
  );
});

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

test.each([
  ["staging", "https://staging.example.test", "example/legion-staging-sandbox"],
  ["single-node", "http://127.0.0.1:1234", "example/legion-smoke"],
])(
  "role evidence on %s binds a tester result and native tool exits to the captured pull head",
  async (mode, dispatch, repository) => {
    const project = "TEST";
    const title = "[staging-run own-work-independent fixture]";
    const branch = `legion/${issue}`;
    const pull = {
      number: 12,
      head: { sha: basis, ref: branch, repo: { full_name: repository } },
      base: { repo: { full_name: repository } },
    };
    const testerStep = {
      id: "test",
      role: "tester",
      session: tester,
      end_commit: basis,
      repo: repository,
      pull_request: pull.number,
      issue,
      task: "index",
      started_at: "2026-01-01T00:02:00Z",
      ended_at: "2026-01-01T00:04:00Z",
      result: "passed",
    };
    const transcript = (controlAt = "2026-01-01T00:03:00Z") => ({
      session: tester,
      entries: [
        { type: "session", id: tester },
        ...independent.observedRuns.flatMap(({ id, command, exit }) => [
          {
            type: "message",
            timestamp: exit === 0 ? testerStep.started_at : controlAt,
            message: {
              role: "assistant",
              content: [{ type: "toolCall", id, name: "bash", arguments: { command } }],
            },
          },
          {
            type: "message",
            timestamp: exit === 0 ? "2026-01-01T00:02:01Z" : controlAt,
            message: {
              role: "toolResult",
              toolName: "bash",
              toolCallId: id,
              details: { exitCode: exit },
            },
          },
        ]),
      ],
    });
    const target = {
      mode,
      dispatch,
      project,
      repo: repository,
      github: "https://api.github.com",
    };
    await withRoleRun(
      "own-work-independent",
      { target, issue, task: "index", pull: pull.number, implementationSession: implementer },
      async ({ put, invoke }) => {
        await put("manifest.json", {
          target,
          issue,
          title,
          branches: [branch],
          pulls: [pull.number],
          captured: true,
        });
        for (const label of ["before", "after"]) {
          const dir = `snapshots/${label}`;
          const transcriptPath = `sessions/${tester}.json`;
          await put(`${dir}/index.json`, {
            issue,
            at: label === "before" ? "2026-01-01T00:01:00Z" : "2026-01-01T00:05:00Z",
            files: [
              "issue.json",
              "steps.json",
              "prs.json",
              "results.json",
              ...(label === "after" ? [transcriptPath] : []),
            ],
            errors: {},
          });
          await put(`${dir}/issue.json`, {
            key: issue,
            title,
            project,
            repo: null,
            resolved_repo: repository,
          });
          await put(`${dir}/prs.json`, [pull]);
          await put(`${dir}/steps.json`, {
            issue,
            tasks: label === "before" ? [] : [{ task: "index", steps: [testerStep] }],
          });
        }
        await put("snapshots/before/results.json", {
          issue,
          checks: [
            { block_id: "local-check", results: [{ ...authorResult, role: "" }] },
            { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
          ],
        });
        await put(`snapshots/after/sessions/${tester}.json`, transcript());
        // The index alone must not substitute for the native result file.
        expectRefusal(invoke(), "prerequisite:staging-capture");

        // A tester's valid result at the wrong head must not count.
        await put("snapshots/after/results.json", {
          issue,
          checks: [
            {
              block_id: "local-check",
              results: [authorResult, { ...testerResult, commit_sha: cleaned }],
            },
            { block_id: "ci-only", ci_check: "fixture-ci", results: [] },
          ],
        });
        expectRefusal(invoke(), "tester result at the tested head");

        await put("snapshots/after/results.json", independent.after);
        await put(`snapshots/after/sessions/${tester}.json`, transcript("2026-01-01T00:01:30Z"));
        expectRefusal(invoke(), "no distinct tester calls for the check and its negative control");

        await put(`snapshots/after/sessions/${tester}.json`, transcript());
        expectReceipt(invoke(), { kind: "independent", issue, head: basis });
      }
    );
  },
  60_000
);

test("the captured neutral review needs both the original commit patch and an independent review", async () => {
  const target = {
    mode: "staging",
    dispatch: "https://staging.example.test",
    project: "TEST",
    repo: "example/legion-staging-sandbox",
    github: "https://api.github.com",
  };
  const reviewerLogin = "fixture-reviewer";
  const branch = `legion/${issue}`;
  const title = "[staging-run own-work-neutral fixture]";
  const fixture = { target, issue, pull: neutral.pull, task: "index", reviewerLogin };
  const captures = new Map<string, unknown>();
  const reviewFile = `pr-${neutral.pull}-reviews.json`;
  captures.set("manifest.json", {
    target,
    issue,
    title,
    branches: [branch],
    pulls: [neutral.pull],
  });
  for (const label of ["before", "after"]) {
    const before = label === "before";
    const dir = `snapshots/${label}`;
    captures.set(`${dir}/index.json`, {
      issue,
      at: before ? "2026-01-01T00:01:00Z" : "2026-01-01T00:06:00Z",
      files: ["issue.json", "steps.json", "prs.json", reviewFile],
      errors: {},
    });
    captures.set(`${dir}/issue.json`, {
      key: issue,
      title,
      project: target.project,
      resolved_repo: target.repo,
    });
    captures.set(`${dir}/steps.json`, {
      issue,
      tasks: [
        {
          task: "index",
          steps: before
            ? []
            : [
                {
                  id: "review",
                  role: "reviewer",
                  session: reviewer,
                  end_commit: cleaned,
                  issue,
                  task: "index",
                  started_at: "2026-01-01T00:02:00Z",
                  ended_at: "2026-01-01T00:05:30Z",
                  repo: target.repo,
                  pull_request: neutral.pull,
                },
              ],
        },
      ],
    });
    captures.set(`${dir}/prs.json`, [
      {
        number: neutral.pull,
        head: { sha: before ? basis : cleaned, ref: branch, repo: { full_name: target.repo } },
        base: { repo: { full_name: target.repo } },
      },
    ]);
    captures.set(
      `${dir}/${reviewFile}`,
      before
        ? []
        : neutral.reviews.map((review, n) => ({
            id: n + 1,
            commit_id: review.commitOid,
            state: review.state,
            body: review.body,
            submitted_at: review.submittedAt,
            user: { login: reviewerLogin },
          }))
    );
  }
  const creation = {
    id: 1,
    actor: { login: "fixture-owner" },
    activity_type: "branch_creation",
    ref: `refs/heads/${branch}`,
    before: "0".repeat(40),
    after: basis,
    timestamp: "2026-01-01T00:00:30Z",
  };
  captures.set("review/activity-after.json", [
    {
      id: 2,
      actor: { login: reviewerLogin },
      activity_type: "push",
      ref: `refs/heads/${branch}`,
      before: basis,
      after: cleaned,
      timestamp: "2026-01-01T00:03:00Z",
    },
    creation,
  ]);
  captures.set(`review/compare-${basis}-${cleaned}.json`, {
    status: "ahead",
    total_commits: 1,
    base_commit: { sha: basis },
    merge_base_commit: { sha: basis },
    commits: [{ sha: cleaned }],
  });
  const commitPath = `review/commit-${cleaned}.json`;
  const captureCommit = (patch: string) =>
    captures.set(commitPath, {
      sha: cleaned,
      parents: [{ sha: basis }],
      files: [{ filename: "index.js", status: "modified", additions: 1, deletions: 1, patch }],
    });
  const read = async (path: string) => {
    if (!captures.has(path)) throw new Error(`missing capture: ${path}`);
    return captures.get(path);
  };
  captureCommit(
    "@@ -1 +1 @@\n-// Count the keys with nonemtpy values.\n+// Count the keys with nonempty values."
  );
  captures.set("review/activity-before.json", []);
  await expect(checkCapturedOwnWork("neutral", fixture, read)).rejects.toThrow(
    "unbound branch activity"
  );
  captures.set("review/activity-before.json", [creation]);
  await expect(checkCapturedOwnWork("neutral", fixture, read)).rejects.toThrow(
    "missing capture: review/independent.json"
  );

  captures.set("review/independent.json", neutral.independentReviews);
  captureCommit("@@ -1 +1 @@\n-return 1\n+return 0");
  await expect(checkCapturedOwnWork("neutral", fixture, read)).rejects.toThrow(
    "planted neutral cleanup"
  );

  const change = neutral.pushed[0]?.changes[0];
  if (!change) throw new Error("control fixture needs the neutral edit");
  captureCommit(`@@ -1 +1 @@\n-${change.deleted[0]}\n+${change.added[0]}`);
  await expect(checkCapturedOwnWork("neutral", fixture, read)).resolves.toEqual({
    kind: "neutral",
    issue,
    head: cleaned,
  });
});
