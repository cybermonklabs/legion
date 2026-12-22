// What a subagent's row shows of the child beyond its state: its title, what it does now, and when
// its own file has more to read, the last two from Oh My Pi's live progress of the `task` call that
// runs it.
import {
  AGENT_STREAM_TOOL_LIMITS,
  agentStreamFirstLine,
  capAgentStreamText,
} from "@legion/contracts";
import { fields, text } from "./omp-tool-kinds";

/** The title a child's row shows, from the record that first names it, a `task` item. */
export function childTitle(record: Record<string, unknown>, id: string): string {
  const words = text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
  return capAgentStreamText(agentStreamFirstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars);
}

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

/** What a list of finished calls holds of the calls Oh My Pi reports in `recentTools`, as a key
 *  that changes when one more finishes, so the child's own file is read again. */
export function recentKey(recentTools: unknown): string | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return JSON.stringify(recentTools.map((raw) => [fields(raw)?.tool, fields(raw)?.endMs]));
}
