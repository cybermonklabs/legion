import { isGithubDefaultBranchWorkflowSubject } from "@legion/contracts";
import { type InboundEnvelope, parseFrameJSON } from "@legion/envoy-client/delivery";

/**
 * The facts that decide whether an inbound relay frame is an explicit green run on a controller's
 * role-owned watched workflow topic.
 */
export interface WatchedWorkflowSuppressionInput {
  readonly watchedWorkflowsRoleOwned: boolean;
  readonly isRoleBound: boolean;
  readonly subject: string;
  readonly envelope: Pick<InboundEnvelope, "source" | "payload"> | undefined;
}

/**
 * Whether `subject` names a completed run of a workflow on its repository's default branch:
 * `notifications.github.<owner>.<repo>.default_branch.workflow.<workflow>.completed.<event>`.
 */
export function isCompletedGithubDefaultBranchWorkflowSubject(subject: string): boolean {
  return isGithubDefaultBranchWorkflowSubject(subject) && subject.split(".")[7] === "completed";
}

/**
 * Whether an inbound frame is an explicit `"success"` run on a controller's role-owned watched
 * completed default-branch workflow topic, and should be acknowledged and suppressed before any
 * claim, card or model turn.
 *
 * Every other frame fails open (`false`): non-controller sessions, non-role-bound subscriptions,
 * non-completed workflow actions, non-GitHub envelopes, missing/non-string/unreadable/non-object
 * payloads, and every conclusion other than literal `"success"`. Summary text is never inspected.
 */
export function shouldSuppressControllerWatchedWorkflowSuccess(
  input: WatchedWorkflowSuppressionInput
): boolean {
  if (!input.watchedWorkflowsRoleOwned || !input.isRoleBound) return false;
  if (!isCompletedGithubDefaultBranchWorkflowSubject(input.subject)) return false;
  if (input.envelope?.source !== "github" || typeof input.envelope.payload !== "string") {
    return false;
  }
  let parsed: unknown;
  try {
    parsed = parseFrameJSON(input.envelope.payload);
  } catch {
    return false;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return false;
  return (
    Object.hasOwn(parsed, "conclusion") &&
    (parsed as Readonly<Record<string, unknown>>).conclusion === "success"
  );
}
