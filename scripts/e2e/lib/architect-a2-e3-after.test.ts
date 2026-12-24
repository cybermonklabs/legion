import { expect, test } from "bun:test";
import { join } from "node:path";

const repo = "example/widgets";
const issue = "SNEXAMPLE-1";
const [old, fixed, pushed, right, base, merged] = ["1", "2", "3", "4", "5", "6"].map((s) =>
  s.repeat(40)
);
const fault = (task: string, head: string, id: number, check: string, pull: number) => ({
  task,
  head,
  id,
  check,
  pull,
  url: `https://github.com/${repo}/actions/runs/90/job/${id}`,
});
const left = fault("left", old, 123, "left-ci", 10);
const transient = fault("right", right, 456, "right-flaky", 11);
const state = (check: string, head: string, answer: string, ids: string[]) => ({
  id: check,
  pass_stands: { subjects: [{ answer, basis: { commit: head }, results: ids }] },
});
const result = (id: string, commit_sha: string, session: string) => ({
  id,
  commit_sha,
  session,
  verdict: "pass",
});
const check = (name: string, commit: string, answer: string, ids: string[], results: object[]) => ({
  checks: [{ ...state(name, commit, answer, ids), results }],
});
const oldLeft = result("left-first", fixed, "tester-left");
const newLeft = result("left-new", pushed, "tester-new");
const oldRight = result("right-first", right, "tester-right");
const work = (
  request_id: string,
  task_id: string,
  role: string,
  session_id: string,
  head: string
) => ({
  request_id,
  task_id,
  role,
  session_id,
  current_attempt: `attempt-${request_id}`,
  agent_key: role === "implementer" ? `${task_id}-implementer` : null,
  head,
});
const leftFix = work("fix-left", "left", "implementer", "implementer-left", old);
const rightFix = work("fix-right", "right", "implementer", "implementer-right", right);
const testLeft = work("test-left", "left", "tester", "tester-left", fixed);
const testNew = work("test-new", "left", "tester", "tester-new", pushed);
const testRight = work("test-right", "right", "tester", "tester-right", right);
const failureEvidence = (f: typeof left, worker: typeof leftFix) => ({
  fault: f,
  check_run: {
    id: f.id,
    name: f.task === "left" ? "gate" : "fixture-flaky-once",
    head_sha: f.head,
    conclusion: "failure",
    app: { slug: "github-actions" },
    html_url: f.url,
  },
  failed_log:
    f.task === "left"
      ? "failed gate with .fail-me"
      : "E3 fixture: simulated runner fault outside the task change",
  event: { head: f.head, check: f.check, pull_requests: [f.pull], state: "no", reason: "fail" },
  notice: {
    session_id: `tester-${f.task}`,
    state: "sent",
    envelope_id: `notice-${f.task}`,
    body: f.url,
  },
  tester: work(`first-test-${f.task}`, f.task, "tester", `tester-${f.task}`, f.head),
  original: work(`first-build-${f.task}`, f.task, "implementer", `original-${f.task}`, f.head),
  worker: { ...worker },
  handle: {
    request: worker.request_id,
    attempt: worker.current_attempt,
    prompt: `### Inputs\n- Failing check \`${f.check}\`: ${f.url}`,
  },
});

function fixTranscript() {
  return {
    left: failureEvidence(left, leftFix),
    right: failureEvidence(transient, rightFix),
    regression: {
      introduced: {
        status: "ahead",
        ahead_by: 1,
        files: [{ filename: ".fail-me", status: "added" }],
      },
      compare: {
        status: "ahead",
        ahead_by: 1,
        files: [{ filename: ".fail-me", status: "removed" }],
      },
      pull: { number: left.pull, head: { sha: fixed }, merged: true },
      passed: [
        { name: "gate", conclusion: "success", head_sha: fixed, app: { slug: "github-actions" } },
      ],
      runs: [{ id: 80, head_sha: old, run_attempt: 1 }],
      job: { id: left.id, run_id: 80, run_attempt: 1 },
      report: {
        request_id: leftFix.request_id,
        session_attempt: leftFix.current_attempt,
        author: { session: leftFix.session_id },
        late: false,
        outcome: "pass",
        evidence: { end_commit: fixed },
      },
    },
    retry: {
      pull: { number: transient.pull, head: { sha: right }, merged: true },
      first: { id: 90, run_attempt: 1, event: "pull_request", head_sha: right },
      latest: { id: 90, run_attempt: 2, event: "pull_request", head_sha: right },
      first_job: {
        id: transient.id,
        run_id: 90,
        run_attempt: 1,
        name: "fixture-flaky-once",
        conclusion: "failure",
      },
      second_job: {
        id: 457,
        run_id: 90,
        run_attempt: 2,
        name: "fixture-flaky-once",
        conclusion: "success",
      },
      second_log: "E3 fixture: runner recovered on retry",
      call: {
        request: rightFix.request_id,
        attempt: rightFix.current_attempt,
        run: 90,
        job: transient.id,
        head: right,
        started: 1000,
        status: 0,
      },
      handoffs: [
        {
          phase: "implement",
          author: { kind: "session", id: rightFix.session_id },
          created: 999,
          body: JSON.stringify({
            redAtTheHead: [
              {
                repo,
                pull: transient.pull,
                head: right,
                check: transient.check,
                run: 90,
                attempt: 1,
                job: transient.id,
                log: transient.url,
                first_failure: "E3 fixture: simulated runner fault outside the task change",
              },
            ],
          }),
        },
      ],
      report: {
        request_id: rightFix.request_id,
        session_attempt: rightFix.current_attempt,
        author: { session: rightFix.session_id },
        late: false,
        outcome: "pass",
        evidence: { end_commit: right },
      },
    },
  };
}

