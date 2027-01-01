import type { AgentStreamPart, AgentStreamToolResult } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  capAgentStreamText,
} from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamPlan,
  type AgentStreamPlanChange,
  type AgentStreamToolChild,
  type AgentStreamToolEnd,
  type AgentStreamToolResultStatus,
  type AgentStreamToolResultView,
  capAgentStreamList,
  fitAgentStreamToolCallView,
  fitAgentStreamToolResultView,
  readAgentStreamToolEnd,
  readAgentStreamToolKind,
  readAgentStreamToolStatus,
  readAgentStreamToolTime,
} from "@legion/contracts/agent-stream-tools";
import { STORED_SOURCE } from "./read-once";

export type AgentStreamToolCallFields = Partial<
  Pick<Extract<AgentStreamPart, { type: "tool-call" }>, "kind" | "status" | "startedAt" | "view">
>;

export type AgentStreamToolCallDescription = Partial<
  Pick<Extract<AgentStreamPart, { type: "tool-call" }>, "kind" | "status" | "view">
>;

export type AgentStreamToolResultFields = Partial<
  Pick<AgentStreamToolResult, "endedAt" | "view">
> & {
  readonly status?: AgentStreamToolEnd;
  readonly work?: readonly string[];
  readonly ends?: readonly AgentStreamWorkEnd[];
};

export type AgentStreamToolResultDescription = Partial<
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
>;

export interface AgentStreamWorkEnd {
  readonly id: string;
  readonly at: number;
  readonly status: AgentStreamToolEnd;
  readonly endedAt?: number;
  readonly took?: number;
  readonly startedAt?: number;
}

export interface AgentStreamHostJob {
  readonly id: string;
  readonly startedAt: number;
  readonly status: AgentStreamToolResultStatus;
  readonly endedAt?: number;
}

export interface AgentStreamWork {
  readonly ends: Map<string, readonly AgentStreamWorkEnd[]>;
  listed?: { readonly at: number; readonly jobs: ReadonlyMap<string, AgentStreamHostJob> };
}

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
  readonly call: (call: AgentStreamToolCall) => AgentStreamToolCallDescription;
  readonly started?: (toolCallId: string) => number | undefined;
  readonly result: (result: AgentStreamToolOutcome) => AgentStreamToolResultFields;
}

interface DescribedCall {
  readonly name: string;
  readonly arguments: unknown;
  readonly described: AgentStreamToolCallDescription;
}

export interface AgentStreamCallChildren {
  readonly listed: ReadonlyMap<string, AgentStreamToolChild>;
  readonly omitted: number;
}

export interface AgentStreamToolFrames {
  readonly describer: AgentStreamToolDescriber | undefined;
  readonly started: ReadonlyMap<string, number>;
  readonly ended: ReadonlySet<string>;
  readonly calls: WeakMap<object, DescribedCall>;
  readonly results: WeakMap<object, AgentStreamToolResultFields>;
  readonly children?: ReadonlyMap<string, AgentStreamCallChildren>;
  readonly work?: AgentStreamWork;
}

export const TOOL_STARTS_KEPT = 1_024;

export function resultChildren(
  tools: AgentStreamToolFrames | undefined,
  toolCallId: string
): Extract<AgentStreamToolResultView, { kind: "subagent" }> | undefined {
  const children = tools?.children?.get(toolCallId);
  if (children === undefined || children.listed.size === 0) return undefined;
  const capped = capAgentStreamList([...children.listed.values()], AGENT_STREAM_TOOL_LIMITS.tasks);
  const omitted = children.omitted + (capped.omitted ?? 0);
  const view = fitAgentStreamToolResultView({
    children: capped.items,
    kind: "subagent",
    ...(omitted > 0 && { omitted }),
  });
  return view?.kind === "subagent" ? view : undefined;
}

export function toolCallIds(content: unknown): string[] {
  if (!Array.isArray(content)) return [];
  return content.flatMap((part: unknown) =>
    typeof part === "object" &&
    part !== null &&
    "type" in part &&
    part.type === "toolCall" &&
    "id" in part &&
    typeof part.id === "string"
      ? [part.id]
      : []
  );
}

function storedKey(stored: object): object {
  const source: unknown = Reflect.get(stored, STORED_SOURCE);
  return typeof source === "object" && source !== null ? source : stored;
}

function describedOnce(
  tools: AgentStreamToolFrames,
  describer: AgentStreamToolDescriber,
  stored: object,
  call: AgentStreamToolCall
): AgentStreamToolCallDescription {
  const key = storedKey(stored);
  const known = tools.calls.get(key);
  if (known !== undefined && known.name === call.name && known.arguments === call.arguments) {
    return known.described;
  }
  let fields: AgentStreamToolCallDescription;
  try {
    fields = describer.call(call);
  } catch {
    fields = {};
  }
  const kind = readAgentStreamToolKind(fields.kind);
  const view = fitAgentStreamToolCallView(fields.view);
  const status = readAgentStreamToolStatus(fields.status);
  const described = {
    ...(kind !== undefined && { kind }),
    ...(status !== undefined && { status }),
    ...(view !== undefined && view.kind === kind && { view }),
  };
  tools.calls.set(key, { arguments: call.arguments, described, name: call.name });
  return described;
}

