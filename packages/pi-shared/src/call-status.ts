// The status a call goes out with where no result of it says one: on its message and on a child's
// card alike.
import type { AgentStreamToolStatus } from "@legion/contracts/agent-stream-tools";
import type { AgentWork } from "./agent-work";

/**
 * The status a call with no result goes out with: `incomplete` once its turn has ended
 * (`turnEnded`) where its own status is open (none, `pending` or `in_progress`), else its own. A
 * call's message and a child's card both read a call with no result by this rule.
 */
export function settledCallStatus(
  status: AgentStreamToolStatus | undefined,
  turnEnded: boolean
): AgentStreamToolStatus | undefined {
  return turnEnded && (status === undefined || status === "pending" || status === "in_progress")
    ? "incomplete"
    : status;
}

/**
 * The status a subagent's card gives one of the subagent's own calls, as its page gives it: where a
 * result answered the call (`answered`), the status of the work the call started, else `own`;
 * where none did, `own` read as a call with no result (`settledCallStatus`), `incomplete` in place
 * of an open status once the subagent has ended (`childEnded`). `work` is what the subagent's own
 * records say of the work its calls started.
 */
export function cardCallStatus<T>(
  work: AgentWork<T>,
  toolCallId: string,
  own: AgentStreamToolStatus | undefined,
  answered: boolean,
  childEnded: boolean
): AgentStreamToolStatus | undefined {
  if (!answered) return settledCallStatus(own, childEnded);
  return work.callStatus(toolCallId) ?? own;
}
