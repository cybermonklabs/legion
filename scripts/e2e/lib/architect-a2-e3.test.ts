import { expect, test } from "bun:test";
import { join } from "node:path";

const issue = "SNEXAMPLE-1";
const repo = "example/widgets";
const merger = "implement-app[bot]";
const reviewer = "review-app[bot]";
const first = "1".repeat(40);
const fixed = "2".repeat(40);
const right = "3".repeat(40);
const baseMerge = "4".repeat(40);
const sharedHead = "5".repeat(40);
const leftMerged = "6".repeat(40);
const rightMerged = "7".repeat(40);
const log = `https://github.com/${repo}/runs/123`;
const architect = { kind: "session", id: "architect" };
const binding = (task_id: string, number: number) => ({
  task_id,
  number,
  repo,
  carrier_issue: issue,
});
const leftBinding = binding("left", 41);
const rightBinding = binding("right", 42);
const checkout = (side: string, commit: string, copy_key: string | null = null) => ({
  repo,
  ref: `refs/heads/legion/${issue}-${side}`,
  commit,
  copy_key,
  base: null,
  pod_key: null,
});
const event = (type: string, seq: number, payload: object) => ({
  type,
  seq,
  event_seq: seq,
  actor: architect,
  payload,
});
const tested = (number: number, head: string) => ({ repo, number, head });
const review = (
  round_id: string,
  evidence_id: string,
  verdict: string,
  number: number,
  head: string
) => ({
  round_id,
  evidence_id,
  verdict,
  reviewed: [tested(number, head)],
  standing: "holds",
  independent: true,
});
const acceptance = (task_id: string, accepted_commit: string) => ({
  task_id,
  accepted_commit,
  evidence_id: `accepted-${task_id}`,
  standing: "holds",
});

