import { expect, test } from "bun:test";
import { join } from "node:path";

const repo = "example/widgets";
const commit = "1".repeat(40);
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

function judge(
  legacy: readonly string[],
  attempts = ["architect", "implementer", "merger", "retro"],
  mergerAtDeadline = true
) {
  const fixtures = {
    record: [
      {
        mode: "a2",
        session_requests: requests,
        session_facts: requests.map(({ request_id, current_attempt }) => ({
          request_id,
          state: "running",
          session_attempt: current_attempt,
        })),
        decisions: [{ actions: [{ action_id: "one" }] }],
        reports: [
          { request_id: "implementer", summary: "e1-implementer-base-overlay" },
          { request_id: "merger", evidence: { end_commit: commit } },
        ],
        finalized: [merged],
        delivery_set: {
          record_revision: 7,
          pull_requests: [{ repo, number: 42, task_id: "build" }],
        },
        tasks: [{ task_id: "build", state: "done" }],
      },
    ],
    events: [
      [
        ...workerEvents,
        event("work.obligation_opened", 12, { obligation_id: "owed" }),
        event("work.obligation_decided", 13, { obligation_id: "owed" }),
        event("issue.close_basis", 14, { holds: true }),
        event("issue.status_changed", 15, {
          new_status: "done",
          writer_kind: "architect",
          reason: "close",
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
        ...workerEvents,
        event("work.task_terminal", 14, { task_id: "build", outcome: "done" }),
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
        engineAttempts: [
          { requestId: "implementer", attemptId: "implementer-attempt", state: "running" },
        ],
      },
    ],
    a1_audit: [{ attempts, legacy }],
  };
  return Bun.spawnSync([
    "jq",
    "-ner",
    "-L",
    import.meta.dir,
    "--arg",
    "repo",
    repo,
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

test("the held after-merge check succeeds only after the merger wakes at its deadline", () => {
  expect(judge([]).exitCode).toBe(0);
  const eventWake = judge([], undefined, false);
  expect(eventWake.stderr.toString()).toContain(
    "the merger did not wake at its short check deadline"
  );
  expect(eventWake.exitCode).not.toBe(0);
});
