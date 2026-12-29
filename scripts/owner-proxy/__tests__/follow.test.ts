import { describe, expect, test } from "bun:test";
import {
  followDueProposal,
  followReport,
} from "../../../skills/owner-proxy/scripts/kinds/follow/report.ts";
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
    ["approvals", "approved", "2026-03-03T02:00:00.000Z"],
    ["approvals", "changes_requested", "2026-03-03T02:00:00.000Z"],
    ["questions", "answered", "2026-03-03T01:00:00.000Z"],
    ["code_owner_reviews", "approved", "2026-03-03T04:00:00.000Z"],
    ["code_owner_reviews", "changes_requested", "2026-03-03T04:00:00.000Z"],
    ["deployments", "approved", "2026-03-03T00:00:00.000Z"],
    ["deployments", "rejected", "2026-03-03T00:00:00.000Z"],
  ] as const)("%s %s measures from the source decision", (kind, outcome, deadline) => {
    expect(nextDue(decision(kind, outcome), due)).toMatchObject({
      since: at,
      due: deadline,
      stalls: 0,
    });
  });

  test("entering the merge queue completes the requested step", () => {
    const pending = nextDue(decision("code_owner_reviews", "approved"), due);
    const queuedAt = "2026-03-02T22:11:00.000Z";
    const change = progressFields(pending, { at: queuedAt, ref: "timeline:42" });
    expect(change).toEqual({
      completed_at: queuedAt,
      duration_ms: 660000,
      evidence: "timeline:42",
    });
  });
});

test("daily report includes a step whose source completion preceded the report window", () => {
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
        completed_at: "2026-03-02T22:20:00.000Z",
        duration_ms: 1200000,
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
      completed_at: "2026-03-02T22:20:00.000Z",
      duration_ms: 1200000,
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
  const row: ProxyEntry = {
    type: "followed",
    kind: bounded.kind,
    id: "followed",
    at: "2026-03-02T22:12:00.000Z",
    actor: "agent:fixture",
    session: "fixture",
    item: bounded.item,
    mode: "shadow",
    follow: nextDue(bounded, due),
    completed_at: "2026-03-02T22:10:00.250Z",
    duration_ms: 600250,
    evidence: "job:42",
  };
  const from = "2026-03-02T22:00:00.000Z";
  const to = "2026-03-09T22:00:00.000Z";
  const report = followReport([row], from, to);
  expect(report.elapsed).toMatchObject([{ duration_bounds_ms: { lower: 300250, upper: 600250 } }]);
  const replayed = { ...row, id: "later-day-replay", at: "2026-03-03T22:12:00.000Z" };
  expect(followReport([replayed, row], "2026-03-03T22:00:00.000Z", to).elapsed).toEqual([]);
  const proposal = followDueProposal(
    [row, { ...row, id: "same-source-replay" }, { ...row, id: "different-mode", mode: "decide" }],
    from,
    to,
    due
  );
  expect(proposal.find(({ key }) => key === "deployment")).toEqual({
    key: "deployment",
    completed_steps: 1,
    second_stalls: 0,
    longest_upper_ms: 600250,
    proposed_ms: 660000,
    configured_ms: 7200000,
  });
  expect(proposal.find(({ key }) => key === "approval")?.proposed_ms).toBeNull();
});
