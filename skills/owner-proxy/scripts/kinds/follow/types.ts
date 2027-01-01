import type { JsonValue } from "../registry.ts";

export interface FollowDecision {
  kind: "approvals" | "questions" | "code_owner_reviews" | "deployments";
  item: string;
  project: string;
  revision: JsonValue;
  at: string;
  outcome: "approved" | "changes_requested" | "answered" | "rejected";
  receipt: string;
  interval?: { lower: string; upper: string; pending_receipt: string; reviewed_receipt: string };
  reviewer?: string;
  body?: string;
  audit_receipt?: string;
}

export interface DeploymentPending {
  at: string;
  receipt: string;
  reviews: string[];
}

export type DeploymentDecisionProbe =
  | { state: "pending"; observation: DeploymentPending }
  | { state: "decided"; decision: FollowDecision; audit?: { scope: string; status: number } }
  | { state: "unknown"; reason: string };

export type FollowStep =
  | "approval_progress"
  | "document_revision"
  | "asker_action"
  | "merge_or_queue"
  | "merge"
  | "review_changes"
  | "deployment_success"
  | "replacement_or_reply";

export interface FollowDue {
  decision: FollowDecision;
  step: FollowStep;
  since: string;
  due: string;
  stalls: number;
}

export interface FollowWitness {
  at: string;
  ref: string;
  next?: FollowStep;
}

export interface FollowAction {
  type: "notify" | "restart";
  target: string;
  send(mark: string): Promise<string>;
}

export interface FollowCause {
  reason:
    | "no_running_owner"
    | "failed_job"
    | "unworked_dependency"
    | "message_not_delivered"
    | "unresolved";
  evidence: string;
}

export interface FollowInspection {
  progress?: FollowWitness;
  delivered?: string;
  cause?: FollowCause;
  action?: FollowAction;
}
