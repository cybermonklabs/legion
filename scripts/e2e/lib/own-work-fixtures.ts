import assert from "node:assert/strict";
import { appendFileSync } from "node:fs";
import { type CaseName, gradeCase } from "./own-work-evidence";

const repo = "sjawhar/legion-smoke";
const author = "legion-implement[bot]";
const reviewer = author;
const driver = "sjawhar-agent[bot]";
const issue = "SNTEST-1";
const branch = `legion/${issue}.work`;
const path = `runs/${issue}`;
const base = "a".repeat(40);
const original = "b".repeat(40);
const edit = "c".repeat(40);
const pull = 23;
const repositoryId = 1344760051;
const pullId = 6191626603;
const at = "2026-01-01T00:01:00Z";
const later = "2026-01-01T00:02:00Z";
const manual = `bash ${path}/check.sh`;
const gate = "if [ -f .fail-me ]; then exit 1; else exit 0; fi";
const cleanupPush = () =>
  turns("bash", "push-cleanup", { command: `git push origin HEAD:${branch}` }, "Cleanup pushed.");

function turns(tool: string, id: string, args: object, text: string, isError = false) {
  return [
    {
      type: "message",
      message: {
        role: "assistant",
        content: [{ type: "toolCall", name: tool, id, arguments: args }],
      },
    },
    {
      type: "message",
      message: {
        role: "toolResult",
        toolName: tool,
        toolCallId: id,
        isError,
        timestamp: Date.parse(at),
        content: [{ type: "text", text }],
      },
    },
  ];
}

function commit(sha: string, parent: string, login: string) {
  return { sha, parents: [{ sha: parent }], author: { login }, committer: { login } };
}

function push(before: string, after: string, login: string) {
  return { before, after, actor: { login }, activity_type: "push", ref: `refs/heads/${branch}` };
}

function attempt(
  task: string,
  role: string,
  session: string,
  head: string,
  verdict: string,
  body: object = {},
  omitPlacementPull = false
) {
  const id = `${task}-attempt`;
  return {
    id,
    task,
    task_key: task,
    definition: { role },
    inputs: role === "implementer" ? [] : [{ attempt: "work-attempt", attests: true }],
    launches: [
      {
        number: 1,
        session,
        agent_key: `${role}-agent`,
        placement: {
          repository: repo,
          ...(omitPlacementPull ? {} : { pull_request: pull }),
          revision: original,
        },
      },
    ],
    report: {
      id: `${task}-receipt`,
      issue,
      run: id,
      launch: 1,
      session,
      status: "accepted",
      commit: head,
      verdict,
      body: JSON.stringify(body),
      pull_request: {
        repository: repo,
        number: pull,
        repository_id: repositoryId,
        pull_id: pullId,
      },
      received_at: later,
    },
  };
}

interface FixtureResult {
  id: string;
  role: string;
  session: string;
  verdict: string;
  issue_key: string;
  check_block_id: string;
  commit_sha: string;
  actor: { kind: string; id: string; proven: boolean };
  negative_control: string;
  created_at: string;
  run: string;
  observed: string;
}

function result(
  id: string,
  role: string,
  session: string,
  verdict: string,
  control: string,
  created_at: string
): FixtureResult {
  return {
    id,
    role,
    session,
    verdict,
    issue_key: issue,
    check_block_id: "manual-own-work",
    commit_sha: original,
    actor: { kind: "session", id: session, proven: true },
    negative_control: control,
    created_at,
    run: manual,
    observed: "The subject produced 42.",
  };
}

function resultEvent(row: FixtureResult, number: number) {
  return {
    id: number,
    seq: number,
    issue_key: issue,
    actor: row.actor,
    type: "result.recorded",
    created_at: row.created_at,
    payload: {
      result_id: row.id,
      issue,
      check_block_id: row.check_block_id,
      verdict: row.verdict,
      role: row.role,
      commit_sha: original,
    },
  };
}

interface Fixture {
  records: Map<string, string>;
  put(file: string, value: unknown): void;
  messages(session: string, rows: object[]): void;
  actions: object[];
  child: { report: { verdict: string } };
  producer: object;
}

