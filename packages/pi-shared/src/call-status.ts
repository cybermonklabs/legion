// The status a call goes out with where no result of it says one, on every surface alike.
import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";

/**
 * The status a call with no result goes out with: `incomplete` once its turn has ended
 * (`turnEnded`) where its own status is open (none, `pending` or `in_progress`), else its own.
 * Every surface that draws a call with no result reads it by this rule.
 */
export function settledCallStatus(
  status: AgentStreamToolStatus | undefined,
  turnEnded: boolean
): AgentStreamToolStatus | undefined {
  return turnEnded && (status === undefined || status === "pending" || status === "in_progress")
    ? "incomplete"
    : status;
}
