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

export function followDurationKey(step: FollowStep): keyof DueTimes {
  return clocks[step];
}

export function followDeadline(step: FollowStep, since: string, due: DueTimes): string {
  return new Date(Date.parse(since) + due[clocks[step]]).toISOString();
}

export function currentFollowDeadline(
  { decision, step, since }: Pick<FollowDue, "decision" | "step" | "since">,
  due: DueTimes
): string {
  const start = since === decision.at ? (decision.interval?.upper ?? since) : since;
  return followDeadline(step, start, due);
}

export function nextDue(decision: FollowDecision, due: DueTimes): FollowDue {
  const step = initialStep(decision.kind, decision.outcome);
  const deadline = currentFollowDeadline({ decision, step, since: decision.at }, due);
  const window = decision.interval
    ? Date.parse(decision.interval.upper) - Date.parse(decision.interval.lower)
    : 0;
  return {
    decision,
    step,
    since: decision.at,
    due: deadline,
    stalls: 0,
    ...(window > due[clocks[step]] && { decision_window_ms: window }),
  };
}

export function progressFields(pending: FollowDue, witness: FollowWitness) {
  const duration = Date.parse(witness.at) - Date.parse(pending.since);
  if (!Number.isFinite(duration) || duration < 0 || !witness.ref) {
    throw new Error(`Invalid progress receipt for ${pending.decision.item}`);
  }
  return {
    completed_at: witness.at,
    duration_ms: duration,
    evidence: witness.ref,
    ...(witness.observed && { completion_observed: true }),
  };
}
