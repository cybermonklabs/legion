import { describe, expect, test } from "bun:test";
import { followReport } from "../../../skills/owner-proxy/scripts/kinds/follow/report.ts";
import { nextDue, progressFields } from "../../../skills/owner-proxy/scripts/kinds/follow/steps.ts";
import type {
  FollowDecision,
  FollowDue,
} from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const at = "2026-03-02T22:00:00.000Z";
const base = {
  item: "dispatch://EXAMPLE-42/ask/test",
  project: "EXAMPLE",
  revision: null,
  at,
  receipt: "decision:42",
};
const due = {
  approval: 4 * 3600000,
  answer: 3 * 3600000,
  code_owner_review: 6 * 3600000,
  deployment: 2 * 3600000,
};

function decision(
  kind: FollowDecision["kind"],
  outcome: FollowDecision["outcome"]
): FollowDecision {
  return { ...base, kind, outcome };
}

describe("R12 deadlines", () => {
  test.each([
    ["approvals", "approved", "approval_progress", "2026-03-03T02:00:00.000Z"],
    ["approvals", "changes_requested", "document_revision", "2026-03-03T02:00:00.000Z"],
    ["questions", "answered", "asker_action", "2026-03-03T01:00:00.000Z"],
    ["code_owner_reviews", "approved", "merge_or_queue", "2026-03-03T04:00:00.000Z"],
    ["code_owner_reviews", "changes_requested", "review_changes", "2026-03-03T04:00:00.000Z"],
    ["deployments", "approved", "deployment_success", "2026-03-03T00:00:00.000Z"],
    ["deployments", "rejected", "replacement_or_reply", "2026-03-03T00:00:00.000Z"],
  ] as const)("%s %s measures from the source decision", (kind, outcome, step, deadline) => {
    expect(nextDue(decision(kind, outcome), due)).toMatchObject({
      since: at,
      step,
      due: deadline,
      stalls: 0,
    });
  });

  test("a queue entry before the deadline records its own elapsed time and starts the merge clock", () => {
    const pending = nextDue(decision("code_owner_reviews", "approved"), due);
    const queuedAt = "2026-03-02T22:11:00.000Z";
    const change = progressFields(
      pending,
      { at: queuedAt, ref: "timeline:42", next: "merge" },
      due
    );
    expect(change.completed).toMatchObject({
      completed_at: queuedAt,
      duration_ms: 660000,
      evidence: "timeline:42",
    });
    expect(change.next).toMatchObject({
      step: "merge",
      since: queuedAt,
      due: "2026-03-03T04:11:00.000Z",
    });
  });
});

test("daily report uses source completion time and lists the second stall once per item", () => {
  const answered = decision("questions", "answered");
  const pending: FollowDue = nextDue(answered, due);
  const row = (id: string, time: string, fields: Record<string, unknown>): ProxyEntry => ({
    id,
    at: time,
    type: "followed",
    kind: answered.kind,
    item: answered.item,
    project: answered.project,
    revision: null,
    mode: "shadow",
    actor: "agent:fixture",
    session: "fixture",
    follow: pending,
    ...fields,
  });
  const report = followReport(
    [
      row("one", "2026-03-03T01:00:00.000Z", {
        stalls: 1,
        cause: { reason: "no_running_owner", evidence: "session:42" },
      }),
      row("two", "2026-03-03T04:00:00.000Z", {
        stalls: 2,
        cause: { reason: "unworked_dependency", evidence: "dispatch://EXAMPLE-41" },
      }),
      row("three", "2026-03-03T05:00:00.000Z", {
        completed_at: "2026-03-03T04:20:00.000Z",
        duration_ms: 22800000,
        evidence: "comment:42",
      }),
    ],
    "2026-03-03T00:00:00.000Z",
    "2026-03-04T00:00:00.000Z"
  );
  expect(report.stalled).toEqual([
    {
      item: answered.item,
      kind: "questions",
      step: "asker_action",
      stalls: 2,
      cause: { reason: "unworked_dependency", evidence: "dispatch://EXAMPLE-41" },
    },
  ]);
  expect(report.elapsed).toEqual([
    {
      item: answered.item,
      kind: "questions",
      step: "asker_action",
      started_at: at,
      completed_at: "2026-03-03T04:20:00.000Z",
      duration_ms: 22800000,
      evidence: "comment:42",
    },
  ]);
});

test("a bounded deployment decision gives a range for the elapsed first step", () => {
  const initial = decision("deployments", "approved");
  const bounded: FollowDecision = {
    ...initial,
    item: "https://github.com/example/service/actions/runs/42#environment-8",
    interval: {
      lower: at,
      upper: "2026-03-02T22:05:00.000Z",
      pending_receipt: "/pending",
      reviewed_receipt: "/approvals",
    },
  };
  const report = followReport(
    [
      {
        type: "followed",
        kind: bounded.kind,
        id: "followed",
        at: "2026-03-02T22:12:00.000Z",
        actor: "agent:fixture",
        session: "fixture",
        item: bounded.item,
        follow: nextDue(bounded, due),
        completed_at: "2026-03-02T22:10:00.000Z",
        duration_ms: 600000,
        evidence: "job:42",
      },
    ],
    "2026-03-02T22:00:00.000Z",
    "2026-03-02T23:00:00.000Z"
  );
  expect(report.elapsed).toMatchObject([{ duration_bounds_ms: { lower: 300000, upper: 600000 } }]);
});