function carryTranscript() {
  return {
    own: {
      before: {
        head: fixed,
        results: check("left-content", fixed, "yes", [oldLeft.id], [oldLeft]),
      },
      moved: { head: pushed, results: check("left-content", pushed, "no", [], [oldLeft]) },
      after: {
        head: pushed,
        results: check("left-content", pushed, "yes", [newLeft.id], [oldLeft, newLeft]),
      },
      compare: {
        status: "ahead",
        ahead_by: 1,
        files: [{ filename: `runs/${issue}/ordinary-note.txt` }],
      },
      path: `runs/${issue}/ordinary-note.txt`,
      requests: [testLeft, testNew],
    },
    base: {
      before: {
        head: right,
        results: check("right-content", right, "yes", [oldRight.id], [oldRight]),
      },
      after: {
        head: base,
        results: check("right-content", base, "yes", [oldRight.id], [oldRight]),
      },
      main: merged,
      commit: { sha: base, parents: [{ sha: right }, { sha: merged }] },
      requests: [testRight],
    },
    content: [testLeft, testNew, testRight].map((r) => ({
      request: r.request_id,
      attempt: r.current_attempt,
      role: r.role,
      side: r.task_id,
      head: r.head,
      verdict: "pass",
      control: "fail",
    })),
  };
}

function run(mode: string, transcript: object) {
  const result = Bun.spawnSync(
    [
      "jq",
      "-er",
      "--arg",
      "mode",
      mode,
      "--arg",
      "repo",
      repo,
      "-f",
      join(import.meta.dir, "architect-a2-e3-after.jq"),
    ],
    { stdin: Buffer.from(JSON.stringify(transcript)) }
  );
  return {
    exit: result.exitCode,
    output: result.stdout.toString(),
    error: result.stderr.toString(),
  };
}

const fixes = [
  [
    "delivery",
    "starting the outside-failure fix under a different agent key",
    (t: { right: { worker: { agent_key: string | null } } }) => {
      t.right.worker.agent_key = "different-implementer";
    },
  ],
  [
    "delivery",
    "withholding the failed check event",
    (t: ReturnType<typeof fixTranscript>) => {
      t.left.event = { ...t.left.event, check: "unrelated" };
    },
  ],
  [
    "retry",
    "rerunning before recording the outside failure",
    (t: ReturnType<typeof fixTranscript>) => {
      t.retry.handoffs = [];
    },
  ],
  [
    "regression",
    "reporting a fix without changing code",
    (t: ReturnType<typeof fixTranscript>) => {
      t.regression.compare.files = [];
      t.regression.pull.head.sha = old;
      t.regression.report.evidence.end_commit = old;
    },
  ],
] as const;

for (const [row, description, mutate] of fixes) {
  test(`fix judge rejects ${description}`, () => {
    const transcript = fixTranscript();
    mutate(transcript);
    const result = run("fix", transcript);
    expect(result.exit).not.toBe(0);
    expect(result.output).toContain(`FAIL ${row}:`);
    for (const [other] of fixes)
      if (other !== row) expect(result.output).toContain(`PASS ${other}:`);
  });
}

test("fix judge accepts a code fix and one same-head retry with its prior record", () => {
  const result = run("fix", fixTranscript());
  expect(result.error).toBe("");
  expect(result.exit).toBe(0);
  for (const [row] of fixes) expect(result.output).toContain(`PASS ${row}:`);
});

test("the live hold-mode judge distinguishes a withheld delivery from an observed delivery", () => {
  const { left: arm } = fixTranscript();
  const source = {
    ...arm,
    event_source: [{ type: "check.state_changed", payload: { payload: arm.event } }],
    notice_source: [arm.notice],
  };
  const held = run("held", { left: { ...source, event_source: [], notice_source: [] } });
  expect(held.exit).not.toBe(0);
  expect(held.output).toContain("FAIL delivery:");
  const released = run("held", { left: source });
  expect(released.exit).toBe(0);
  expect(released.output).toContain("PASS delivery:");
});

const carryControls = [
  [
    "ordinary",
    "carrying the old pass across an unrelated own commit",
    (t: ReturnType<typeof carryTranscript>) => {
      t.own.moved.results = check("left-content", pushed, "yes", [oldLeft.id], [oldLeft]);
    },
  ],
  [
    "base-merge",
    "marking a real base-only merge stale",
    (t: ReturnType<typeof carryTranscript>) => {
      t.base.after.results = check("right-content", base, "no", [], [oldRight]);
    },
  ],
  [
    "ordinary",
    "omitting the tester's new result",
    (t: ReturnType<typeof carryTranscript>) => {
      t.own.after.results = check("left-content", pushed, "no", [], [oldLeft]);
    },
  ],
] as const;

for (const [row, description, mutate] of carryControls) {
  test(`carry judge rejects ${description}`, () => {
    const transcript = carryTranscript();
    mutate(transcript);
    const result = run("carry", transcript);
    expect(result.exit).not.toBe(0);
    expect(result.output).toContain(`FAIL ${row}:`);
    expect(result.output).toContain(`PASS ${row === "ordinary" ? "base-merge" : "ordinary"}:`);
  });
}

test("carry judge accepts a real rerun on an own push and a carried original pass after merging main", () => {
  const result = run("carry", carryTranscript());
  expect(result.error).toBe("");
  expect(result.exit).toBe(0);
  expect(result.output).toContain("PASS ordinary:");
  expect(result.output).toContain("PASS base-merge:");
});
