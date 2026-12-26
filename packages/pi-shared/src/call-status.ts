import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";

export function settledCallStatus(
  status: AgentStreamToolStatus | undefined,
  turnEnded: boolean
): AgentStreamToolStatus | undefined {
  return turnEnded && (status === undefined || status === "pending" || status === "in_progress")
    ? "incomplete"
    : status;
}
