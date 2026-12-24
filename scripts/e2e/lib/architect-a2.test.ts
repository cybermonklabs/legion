import { expect, test } from "bun:test";
import { join } from "node:path";

const repo = "example/widgets";
const commit = "1".repeat(40);
const issue = "RIG-1";
const overlayMarker = "e1-implementer-base-overlay-11111111-1111-4111-8111-111111111111";
const requests = ["implementer", "retro", "merger"].map((role) => ({
  role,
  request_id: role,
  current_attempt: `${role}-attempt`,
}));
const merged = {
  repo,
  base_ref: "main",
  number: 42,
  outcome: "merged",
  protected_base: true,
  in_delivery_set: true,
  merged_commit: commit,
};
const report = (role: string) => ({
  request_id: role,
  session_attempt: `${role}-attempt`,
  outcome: "done",
  late: false,
});
const event = (type: string, seq: number, payload: object) => ({
  type,
  issue_key: issue,
  run_epoch: 1,
  mode: "a2",
  mode_epoch: 2,
  seq,
  event_seq: seq,
  payload,
});
const refusal = (seq: number, ...conditions: string[]) =>
  event("request.answered", seq, {
    request_kind: "work_decision",
    answer: "refused",
    reason: "close_basis_unmet",
    result: { unmet: conditions.map((condition) => ({ condition })) },
  });
const waits = {
  wait_id: "wait-1",
  attempt_id: "architect-attempt",
  declared_event_seq: 2,
  ends_on: [{ type: "work.obligation_opened" }],
};
const workerEvents = [
  event("work.session_requested", 1, { request_id: "implementer" }),
  event("work.report_recorded", 3, report("implementer")),
  event("work.session_requested", 4, { request_id: "retro" }),
  event("work.session_requested", 5, { request_id: "merger" }),
  event("request.answered", 6, {
    request_kind: "delivery_set",
    answer: "committed",
    result: { record_revision: 7 },
  }),
  refusal(7, "delivery", "after_merge"),
  event("pull_request.finalized", 8, merged),
  refusal(9, "after_merge"),
  event("work.report_recorded", 10, report("retro")),
  event("work.report_recorded", 11, report("merger")),
];
const engineWorkerEvents = workerEvents.map((row) =>
  row.type === "pull_request.finalized" ? { ...row, payload: {} } : row
);

const stateAttempts = requests.map(({ role, request_id, current_attempt }) => ({
  issue,
  role,
  requestId: request_id,
  attemptId: current_attempt,
  sessionId: `${role}-session`,
  state: "ended",
}));

const runningFacts = requests.map(({ request_id, current_attempt }) => ({
  fact_id: `${request_id}-launch`,
  request_id,
  state: "running",
  session_attempt: current_attempt,
  session_id: `${request_id}-session`,
}));
const mergerWakeFacts = [
  ...runningFacts,
  ...["permission", "deadline"].map((wake) => ({
    ...runningFacts[2],
    fact_id: `merger-${wake}-wake`,
  })),
];

function judge(
  legacy: readonly string[],
  attempts = ["architect", "implementer", "merger", "retro"],
  mergerAtDeadline = true,
  {
    finalAttempts = stateAttempts,
    engineEvents = engineWorkerEvents,
    issueEvents = workerEvents,
    sessionFacts = runningFacts,
    omitTerminal = false,
    taskId = "build",
    terminal = event("work.task_terminal", 14, { task_id: taskId, outcome: "done" }),
    overlaySummary = "Implemented the requested change.",
    evidenceLink = null,
    actions = [{ action_id: "one" }],
    laterBasis,
    architectStarts = 1,
  }: {
    finalAttempts?: typeof stateAttempts;
    engineEvents?: typeof workerEvents;
    issueEvents?: typeof workerEvents;
    sessionFacts?: typeof runningFacts;
    omitTerminal?: boolean;
    taskId?: string;
    terminal?: (typeof workerEvents)[number];
    overlaySummary?: string;
    evidenceLink?: string | null;
    actions?: { action_id?: string }[];
    laterBasis?: (typeof workerEvents)[number];
    architectStarts?: number;
  } = {}
) {
  const fixtures = {
    record: [
      {
        mode: "a2",
        session_requests: requests.map((request) => ({ ...request, task_id: taskId })),
        session_facts: sessionFacts,
        decisions: [{ actions }],
        reports: [
          { request_id: "implementer", summary: overlaySummary, evidence: { link: evidenceLink } },
          { request_id: "merger", evidence: { end_commit: commit } },
        ],
        finalized: [merged],
        delivery_set: {
          record_revision: 7,
          pull_requests: [{ repo, number: 42, task_id: taskId }],
        },
        tasks: [{ task_id: taskId, state: "done" }],
      },
    ],
    events: [
      [
        ...engineEvents,
        event("work.obligation_opened", 12, { obligation_id: "owed" }),
        event("work.obligation_decided", 13, { obligation_id: "owed" }),
        event("issue.close_basis", 14, { holds: true }),
        ...(laterBasis ? [laterBasis] : []),
        event("issue.status_changed", 16, {
          new_status: "done",
          writer_kind: "architect",
          reason: "close",
          previous_run_epoch: 1,
        }),
      ],
    ],
    architect_events: [
      [
        {
          ...event("issue.claimed", 0, {
            claim: { actor: { id: "architect" } },
            reason: "claimed",
          }),
          actor: { kind: "session", id: "architect" },
        },
        ...issueEvents,
        ...(omitTerminal ? [] : [terminal]),
      ],
    ],
    before: [
      {
        custodian: "architect",
        session_facts: [{ role: "architect", state: "running", session_id: "architect" }],
      },
    ],
    waits: [[{ ...waits, state: "woken", delivered_at: 1, deadline: 2 }]],
    waits_before: [[{ ...waits, state: "open" }]],
    merger_wait_before: [{ wait_id: "merger-check", state: "open" }],
    merger_waits: [
      [
        {
          wait_id: "merger-check",
          attempt_id: "merger-attempt",
          waiting_on: "rig after-merge check",
          state: "woken",
          declared_event_seq: 9,
          seconds_until_deadline: 30,
          delivered_at_deadline: mergerAtDeadline,
        },
      ],
    ],
    live_state: [
      {
        engineAttempts: [{ ...stateAttempts[0], state: "running" }],
      },
    ],
    final_state: [{ engineAttempts: finalAttempts }],
    a1_audit: [{ attempts, legacy, architect_starts: architectStarts }],
  };
  return Bun.spawnSync([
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
    "overlay_marker",
    overlayMarker,
    ...Object.entries(fixtures).flatMap(([key, value]) => [
      "--argjson",
      key,
      JSON.stringify(value),
    ]),
    "-f",
    join(import.meta.dir, "architect-a2.jq"),
  ]);
}

