import type { JsonValue } from "../registry.ts";

export interface FollowDecision {
  kind: "approvals" | "questions" | "code_owner_reviews" | "deployments";
  item: string;
  project: string;
  revision: JsonValue;
  at: string;
  outcome: "approved" | "changes_requested" | "answered" | "rejected";
  receipt: string;
  interval?: {
    lower: string;
    upper: string;
    pending_receipt: string;
    reviewed_receipt: string;
    pending_read_at?: string;
    reviewed_read_at?: string;
  };
  reviewer?: string;
  body?: string;
  audit_receipt?: string;
}

export interface DeploymentPending {
  at: string;
  read_at?: string;
  receipt: string;
  reviews: string[];
}

export type DeploymentDecisionProbe =
  | { state: "out_of_scope" }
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
  decision_window_ms?: number;
}

export interface FollowWitness {
  at: string;
  ref: string;
  observed?: true;
}

export interface FollowAction {
  type: "notify" | "restart";
  target: string;
  retryOf?: string;
  retrySource?: { comment: string; author?: string };
  send(mark: string, beforeWrite?: () => Promise<boolean>): Promise<string | undefined>;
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
  outOfScope?: true;
  delivered?: string;
  cause?: FollowCause;
  action?: FollowAction;
  retries?: readonly FollowAction[];
}