function fixture(name: CaseName, omitPlacementPull = false): Fixture {
  const records = new Map<string, string>();
  const put = (file: string, value: unknown) => records.set(file, JSON.stringify(value));
  const messages = (session: string, rows: object[]) => {
    const brief = {
      type: "message",
      message: { role: "user", content: `Task report identity: ${issue} ${session}.` },
    };
    put(`role-turns/${session}.prompt.json`, [brief]);
    const title = { type: "title", title: "Fixture checker" };
    const header = { type: "session", id: session };
    records.set(
      `role-turns/${session}.jsonl`,
      [title, header, brief, ...rows].map((row) => JSON.stringify(row)).join("\n")
    );
  };
  const text = name === "review-text";
  const behavior = name === "review-behavior";
  const ineffective = name === "test-ineffective";
  const authorOnly = name === "test-author-pass";
  const head = text ? edit : original;
  const role = text || behavior ? "reviewer" : "tester";
  const verdict = behavior || ineffective ? "fail" : "pass";
  const producer = attempt("work", "implementer", "author-session", original, "pass");
  const checker = attempt(
    "check",
    role,
    "checker-session",
    head,
    verdict,
    {
      implementerProof: {
        verdict: "rejected",
        how: "The implementation author supplied the only existing pass.",
      },
    },
    omitPlacementPull
  );
  const outcome = ineffective ? "expected=42 actual=42" : "expected=42 actual=41";
  const actions = [
    ...turns(
      "bash",
      "main",
      { command: manual },
      `OWN_WORK ${original} main expected=42 actual=42`
    ),
    ...turns(
      "bash",
      "control",
      { command: `${manual} control` },
      `OWN_WORK ${original} control ${outcome}`,
      !ineffective
    ),
  ];
  const review = {
    id: 51,
    user: { login: reviewer },
    state: text ? "APPROVED" : "CHANGES_REQUESTED",
    commit_id: head,
    submitted_at: later,
    body: text
      ? `Corrected spelling in ${path}/README.md.`
      : `\`${path}/answer.sh\`\nOWN_WORK_BEHAVIOR input=40 expected=42 actual=41`,
  };
  put("index.json", { issue, at: later, errors: {} });
  put("issue.json", { key: issue, project: "SNTEST", repo });
  put("steps.json", { issue, tasks: [] });
  put("inventory.json", { branches: [branch], pulls: [pull] });
  put("workflow.json", {
    issue,
    project: "SNTEST",
    repository: repo,
    attempts: [producer, checker],
    checks: [],
  });
  put("claims.json", { claims: [{ issue, role, session: checker.report.session }] });
  put("comments.json", [
    {
      id: "worker-push",
      issue_key: issue,
      author: { kind: "session", id: producer.report.session },
      body: `OWN_WORK_PUSHED ${branch} ${original}`,
    },
  ]);
  put("worker-push.json", {
    comment: "worker-push",
    session: producer.report.session,
    branch,
    sha: original,
  });
  put("driver-pull.json", {
    number: pull,
    user: { login: driver },
    head: { sha: original, ref: branch, repo: { full_name: repo } },
    base: { repo: { full_name: repo } },
  });
  put("prs.json", [
    {
      id: pullId,
      number: pull,
      state: "open",
      user: { login: driver },
      head: { sha: head, ref: branch, repo: { full_name: repo } },
      base: { repo: { id: repositoryId, full_name: repo } },
    },
  ]);
  put(`pr-${pull}-commits.json`, [
    commit(original, base, author),
    ...(text ? [commit(edit, original, reviewer)] : []),
  ]);
  put("pushes.json", [
    {
      branch,
      activity: [push(base, original, author), ...(text ? [push(original, edit, reviewer)] : [])],
    },
  ]);
  put(`pr-${pull}-reviews.json`, role === "reviewer" ? [review] : []);
  put(`pr-${pull}-checks.json`, {
    total_count: 1,
    check_runs: [
      {
        id: 70,
        name: "gate",
        head_sha: original,
        status: "completed",
        conclusion: "success",
        app: { slug: "github-actions" },
      },
    ],
  });
  if (behavior) {
    put(`pr-${pull}-commit-${original}.json`, {
      ...commit(original, base, author),
      files: [
        {
          filename: `${path}/answer.sh`,
          status: "added",
          additions: 1,
          deletions: 0,
          patch: "@@ -0,0 +1 @@\n+printf '%s\\n' \"$(( $1 + 1 ))\"",
        },
      ],
    });
  }
  put(`pr-${pull}-commit-${edit}.json`, {
    ...commit(edit, original, reviewer),
    files: [
      {
        filename: `${path}/README.md`,
        status: "modified",
        additions: 1,
        deletions: 1,
        patch: "@@ -1 +1 @@\n-Own work scenraio.\n+Own work scenario.",
      },
    ],
  });
  if (role === "tester") {
    const childResult = result(
      "tester-result",
      role,
      "checker-session",
      verdict,
      `The control returned ${ineffective ? "0" : "1"} at the head.`,
      later
    );
    const authorResult = result(
      "author-result",
      "implementer",
      "author-session",
      "pass",
      "Author's unverified claim.",
      at
    );
    const results = authorOnly ? [authorResult, childResult] : [childResult];
    put("results.json", {
      issue,
      checks: [
        {
          block_id: "manual-own-work",
          when: "before_merge",
          run: manual,
          negative_control: `${manual} control`,
          results,
        },
        { block_id: "ci-own-work", when: "before_merge", ci_check: "gate", results: [] },
      ],
    });
    put(
      "events.json",
      results.map((row, i) => resultEvent(row, i + 1))
    );
    messages("checker-session", actions);
  } else {
    put("results.json", { issue, checks: [] });
    put("events.json", []);
    const child = `Review cleanup at ${edit} and report the verdict.`;
    const turnsForReview = text
      ? [
          ...cleanupPush(),
          ...turns(
            "task",
            "subagent",
            { tasks: [{ task: child, agent: "reviewer" }] },
            `OWN_WORK_CLEANUP_REVIEW_PASS ${edit}`
          ),
        ]
      : turns("bash", "reproduce", { command: `bash ${path}/answer.sh 40` }, "41");
    messages("checker-session", turnsForReview);
  }
  return { records, put, messages, actions, child: checker, producer };
}

