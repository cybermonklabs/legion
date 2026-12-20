// What a subagent's card shows of the child beyond its state: what it does now and its last calls,
// from Oh My Pi's live progress of the `task` call that runs it until the child's own file is read,
// and from that file after.
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagentCall,
  agentStreamFirstLine,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts";
import type { AgentWork } from "@legion/pi-shared/agent-work";
import { cardCallStatus } from "@legion/pi-shared/call-status";
import type { BranchCall, ChildTimes } from "./omp-jobs";
import { fields, ompToolKind, text } from "./omp-tool-kinds";

/** What a child does now, in one line: the call it runs, else its newest words, else its last
 *  call. Oh My Pi lists both its recent output and its recent calls newest first. */
export function activityOf(progress: Record<string, unknown>): string | undefined {
  const output = Array.isArray(progress.recentOutput) ? text(progress.recentOutput[0]) : undefined;
  const last = fields(Array.isArray(progress.recentTools) ? progress.recentTools[0] : undefined);
  const said =
    text(progress.currentToolIntent) ??
    text(progress.currentTool) ??
    output ??
    text(last?.intent) ??
    text(last?.tool);
  return said === undefined
    ? undefined
    : capAgentStreamText(agentStreamFirstLine(said), AGENT_STREAM_TOOL_LIMITS.activityChars);
}

/** A child's last calls, oldest first, from Oh My Pi's newest-first list of its finished calls,
 *  which keeps only whether each failed (`recentTools`): what a child's card shows until the
 *  child's own session file is read (`SessionFileCalls`). */
export function recentCallsOf(recentTools: unknown): AgentStreamSubagentCall[] | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return recentTools
    .slice(0, AGENT_STREAM_TOOL_LIMITS.recentCalls)
    .flatMap((raw): AgentStreamSubagentCall[] => {
      const call = fields(raw);
      const toolName = text(call?.tool);
      if (call === undefined || toolName === undefined) return [];
      const intent = text(call.intent);
      return [
        {
          kind: ompToolKind(toolName),
          status: call.isError === true ? "failed" : "completed",
          toolName: capAgentStreamLine(toolName),
          ...(intent && { title: capAgentStreamLine(agentStreamFirstLine(intent)) }),
        },
      ];
    })
    .reverse();
}

/** What a list of finished calls holds of the calls Oh My Pi reports in `recentTools`, as a key
 *  that changes when one more finishes. */
export function recentKey(recentTools: unknown): string | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return JSON.stringify(recentTools.map((raw) => [fields(raw)?.tool, fields(raw)?.endMs]));
}

/** A call of a child's own file as its card lists it, as on the child's page (`cardCallStatus`):
 *  `work` is what the file says of the work its calls started. */
export function cardCall<T extends ChildTimes>(
  call: BranchCall,
  work: AgentWork<T>,
  childEnded: boolean
): AgentStreamSubagentCall {
  const status = cardCallStatus(
    work,
    call.toolCallId,
    call.status,
    call.result !== undefined,
    childEnded
  );
  return {
    kind: ompToolKind(call.toolName),
    toolName: capAgentStreamLine(call.toolName),
    ...(status && { status }),
    ...(call.intent && { title: capAgentStreamLine(agentStreamFirstLine(call.intent)) }),
  };
}