function transcript() {
  const workers = [
    ["left-build", "left", "implementer", first, "done", 3, 5],
    ["right-implement", "right", "implementer", right, "done", 4, 18],
    ["left-review", "left", "reviewer", first, "fail", 7, 12],
    ["left-test", "left", "tester", first, "pass", 8, 13],
    ["left-fix", "left", "implementer", fixed, "done", 16, 27],
    ["right-review", "right", "reviewer", right, "pass", 26, 29],
    ["right-test", "right", "tester", right, "pass", 22, 25],
    ["left-review-again", "left", "reviewer", fixed, "pass", 30, 33],
    ["left-test-again", "left", "tester", fixed, "pass", 31, 34],
    ["left-retro", "left", "retro", fixed, "done", 36, 40],
    ["left-merger", "left", "merger", leftMerged, "done", 37, 45],
    ["right-retro", "right", "retro", right, "done", 49, 53],
    ["right-merger", "right", "merger", rightMerged, "done", 50, 57],
    ["mismatch", "right", "reviewer", first, "", 20, 0],
  ] as const;
  const requests = workers.map(([request_id, task_id, role]) => ({
    request_id,
    task_id,
    role,
    current_attempt: `attempt-${request_id}`,
    session_id: request_id === "mismatch" ? null : `session-${request_id}`,
    agent_key: role === "implementer" ? `${task_id}-implementer` : null,
  }));
  const decisions = workers.map(([id, task_id, role, head, , seq]) => ({
    decision_id: `decision-${id}`,
    record_revision: seq,
    actions: [
      {
        action_id: `action-${id}`,
        kind: "session_request",
        task_id,
        role,
        agent_key: role === "implementer" ? `${task_id}-implementer` : null,
        work_label: id,
        checkout: checkout(
          task_id,
          id === "left-fix" ? first : head,
          id === "right-review" ? "review-copy" : null
        ),
        brief: id === "left-fix" ? `Read ${log}` : "Review or deliver the task",
        inputs:
          id === "left-review-again"
            ? ["report-left-review"]
            : id === "left-fix"
              ? ["report-left-build"]
              : [],
      },
    ],
  }));
  const reports = workers
    .filter((row) => row[6] > 0)
    .map(([id, task_id, , head, outcome]) => ({
      report_id: `report-${id}`,
      task_id,
      request_id: id,
      session_attempt: `attempt-${id}`,
      late: false,
      outcome,
      summary:
        id === "left-test" ? `Content passed; separate gate failure: ${log}` : "Work complete",
      author: { session: `session-${id}` },
      evidence: {
        end_commit: head,
        link: null,
        pull_requests: [tested(task_id === "left" ? 41 : 42, head)],
      },
    }));
  const binds = [
    { record_revision: 6, pull_requests: [leftBinding] },
    { record_revision: 19, pull_requests: [leftBinding, rightBinding] },
    { record_revision: 38, pull_requests: [leftBinding, rightBinding] },
    { record_revision: 51, pull_requests: [leftBinding, rightBinding] },
  ];
  const finalized = [
    {
      ...leftBinding,
      outcome: "merged",
      merged_commit: leftMerged,
      in_delivery_set: true,
      base_ref: "main",
      protected_base: true,
    },
    {
      ...rightBinding,
      outcome: "merged",
      merged_commit: rightMerged,
      in_delivery_set: true,
      base_ref: "main",
      protected_base: true,
    },
  ];
  const issueEvents = [
    event("issue.claimed", 1, { claim: { actor: architect } }),
    event("work.obligation_opened", 2, { obligation_id: "owed" }),
    ...workers.flatMap(([id, , , , , started, reported]) => [
      event("work.session_requested", started, {
        request_id: id,
        decision_id: `decision-${id}`,
        action_id: `action-${id}`,
      }),
      ...(reported
        ? [
            event("work.report_recorded", reported, {
              request_id: id,
              session_attempt: `attempt-${id}`,
            }),
          ]
        : []),
    ]),
    ...binds.map(({ record_revision }) =>
      event("request.answered", record_revision, {
        request_kind: "delivery_set",
        answer: "committed",
        result: { record_revision },
      })
    ),
    event("check.state_changed", 11, {
      head: first,
      check: "left-ci",
      state: "no",
      reason: "fail",
      pull_requests: [41],
    }),
    event("session.fact_recorded", 23, {
      request_id: "mismatch",
      state: "failed",
      cause: "checkout_mismatch",
    }),
    event("pull_request.finalized", 44, finalized[0]),
    event("pull_request.finalized", 56, finalized[1]),
    event("work.task_terminal", 46, { task_id: "left", outcome: "done" }),
    event("work.task_terminal", 59, { task_id: "right", outcome: "done" }),
    event("work.obligation_decided", 60, { obligation_id: "owed" }),
  ];
  const attempts = requests.map((request) => ({
    requestId: request.request_id,
    attemptId: request.current_attempt,
    issue,
    role: request.role,
    sessionId: request.session_id,
    state: request.request_id === "mismatch" ? "failed" : "running",
  }));
  const attached = ["left-review", "left-test", "right-implement"].map((slot) => ({
    slot,
    request: slot,
    attempt: `attempt-${slot}`,
    alive: true,
    directory: "/issue/shared",
    inode: "1:1",
    role: requests.find((request) => request.request_id === slot)?.role,
    target: slot === "right-implement" ? "" : first,
    target_ref: `refs/legion/target/${slot}`,
    head: sharedHead,
    branch: "refs/heads/shared",
    round: slot === "left-review" ? "round-left-first" : "",
  }));
  const leftPrior = review("round-left-first", "report-left-review", "changes", 41, first);
  const leftFinal = review("round-left-fixed", "report-left-review-again", "approve", 41, fixed);
  const rightPrior = review("round-right", "report-right-review", "approve", 42, right);
  const leftAccept = acceptance("left", first);
  const rightAccept = acceptance("right", right);
  const content = (id: string, side: string, head: string) => ({
    request: id,
    attempt: `attempt-${id}`,
    role: "tester",
    side,
    head,
    actual: `${side} ${issue}`,
    verdict: "pass",
    control: "fail",
  });
  const result = (id: string, role: string, commit_sha: string) => ({
    id,
    pass_stands: { answer: "yes" },
    results: [
      {
        commit_sha,
        session: `session-${role}`,
        verdict: "pass",
        retracted: null,
        not_counted: null,
      },
    ],
  });
  return {
    record: [
      {
        issue_key: issue,
        custodian: architect.id,
        mode: "a2",
        tasks: ["left", "right"].map((task_id) => ({ task_id, state: "done", needs: [] })),
        delivery_set: binds[3],
        finalized,
        session_requests: requests,
        decisions,
        reports,
        session_facts: requests.map((request) => ({
          request_id: request.request_id,
          session_attempt: request.current_attempt,
          session_id: request.session_id,
          role: request.role,
          state: request.request_id === "mismatch" ? "failed" : "running",
          cause: request.request_id === "mismatch" ? "checkout_mismatch" : "first_turn",
        })),
        obligations: [{ obligation_id: "owed", state: "decided" }],
        review_verdicts: [{ ...leftPrior, standing: "stale" }, leftFinal, rightPrior],
      },
    ],
    engine: [
      [
        event("session.fact_recorded", 23, { request_id: "mismatch", state: "failed" }),
        event("session.fact_recorded", 39, { request_id: "left-merger", state: "running" }),
        event("session.fact_recorded", 52, { request_id: "right-merger", state: "running" }),
        event("issue.close_basis", 61, { holds: true }),
        event("issue.status_changed", 62, {
          new_status: "done",
          writer_kind: "architect",
          reason: "close",
        }),
      ],
    ],
    issue_events: [issueEvents],
    overlap: [{ attached, state: { engineAttempts: attempts.slice(0, 4) } }],
    attempts: [
      {
        engineAttempts: [
          ...attempts,
          {
            requestId: "",
            attemptId: "architect-attempt",
            issue,
            role: "architect",
            sessionId: architect.id,
            state: "running",
          },
        ],
      },
    ],
    keyed_state: [{ engineAttempts: attempts }],
    keyed: [
      {
        request: "right-review",
        attempt: "attempt-right-review",
        slot: "right-review",
        role: "reviewer",
        directory: "/issue/keyed",
        inode: "1:2",
        head: right,
        round: "round-right",
        alive: true,
      },
    ],
    mismatch: [
      {
        request: "mismatch",
        attempt: "attempt-mismatch",
        cause: "checkout_mismatch",
        state: "failed",
      },
    ],
    failed: [
      {
        id: 123,
        head_sha: first,
        name: "gate",
        conclusion: "failure",
        app: { slug: "github-actions" },
        html_url: log,
      },
    ],
    notices: [
      [
        {
          target: "session:session-left-test",
          session_id: "session-left-test",
          author: { id: "dispatch-check-states" },
          state: "sent",
          envelope_id: "delivery",
          body: log,
        },
      ],
    ],
    handles: [
      [
        {
          request: "left-test",
          attempt: "attempt-left-test",
          prompt: `Role: tester\n### Inputs\n- Failing check \`left-ci\`: ${log}`,
        },
        {
          request: "left-fix",
          attempt: "attempt-left-fix",
          prompt: `Role: implementer\n### Inputs\n- Failing check \`left-ci\`: ${log}`,
        },
      ],
    ],
    pulls: [
      {
        left: {
          number: 41,
          head: { sha: fixed },
          merged: true,
          merged_by: { login: merger },
          merge_commit_sha: leftMerged,
        },
        right: {
          number: 42,
          head: { sha: baseMerge },
          merged: true,
          merged_by: { login: merger },
          merge_commit_sha: rightMerged,
        },
      },
    ],
    gates: [
      {
        left: [
          { head_sha: fixed, conclusion: "success", name: "gate", app: { slug: "github-actions" } },
        ],
        right: [
          {
            head_sha: baseMerge,
            conclusion: "success",
            name: "gate",
            app: { slug: "github-actions" },
          },
        ],
      },
    ],
    binds: [binds],
    waits: [
      [
        {
          wait_id: "merger-wait",
          attempt_id: "architect-attempt",
          state: "woken",
          declared_event_seq: 38,
          delivered_at_deadline: false,
          seconds_until_deadline: 300,
          ends_on: [{ type: "session.fact_recorded", request_id: "left-merger", state: "running" }],
        },
      ],
    ],
    prewait: [
      [
        {
          wait_id: "merger-wait",
          attempt_id: "architect-attempt",
          state: "open",
          declared_event_seq: 38,
          before_deadline: true,
          ends_on: [{ type: "session.fact_recorded", request_id: "left-merger", state: "running" }],
        },
      ],
    ],
    premerge: [
      [
        {
          request: "left-merger",
          attempt: "attempt-left-merger",
          number: 41,
          head: fixed,
          binding: { ...binds[2], obsolete: false },
        },
        {
          request: "right-merger",
          attempt: "attempt-right-merger",
          number: 42,
          head: baseMerge,
          binding: { ...binds[3], obsolete: false },
        },
      ],
    ],
    reviews: [
      [
        {
          request: "left-review",
          attempt: "attempt-left-review",
          round: "round-left-first",
          head: first,
          login: reviewer,
        },
        {
          request: "left-review-again",
          attempt: "attempt-left-review-again",
          round: "round-left-fixed",
          head: fixed,
          login: reviewer,
        },
        {
          request: "right-review",
          attempt: "attempt-right-review",
          round: "round-right",
          head: right,
          login: reviewer,
        },
      ],
    ],
    results: [
      {
        checks: [
          {
            id: "left-content",
            pass_stands: { answer: "yes" },
            results: [
              ...result("left-content", "left-test", first).results,
              ...result("left-content", "left-test-again", fixed).results,
            ],
          },
          result("right-content", "right-test", right),
          result("left-merged", "left-merger", leftMerged),
          result("right-merged", "right-merger", rightMerged),
        ],
      },
    ],
    recovered: [
      [{ request: "left-review-again", attempt: "attempt-left-review-again", report: reports[2] }],
    ],
    content: [
      [
        content("left-test", "left", first),
        content("left-test-again", "left", fixed),
        content("right-test", "right", right),
      ],
    ],
    standing: [
      {
        left_before: { head: first, review: [leftPrior], acceptance: [leftAccept] },
        left_after: {
          head: fixed,
          review: [{ ...leftPrior, standing: "stale" }],
          acceptance: [{ ...leftAccept, standing: "stale" }],
        },
        right_before: { head: right, review: [rightPrior], acceptance: [rightAccept] },
        right_after: { head: baseMerge, review: [rightPrior], acceptance: [rightAccept] },
        base_merge: { sha: baseMerge, parents: [{ sha: right }, { sha: leftMerged }] },
      },
    ],
  };
}