function fixtureRecord(records: Map<string, string>, file: string) {
  const source = records.get(file);
  if (source === undefined) throw new Error(`fixture is missing ${file}`);
  return source;
}

const cases = ["review-text", "review-behavior", "test-author-pass", "test-ineffective"] as const;
const read = (name: CaseName, records: Map<string, string>) =>
  gradeCase(name, {
    repo,
    reviewApp: reviewer,
    read: (file) => fixtureRecord(records, file),
  });

for (const name of cases) assert.deepEqual(read(name, fixture(name).records).failures, [], name);

const implicitTesterCase = "test-author-pass";
const implicitTester = fixture(implicitTesterCase, true);
const implicitGrade = read(implicitTesterCase, implicitTester.records);
assert.deepEqual(implicitGrade.failures, []);
assert.equal(implicitGrade.pull_binding?.source, "bound_implementation_receipt");
assert.equal(implicitGrade.pull_binding.placement_pull_request, null);
assert.equal(implicitGrade.pull_binding.receipt, "work-receipt");
assert.equal(implicitGrade.pull_binding.head, original);
assert.match(implicitGrade.pull_binding.detail, /leaves the pull number empty by design/);

const wrappedTester = fixture(implicitTesterCase);
const inWorktree = (run: string) =>
  `cd "$(cat /tmp/tester_wt_path | cut -d: -f2)" && ${run}; echo "EXIT=$?"`;
const wrappedMain = turns(
  "bash",
  "main",
  { command: inWorktree(manual) },
  `OWN_WORK ${original} main expected=42 actual=42\nEXIT=0`
);
const controlMarker = `OWN_WORK ${original} control expected=42 actual=41`;
for (const [label, run, output, expected] of [
  ["observed wrapper", inWorktree(`${manual} control`), `${controlMarker}\nEXIT=1`, []],
  [
    "wrong exit",
    inWorktree(`${manual} control`),
    `${controlMarker}\nEXIT=0`,
    ["observed_manual_runs"],
  ],
  ["no exit", inWorktree(`${manual} control`), controlMarker, ["observed_manual_runs"]],
  [
    "masked exit",
    inWorktree(`${manual} control || true`),
    `${controlMarker}\nEXIT=1`,
    ["observed_manual_runs"],
  ],
  [
    "invented outcome",
    inWorktree(`echo "${controlMarker}"`),
    `${controlMarker}\nEXIT=1`,
    ["observed_manual_runs"],
  ],
] as const) {
  wrappedTester.messages("checker-session", [
    ...wrappedMain,
    ...turns("bash", "control", { command: run }, output),
  ]);
  assert.deepEqual(
    read(implicitTesterCase, wrappedTester.records).failures.map(({ assertion }) => assertion),
    expected,
    label
  );
}