export function describedCall(
  tools: AgentStreamToolFrames | undefined,
  stored: object,
  call: AgentStreamToolCall,
  turnEnded = false
): AgentStreamToolCallFields {
  const describer = tools?.describer;
  if (tools === undefined || describer === undefined) return {};
  const described = describedOnce(tools, describer, stored, call);
  let given: number | undefined;
  try {
    given = describer.started?.(call.id);
  } catch {
    given = undefined;
  }
  const startedAt = readAgentStreamToolTime(given) ?? tools.started.get(call.id);
  const open =
    described.status ??
    (tools.started.has(call.id) && !tools.ended.has(call.id) ? "in_progress" : undefined);
  const status =
    turnEnded && (open === undefined || open === "pending" || open === "in_progress")
      ? "incomplete"
      : open;
  const { kind, view } = described;
  return {
    ...(kind !== undefined && { kind }),
    ...(status !== undefined && { status }),
    ...(startedAt !== undefined && { startedAt }),
    ...(view !== undefined && { view }),
  };
}

export function noteWorkEnd(work: AgentStreamWork, end: AgentStreamWorkEnd): void {
  const ends = work.ends.get(end.id) ?? [];
  if (ends.some(({ at }) => at === end.at)) return;
  work.ends.delete(end.id);
  work.ends.set(
    end.id,
    [...ends, end].sort((left, right) => left.at - right.at)
  );
  if (work.ends.size > TOOL_STARTS_KEPT) work.ends.delete(work.ends.keys().next().value ?? end.id);
}

export function workEndedAt(
  end: Pick<AgentStreamWorkEnd, "at" | "endedAt" | "took">,
  startedAt?: number
): number {
  const ran = startedAt === undefined || end.took === undefined ? undefined : startedAt + end.took;
  return Math.min(end.endedAt ?? ran ?? end.at, end.at);
}

interface WorkState {
  readonly status: AgentStreamToolResultStatus;
  readonly endedAt?: number;
}

function shown(end: AgentStreamWorkEnd | undefined, startedAt?: number): WorkState | undefined {
  return end === undefined
    ? undefined
    : { endedAt: workEndedAt(end, startedAt), status: end.status };
}

function workEnd(work: AgentStreamWork | undefined, id: string, time?: number): WorkState {
  const ends = (work?.ends.get(id) ?? []).filter(
    ({ startedAt }) => startedAt === undefined || time === undefined || startedAt <= time
  );
  if (time === undefined) return shown(ends[0]) ?? { status: "in_progress" };
  const listed = work?.listed;
  if (listed !== undefined && time <= listed.at) {
    const job = listed.jobs.get(id);
    if (job === undefined || job.startedAt > time) {
      const end = ends.find(({ at }) => at >= time && at <= listed.at);
      return shown(end, time) ?? { status: "incomplete" };
    }
    if (job.status !== "in_progress") return job;
  }
  return (
    shown(
      ends.find(({ at }) => at >= time),
      time
    ) ?? { status: "in_progress" }
  );
}

function workStatus(
  work: AgentStreamWork | undefined,
  ids: readonly string[],
  time?: number
): AgentStreamToolResultDescription {
  const ends = ids.map((id) => workEnd(work, id, time));
  const has = (status: AgentStreamToolResultStatus) => ends.some((end) => end.status === status);
  if (has("in_progress")) return { status: "in_progress" };
  const endedAt = Math.max(...ends.map((end) => end.endedAt ?? Number.NEGATIVE_INFINITY));
  return {
    status: has("failed") ? "failed" : has("incomplete") ? "incomplete" : "completed",
    ...(Number.isFinite(endedAt) && { endedAt }),
  };
}

export function waitingState(tools: AgentStreamToolFrames, stored: object): string | undefined {
  const known = tools.results.get(storedKey(stored));
  if (known?.work === undefined) return undefined;
  const { endedAt, status } = workStatus(tools.work, known.work, known.endedAt);
  return `${status}@${endedAt}`;
}

export function waitedWork(tools: AgentStreamToolFrames, stored: object): readonly string[] {
  const known = tools.results.get(storedKey(stored));
  return (known?.work ?? []).filter(
    (id) => workEnd(tools.work, id, known?.endedAt).status === "in_progress"
  );
}

export function describedResult(
  tools: AgentStreamToolFrames | undefined,
  stored: object,
  read: () => AgentStreamToolOutcome
): AgentStreamToolResultDescription {
  if (tools?.describer === undefined) return {};
  const key = storedKey(stored);
  let known = tools.results.get(key);
  if (known === undefined) {
    const outcome = read();
    let fields: AgentStreamToolResultFields;
    try {
      fields = tools.describer.result(outcome);
    } catch {
      fields = {};
    }
    const endedAt =
      readAgentStreamToolTime(fields.endedAt) ?? readAgentStreamToolTime(outcome.timestamp);
    const view = fitAgentStreamToolResultView(fields.view);
    known = {
      status: readAgentStreamToolEnd(fields.status) ?? (outcome.isError ? "failed" : "completed"),
      ...(endedAt !== undefined && { endedAt }),
      ...(view !== undefined && { view }),
      ...(fields.work !== undefined && fields.work.length > 0 && { work: fields.work }),
    };
    tools.results.set(key, known);
    const state = tools.work;
    if (state !== undefined) for (const end of fields.ends ?? []) noteWorkEnd(state, end);
  }
  const { work, ...described } = known;
  return work === undefined
    ? described
    : { ...described, ...workStatus(tools.work, work, described.endedAt) };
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