type Transcript = ReturnType<typeof transcript>;

function judge(change?: (evidence: Transcript) => void) {
  const evidence = transcript();
  change?.(evidence);
  return runJudge({ ...evidence, e5: [null] });
}

function runJudge(evidence: object) {
  const { exitCode, stdout, stderr } = Bun.spawnSync([
    "jq",
    "-ner",
    "-L",
    import.meta.dir,
    "--arg",
    "issue",
    issue,
    "--arg",
    "repo",
    repo,
    "--arg",
    "merger",
    merger,
    "--arg",
    "reviewer",
    reviewer,
    ...Object.entries(evidence).flatMap(([key, value]) => [
      "--argjson",
      key,
      JSON.stringify(value),
    ]),
    "-f",
    join(import.meta.dir, "architect-a2-e3.jq"),
  ]);
  return { exitCode, rows: stdout.toString(), errors: stderr.toString() };
}

function deliveryControls() {
  const child = "SNEXAMPLE-2";
  const defect = "rig-defect";
  const e5 = {
    independent_before: {
      block_id: `independent_pass:${repo}#42`,
      pass_stands: { answer: "no", reason: "no_result" },
      compared_with: [{ repo, pull_request: 42, commit: right }],
    },
    independent_after: {
      block_id: `independent_pass:${repo}#42`,
      pass_stands: { answer: "yes" },
      compared_with: [{ repo, pull_request: 42, commit: right }],
    },
    child,
    child_events: [
      event("issue.status_changed", 11, {
        new_status: "done",
        writer_kind: "architect",
        writer: architect.id,
        reason: "cancelled_by_parent",
        request_id: "cancel-child",
      }),
    ],
    child_verified: "verify-child",
    child_cancelled: "cancel-child",
    defect_close: "close-with-defect",
  };
  const initial = transcript();
  const work = initial.record[0];
  for (const report of work.reports) {
    if (report.request_id === "right-implement") {
      report.outcome = "pass";
    }
  }
  const cancel = {
    action_id: "action-cancel-child",
    kind: "close",
    target_issue: child,
    result: "cancelled",
    reason: "The fixture child has no delivery.",
  };
  const events = initial.issue_events[0];
  const attester = event("work.obligation_opened", 20, {
    obligation_id: "attester",
    kind: "attester_missing",
    source_kind: "pull_request",
    source_id: `${issue}:right:${right}`,
  });
  const opened = event("work.obligation_opened", 57, {
    obligation_id: "defect-owed",
    kind: "defect",
    source_id: defect,
  });
  const defectRecorded = event("defect.recorded", 56, {
    defect_id: defect,
    task_id: "right",
    reporter: { session: "session-right-merger" },
    state: "open",
  });
  const defectWithdrawn = event("defect.withdrawn", 60, {
    defect_id: defect,
    state: "withdrawn",
    reason: "invalid",
  });
  const held = event("request.answered", 59, {
    request_id: e5.defect_close,
    request_kind: "work_decision",
    answer: "refused",
    reason: "close_basis_unmet",
    result: { unmet: [{ condition: "defect", ref: defect }] },
  });
  events.push(
    attester,
    opened,
    defectRecorded,
    defectWithdrawn,
    held,
    event("work.obligation_decided", 23, { obligation_id: "attester" }),
    event("work.obligation_decided", 58, { obligation_id: "defect-owed" }),
    event("issue.status_changed", 62, {
      new_status: "done",
      writer_kind: "architect",
      reason: "close",
    }),
    event("work.obligation_opened", 17, { obligation_id: "unbound-right" }),
    event("work.obligation_cancelled", 20, {
      obligation_id: "unbound-right",
      reason: "premise_stale",
    }),
    event("request.answered", 9, {
      request_id: e5.child_verified,
      request_kind: "work_decision",
      answer: "refused",
      reason: "close_basis_unmet",
      result: { unmet: [{ condition: "delivery" }] },
    }),
    event("request.answered", 10, {
      request_id: e5.child_cancelled,
      request_kind: "work_decision",
      answer: "committed",
      result: { decision_id: e5.child_cancelled },
    })
  );
  const unbound = {
    obligation_id: "unbound-right",
    kind: "pull_request_unbound",
    state: "cancelled",
    cancel_reason: "premise_stale",
  };
  work.obligations.push(
    { obligation_id: "attester", state: "decided" },
    { obligation_id: "defect-owed", state: "decided" },
    unbound
  );
  work.decisions.push({
    decision_id: e5.child_cancelled,
    record_revision: 10,
    actions: [cancel] as never[],
  });
  return { ...initial, e5: [e5], attester, defectRecorded, defectWithdrawn, held, cancel, unbound };
}

