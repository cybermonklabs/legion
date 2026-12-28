import {
  AGENT_STREAM_TOOL_LIMITS,
  agentStreamFirstLine,
  capAgentStreamText,
} from "@legion/contracts";
import { fields, text } from "./omp-tool-kinds";

export function childTitle(record: Record<string, unknown>, id: string): string {
  const words = text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
  return capAgentStreamText(agentStreamFirstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars);
}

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

export function recentKey(recentTools: unknown): string | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return JSON.stringify(recentTools.map((raw) => [fields(raw)?.tool, fields(raw)?.endMs]));
}