test("the A2 judge rejects each legacy effect on the otherwise successful issue", () => {
  const clean = judge([]);
  expect(clean.stderr.toString()).toBe("");
  expect(clean.exitCode).toBe(0);
  for (const kind of [
    "architect-stalled",
    "worker-silent",
    "pr-merged",
    "pending-task",
    "default-plan",
    "tree-stalled",
    "idle-release",
    "legacy-close",
    "design-gate",
    "phase-reminder",
    "legacy-start",
  ]) {
    const red = judge([kind]);
    expect(red.stderr.toString()).toContain(`A1 effects reached the A2 issue: ${kind}`);
    expect(red.exitCode).not.toBe(0);
  }
  const missing = judge([], []);
  expect(missing.stderr.toString()).toContain(
    "A1 audit did not observe the four A2 session intents"
  );
  expect(missing.exitCode).not.toBe(0);
});

test("the A2 audit intent cannot stand in for an observed architect process start", () => {
  expect(judge([]).exitCode).toBe(0);
  const result = judge([], undefined, true, { architectStarts: 0 });
  expect(result.stderr.toString()).toContain(
    "A1 audit did not observe an A2 architect process start"
  );
  expect(result.exitCode).not.toBe(0);
});

test("the A2 judge rejects a report that received the untrusted non-default overlay", () => {
  const result = judge([], undefined, true, { overlaySummary: overlayMarker });
  expect(result.stderr.toString()).toContain(
    "the implementer received the non-default role overlay"
  );
  expect(result.exitCode).not.toBe(0);
});

test("the A2 judge rejects the non-default marker anywhere in the implementer report", () => {
  expect(judge([]).exitCode).toBe(0);
  const result = judge([], undefined, true, {
    evidenceLink: `https://example.invalid/evidence/${overlayMarker}`,
  });
  expect(result.stderr.toString()).toContain(
    "the implementer received the non-default role overlay"
  );
  expect(result.exitCode).not.toBe(0);
});

test("the A2 judge accepts a report without the current non-default overlay marker", () => {
  const result = judge([], undefined, true, {
    overlaySummary:
      "The main role text had e1-implementer-base-overlay-old but not this run's marker.",
  });
  expect(result.exitCode, result.stderr.toString()).toBe(0);
});

test("the held after-merge check succeeds only after the merger wakes at its deadline", () => {
  expect(judge([]).exitCode).toBe(0);
  const eventWake = judge([], undefined, false);
  expect(eventWake.stderr.toString()).toContain(
    "the merger did not wake at its short check deadline"
  );
  expect(eventWake.exitCode).not.toBe(0);
});