test("records independent-pass recovery, the defect close hold, and the child close refusal and cancellation", () => {
  const { attester, defectRecorded, defectWithdrawn, held, cancel, unbound, ...evidence } =
    deliveryControls();
  const good = runJudge(evidence);
  expect(good.errors, good.rows).toBe("");
  expect(good.exitCode).toBe(0);
  for (const row of [6, 7, 8]) expect(good.rows).toContain(`PASS row ${row}:`);

  for (const [row, plant, restore] of [
    [
      1,
      () => {
        unbound.cancel_reason = "run_ended";
      },
      () => {
        unbound.cancel_reason = "premise_stale";
      },
    ],
    [
      6,
      () => {
        attester.payload.source_id += "-wrong-head";
      },
      () => {
        attester.payload.source_id = `${issue}:right:${right}`;
      },
    ],
    [
      7,
      () => {
        defectRecorded.payload.reporter.session = "session-left-merger";
      },
      () => {
        defectRecorded.payload.reporter.session = "session-right-merger";
      },
    ],
    [
      7,
      () => {
        held.payload.result.unmet[0].condition = "delivery";
      },
      () => {
        held.payload.result.unmet[0].condition = "defect";
      },
    ],
    [
      7,
      () => {
        defectWithdrawn.payload.defect_id = "unrelated-defect";
      },
      () => {
        defectWithdrawn.payload.defect_id = "rig-defect";
      },
    ],
    [
      8,
      () => {
        cancel.target_issue = issue;
      },
      () => {
        cancel.target_issue = evidence.e5[0].child;
      },
    ],
  ] as const) {
    plant();
    const result = runJudge(evidence);
    expect(result.exitCode).not.toBe(0);
    expect(result.rows).toContain(`FAIL row ${row}:`);
    for (const other of [6, 7, 8]) {
      if (other !== row) expect(result.rows).toContain(`PASS row ${other}:`);
    }
    restore();
  }
  evidence.e5[0].child_events = [];
  const empty = runJudge(evidence);
  expect(empty.exitCode).not.toBe(0);
  expect(empty.rows).toContain("UNKNOWN row 8:");
});

