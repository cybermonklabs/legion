import type { ProxyConfig } from "../../lib/config.ts";
import type { FollowDecision, FollowDue, FollowStep, FollowWitness } from "./types.ts";

type DueTimes = ProxyConfig["due"];

const steps = {
  approvals: { approved: "approval_progress", changes_requested: "document_revision" },
  questions: { answered: "asker_action" },
  code_owner_reviews: { approved: "merge_or_queue", changes_requested: "review_changes" },
  deployments: { approved: "deployment_success", rejected: "replacement_or_reply" },
} satisfies Record<FollowDecision["kind"], Partial<Record<FollowDecision["outcome"], FollowStep>>>;

const clocks = {
  approval_progress: "approval",
  document_revision: "approval",
  asker_action: "answer",
  merge_or_queue: "code_owner_review",
  merge: "code_owner_review",
  review_changes: "code_owner_review",
  deployment_success: "deployment",
  replacement_or_reply: "deployment",
} satisfies Record<FollowStep, keyof DueTimes>;

export function initialStep(
  kind: FollowDecision["kind"],
  outcome: FollowDecision["outcome"]
): FollowStep {
  const byOutcome: Partial<Record<FollowDecision["outcome"], FollowStep>> = steps[kind];
  const step = byOutcome[outcome];
  if (!step) throw new Error(`Invalid follow-through outcome ${outcome} for ${kind}`);
  return step;
}

export function followDeadline(step: FollowStep, since: string, due: DueTimes): string {
  return new Date(Date.parse(since) + due[clocks[step]]).toISOString();
}

export function nextDue(decision: FollowDecision, due: DueTimes): FollowDue {
  const step = initialStep(decision.kind, decision.outcome);
  return {
    decision,
    step,
    since: decision.at,
    due: followDeadline(step, decision.at, due),
    stalls: 0,
  };
}

export function progressFields(pending: FollowDue, witness: FollowWitness, due: DueTimes) {
  const duration = Date.parse(witness.at) - Date.parse(pending.since);
  if (!Number.isFinite(duration) || duration < 0 || !witness.ref) {
    throw new Error(`Invalid progress receipt for ${pending.decision.item}`);
  }
  if (
    witness.next !== undefined &&
    (pending.step !== "merge_or_queue" || witness.next !== "merge")
  ) {
    throw new Error(`Invalid follow-through transition from ${pending.step} to ${witness.next}`);
  }
  return {
    completed: { completed_at: witness.at, duration_ms: duration, evidence: witness.ref },
    next: witness.next
      ? {
          ...pending,
          step: witness.next,
          since: witness.at,
          due: followDeadline(witness.next, witness.at, due),
        }
      : undefined,
  };
}