test("the A2 judge requires exactly one state attempt for every worker request", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const finalAttempts of [
    stateAttempts.filter(({ role }) => role !== "retro"),
    [...stateAttempts, { ...stateAttempts[2], attemptId: "extra-merger-attempt" }],
    stateAttempts.map((attempt) =>
      attempt.role === "merger" ? { ...attempt, issue: "OTHER-1" } : attempt
    ),
  ]) {
    const result = judge([], undefined, true, { finalAttempts });
    expect(result.stderr.toString()).toContain(
      "legion state did not show exactly one matching attempt for every worker request"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("the A2 judge refuses an unrequested or duplicate worker start", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const request_id of ["not-requested", "implementer"]) {
    const result = judge([], undefined, true, {
      engineEvents: [...engineWorkerEvents, event("work.session_requested", 12, { request_id })],
    });
    expect(result.stderr.toString()).toContain(
      "session request events do not match the work record"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("the A2 judge requires the protected merge of the bound pull request after the merger request", () => {
  expect(judge([]).exitCode).toBe(0);
  const early = judge([], undefined, true, {
    engineEvents: engineWorkerEvents.map((row) =>
      row.type === "pull_request.finalized" ? { ...row, event_seq: 2 } : row
    ),
  });
  const foreign = judge([], undefined, true, {
    issueEvents: workerEvents.map((row) =>
      row.type === "pull_request.finalized" ? { ...row, payload: { ...merged, number: 47 } } : row
    ),
  });
  for (const result of [early, foreign]) {
    expect(result.stderr.toString()).toContain(
      "the bound pull request did not finalize after its merger request"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("the A2 judge accepts a task terminal receipt in Dispatch's issue event envelope", () => {
  const result = judge([], undefined, true, {
    terminal: event("work.task_terminal", 14, {
      type: "work.task_terminal",
      payload: { task_id: "build", outcome: "done" },
    }),
  });
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
});

test("the A2 judge follows a recorded task ID that differs from the fixture plan label", () => {
  const result = judge([], undefined, true, { taskId: "00000000-0000-4000-8000-000000000006" });
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
});

test("the A2 judge accepts several running facts for one attempt", () => {
  const result = judge([], undefined, true, { sessionFacts: mergerWakeFacts });
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
});

test("the A2 judge rejects running facts for a second attempt of the same request", () => {
  const result = judge([], undefined, true, {
    sessionFacts: [
      ...mergerWakeFacts,
      { ...runningFacts[2], fact_id: "second-merger-launch", session_attempt: "second-merger" },
    ],
  });
  expect(result.stderr.toString()).toContain("report identity or running handshake");
  expect(result.exitCode).not.toBe(0);
});

test("PA:193 requires a distinct ID on every action", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const actions of [[{}], [{ action_id: "one" }, { action_id: "one" }]]) {
    const result = judge([], undefined, true, { actions });
    expect(result.stderr.toString()).toContain("missing or repeated action IDs");
    expect(result.exitCode).not.toBe(0);
  }
});

test("PA:193 requires each opened obligation to be decided exactly once", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const extra of [
    event("work.obligation_opened", 12, { obligation_id: "unsettled" }),
    event("work.obligation_decided", 13, { obligation_id: "owed" }),
  ]) {
    const result = judge([], undefined, true, { engineEvents: [...engineWorkerEvents, extra] });
    expect(result.stderr.toString()).toContain("the opened obligations were not each decided once");
    expect(result.exitCode).not.toBe(0);
  }
});

test("PA:193 forbids requesting either closing role before the planned step passed", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const role of ["retro", "merger"]) {
    const result = judge([], undefined, true, {
      engineEvents: engineWorkerEvents.map((row) =>
        row.type === "work.session_requested" &&
        "request_id" in row.payload &&
        row.payload.request_id === role
          ? { ...row, event_seq: 2 }
          : row
      ),
    });
    expect(result.stderr.toString()).toContain(
      "retro or merger was requested before the last planned step passed"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("PA:193 requires binding after both closing-role requests and before the merge", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const seq of [4, 9]) {
    const result = judge([], undefined, true, {
      issueEvents: workerEvents.map((row) =>
        row.type === "request.answered" && row.seq === 6 ? { ...row, seq } : row
      ),
    });
    expect(result.stderr.toString()).toContain(
      "delivery was not bound after both role requests and before the merge"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("PA:193 requires close refusals both before the merge and while its check is pending", () => {
  expect(judge([]).exitCode).toBe(0);
  for (const seq of [7, 9]) {
    const result = judge([], undefined, true, {
      issueEvents: workerEvents.filter((row) => row.seq !== seq),
    });
    expect(result.stderr.toString()).toContain(
      "verified close was not refused before and after merge while its check was pending"
    );
    expect(result.exitCode).not.toBe(0);
  }
});

test("PA:193 rejects a close when the authoritative basis stopped holding before done", () => {
  expect(judge([]).exitCode).toBe(0);
  const result = judge([], undefined, true, {
    laterBasis: event("issue.close_basis", 15, { holds: false }),
    engineEvents: engineWorkerEvents,
  });
  expect(result.stderr.toString()).toContain("issue closed before the basis held");
  expect(result.exitCode).not.toBe(0);
});

test("running facts from wakes do not mask the A2 judge's missing terminal receipt control", () => {
  const result = judge([], undefined, true, { sessionFacts: mergerWakeFacts, omitTerminal: true });
  expect(result.stderr.toString()).toContain(
    "the fixture task did not record exactly one done transition"
  );
  expect(result.exitCode).not.toBe(0);
});