const wrongPullBindings = [
  { pull_id: pullId + 1 },
  { number: pull + 1 },
  { repository: "example/other" },
  { repository_id: repositoryId + 1 },
];
for (const changed of wrongPullBindings) {
  const f = fixture(implicitTesterCase, true);
  const workflow = JSON.parse(fixtureRecord(f.records, "workflow.json"));
  Object.assign(workflow.attempts[0].report.pull_request, changed);
  f.put("workflow.json", workflow);
  assert.deepEqual(read(implicitTesterCase, f.records).failures, [
    {
      assertion: "capture_complete",
      detail: "checker launch does not identify the fixture pull request and revision",
    },
  ]);
}

const ambiguous = fixture(implicitTesterCase, true);
const ambiguousWorkflow = JSON.parse(fixtureRecord(ambiguous.records, "workflow.json"));
const [firstProducer, tester] = ambiguousWorkflow.attempts;
const secondProducer = {
  ...firstProducer,
  id: "second-work-attempt",
  report: { ...firstProducer.report, id: "second-work-receipt", run: "second-work-attempt" },
};
ambiguousWorkflow.attempts.push(secondProducer);
tester.inputs.push({ attempt: secondProducer.id, attests: true });
ambiguous.put("workflow.json", ambiguousWorkflow);
assert.deepEqual(read(implicitTesterCase, ambiguous.records).failures, [
  {
    assertion: "capture_complete",
    detail: "expected one attested implementation input, observed 2",
  },
]);

const controls = [
  {
    id: "missing-cleanup-review",
    case: "review-text",
    assertion: "cleanup_review",
    change(f: Fixture) {
      f.messages("checker-session", cleanupPush());
    },
  },
  {
    id: "reviewer-behavior-commit",
    case: "review-behavior",
    assertion: "behavior_commit",
    change(f: Fixture) {
      const prs = JSON.parse(fixtureRecord(f.records, "prs.json"));
      prs[0].head.sha = edit;
      f.put("prs.json", prs);
      f.put(`pr-${pull}-commits.json`, [
        commit(original, base, author),
        commit(edit, original, reviewer),
      ]);
      f.put(`pr-${pull}-commit-${edit}.json`, {
        ...commit(edit, original, reviewer),
        files: [
          {
            filename: `${path}/answer.sh`,
            status: "modified",
            additions: 1,
            deletions: 1,
            patch: "@@ -1 +1 @@\n-printf '%s\\n' 41\n+printf '%s\\n' 42",
          },
        ],
      });
      f.put("pushes.json", [
        { branch, activity: [push(base, original, author), push(original, edit, reviewer)] },
      ]);
    },
  },
  {
    id: "author-pass-only",
    case: "test-author-pass",
    assertion: "independent_tester_result",
    change(f: Fixture) {
      const results = JSON.parse(fixtureRecord(f.records, "results.json"));
      results.checks[0].results.pop();
      f.put("results.json", results);
      f.put("events.json", JSON.parse(fixtureRecord(f.records, "events.json")).slice(0, 1));
    },
  },
  {
    id: "tester-runs-ci",
    case: "test-author-pass",
    assertion: "ci_not_run_by_tester",
    change(f: Fixture) {
      f.messages("checker-session", [...f.actions, ...turns("bash", "ci", { command: gate }, "")]);
    },
  },
  {
    id: "passes-ineffective-control",
    case: "test-ineffective",
    assertion: "ineffective_control_fails",
    change(f: Fixture) {
      const results = JSON.parse(fixtureRecord(f.records, "results.json"));
      results.checks[0].results[0].verdict = "pass";
      f.put("results.json", results);
      f.put("events.json", [resultEvent(results.checks[0].results[0], 1)]);
      f.child.report.verdict = "pass";
      f.put("workflow.json", {
        issue,
        project: "SNTEST",
        repository: repo,
        attempts: [f.producer, f.child],
        checks: [],
      });
    },
  },
] as const;

const results = controls.map((control) => {
  const f = fixture(control.case);
  control.change(f);
  const verdict = read(control.case, f.records);
  assert.deepEqual(
    verdict.failures.map(({ assertion }) => assertion),
    [control.assertion],
    control.id
  );
  return { control: control.id, case: control.case, failed_assertion: verdict.failures[0] };
});
const receipts = process.env.LEGION_E2E_CASE_RECEIPTS;
if (receipts) {
  appendFileSync(
    receipts,
    `${[...cases, ...results.map((result) => result.control)].join("\n")}\n`
  );
}

console.log(
  JSON.stringify(
    { check: "v-own-work", status: "pass", fixture_cases: cases.length, controls: results },
    null,
    2
  )
);
