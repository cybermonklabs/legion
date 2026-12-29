import type { AgentStreamPart, AgentStreamToolResult } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  capAgentStreamText,
} from "@legion/contracts/agent-stream";
import {
  type AgentStreamPlan,
  type AgentStreamPlanChange,
  type AgentStreamToolResultView,
  capAgentStreamList,
  readAgentStreamToolCallView,
  readAgentStreamToolEnd,
  readAgentStreamToolKind,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
  readAgentStreamToolTime,
} from "@legion/contracts/agent-stream-tools";
import { STORED_SOURCE } from "./read-once";

export type AgentStreamToolCallFields = Partial<
  Pick<Extract<AgentStreamPart, { type: "tool-call" }>, "kind" | "status" | "startedAt" | "view">
>;

export type AgentStreamToolResultFields = Partial<
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
>;

export interface AgentStreamToolCall {
  readonly id: string;
  readonly name: string;
  readonly arguments: unknown;
}

export interface AgentStreamToolOutcome {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly isError: boolean;
  readonly timestamp: unknown;
  readonly details: unknown;
  readonly content: unknown;
}

export interface AgentStreamToolDescriber {
  readonly call: (call: AgentStreamToolCall) => AgentStreamToolCallFields;
  readonly result: (result: AgentStreamToolOutcome) => AgentStreamToolResultFields;
}

export interface AgentStreamToolFrames {
  readonly describer: AgentStreamToolDescriber | undefined;
  readonly started: ReadonlyMap<string, number>;
  readonly ended: ReadonlySet<string>;
  readonly results: WeakMap<object, AgentStreamToolResultFields>;
}

export const TOOL_STARTS_KEPT = 1_024;

export function callsTool(content: unknown, toolCallId: string): boolean {
  return (
    Array.isArray(content) &&
    content.some(
      (part: unknown) =>
        typeof part === "object" &&
        part !== null &&
        "type" in part &&
        part.type === "toolCall" &&
        "id" in part &&
        part.id === toolCallId
    )
  );
}

export function describedCall(
  tools: AgentStreamToolFrames | undefined,
  call: AgentStreamToolCall
): AgentStreamToolCallFields {
  if (tools?.describer === undefined) return {};
  let fields: AgentStreamToolCallFields;
  try {
    fields = tools.describer.call(call);
  } catch {
    fields = {};
  }
  const kind = readAgentStreamToolKind(fields.kind);
  const view = readAgentStreamToolCallView(fields.view);
  const startedAt = readAgentStreamToolTime(fields.startedAt) ?? tools.started.get(call.id);
  const status =
    readAgentStreamToolStatus(fields.status) ??
    (tools.started.has(call.id) && !tools.ended.has(call.id) ? "in_progress" : undefined);
  return {
    ...(kind !== undefined && { kind }),
    ...(status !== undefined && { status }),
    ...(startedAt !== undefined && { startedAt }),
    ...(view !== undefined && view.kind === kind && { view }),
  };
}

export function describedResult(
  tools: AgentStreamToolFrames | undefined,
  stored: object,
  read: () => AgentStreamToolOutcome
): AgentStreamToolResultFields {
  if (tools?.describer === undefined) return {};
  const source: unknown = Reflect.get(stored, STORED_SOURCE);
  const key = typeof source === "object" && source !== null ? source : stored;
  const known = tools.results.get(key);
  if (known !== undefined) return known;
  const outcome = read();
  let fields: AgentStreamToolResultFields;
  try {
    fields = tools.describer.result(outcome);
  } catch {
    fields = {};
  }
  const endedAt =
    readAgentStreamToolTime(fields.endedAt) ?? readAgentStreamToolTime(outcome.timestamp);
  const view = readAgentStreamToolResultView(fields.view);
  const described = {
    status: readAgentStreamToolEnd(fields.status) ?? (outcome.isError ? "failed" : "completed"),
    ...(endedAt !== undefined && { endedAt }),
    ...(view !== undefined && { view }),
  };
  tools.results.set(key, described);
  return described;
}

export function agentStreamPlan(entries: readonly AgentStreamPlanEntry[]): AgentStreamPlan {
  const capped = capAgentStreamList(entries, AGENT_STREAM_WORK_LIMITS.planEntries);
  const text = (value: string) => capAgentStreamText(value, AGENT_STREAM_WORK_LIMITS.textChars);
  return {
    entries: capped.items.map(({ blocker, content, phase, status }) => ({
      content: text(content),
      status,
      ...(phase !== undefined && { phase: text(phase) }),
      ...(blocker !== undefined && { blocker: text(blocker) }),
    })),
    ...(capped.omitted !== undefined && { omitted: capped.omitted }),
  };
}

export function agentStreamPlanUpdate(
  before: readonly AgentStreamPlanEntry[],
  after: readonly AgentStreamPlanEntry[]
): Extract<AgentStreamToolResultView, { kind: "plan" }> {
  const earlier = new Map(before.map((entry) => [entry.content, entry.status]));
  const changes: AgentStreamPlanChange[] = [];
  for (const { content, status } of after) {
    const from = earlier.get(content);
    earlier.delete(content);
    if (from !== status) {
      changes.push({ content, ...(from !== undefined && { from }), to: status });
    }
  }
  for (const [content, from] of earlier) changes.push({ content, from });
  const capped = capAgentStreamList(changes, AGENT_STREAM_WORK_LIMITS.planEntries);
  const text = (value: string) => capAgentStreamText(value, AGENT_STREAM_WORK_LIMITS.textChars);
  return {
    kind: "plan",
    plan: agentStreamPlan(after),
    ...(capped.items.length > 0 && {
      changes: capped.items.map((change) => ({ ...change, content: text(change.content) })),
    }),
    ...(capped.omitted !== undefined && { changesOmitted: capped.omitted }),
  };
}