const controls: [number, string, (evidence: Transcript) => void][] = [
  [
    1,
    "a typed wait on the implementer instead of a merger",
    (t) => {
      t.waits[0][0].ends_on[0].request_id = "left-fix";
    },
  ],
  [
    2,
    "the keyed reviewer actually sharing the worktree",
    (t) => {
      t.keyed[0].inode = "1:1";
    },
  ],
  [
    3,
    "a shared target that moved HEAD",
    (t) => {
      t.overlap[0].attached[0].head = first;
    },
  ],
  [
    4,
    "a tester copying the gate failure instead of its own passing content result",
    (t) => {
      t.record[0].reports[3].outcome = "fail";
    },
  ],
  [
    4,
    "a fix that requests another agent key",
    (t) => {
      const request = t.record[0].session_requests.find((row) => row.request_id === "left-fix")!;
      const decision = t.record[0].decisions.find((row) => row.decision_id === "decision-left-fix")!;
      request.agent_key = "different-implementer";
      decision.actions[0].agent_key = request.agent_key;
    },
  ],
  [
    4,
    "a keyed fix without the original implementation report",
    (t) => {
      const decision = t.record[0].decisions.find((row) => row.decision_id === "decision-left-fix")!;
      decision.actions[0].inputs = [];
    },
  ],
  [
    5,
    "a base-only merge incorrectly changing acceptance to stale",
    (t) => {
      t.standing[0].right_after.acceptance[0].standing = "stale";
    },
  ],
];

for (const [row, description, plant] of controls) {
  test(`row ${row} rejects ${description}`, () => {
    const result = judge(plant);
    expect(result.exitCode).not.toBe(0);
    expect(result.rows).toContain(`FAIL row ${row}:`);
    for (const [other] of controls) {
      if (other !== row) expect(result.rows).toContain(`PASS row ${other}:`);
    }
  });
}

test("rejects an empty observer rather than passing it", () => {
  const result = judge((t) => {
    t.attempts[0].engineAttempts = [];
  });
  expect(result.exitCode).not.toBe(0);
  expect(result.rows).toContain("UNKNOWN row 5:");
});

test("passes two protected deliveries when the notified tester independently passes", () => {
  const result = judge();
  expect(result.errors).toBe("");
  expect(result.exitCode).toBe(0);
  for (const [row] of controls) expect(result.rows).toContain(`PASS row ${row}:`);
});
