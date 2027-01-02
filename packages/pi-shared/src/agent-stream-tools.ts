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
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
>;

export interface AgentStreamToolWork {
  readonly work?: readonly string[];
  readonly ends?: readonly AgentStreamWorkEnd[];
}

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

export interface AgentStreamWorkCall {
  readonly work: readonly string[];
  readonly time?: number;
}

export interface AgentStreamWork {
  readonly ends: Map<string, readonly AgentStreamWorkEnd[]>;
  readonly calls: WeakMap<object, AgentStreamWorkCall | null>;
  listed?: { readonly at: number; readonly jobs: ReadonlyMap<string, number> };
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
  readonly work?: (result: AgentStreamToolOutcome) => AgentStreamToolWork;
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

interface WorkState {
  readonly status: AgentStreamToolResultStatus;
  readonly endedAt?: number;
}

export function workEndedAt(
  end: Pick<AgentStreamWorkEnd, "at" | "endedAt" | "took">,
  startedAt?: number
): number {
  const ran = startedAt === undefined || end.took === undefined ? undefined : startedAt + end.took;
  return Math.min(end.endedAt ?? ran ?? end.at, end.at);
}

function workEnd(work: AgentStreamWork, id: string, time?: number): WorkState {
  const listed = work.listed;
  const listedStart = listed?.jobs.get(id);
  const until =
    time !== undefined &&
    listed !== undefined &&
    time <= listed.at &&
    !(listedStart !== undefined && listedStart <= time)
      ? listed.at
      : undefined;
  const [end] = (work.ends.get(id) ?? []).filter(
    ({ at, startedAt }) =>
      time === undefined || (time <= at && (startedAt ?? time) <= time && at <= (until ?? at))
  );
  if (end === undefined) return { status: until === undefined ? "in_progress" : "incomplete" };
  return { endedAt: workEndedAt(end, time), status: end.status };
}

function workStatus(
  work: AgentStreamWork,
  ids: readonly string[],
  time?: number
): AgentStreamToolResultFields {
  const ends = ids.map((id) => workEnd(work, id, time));
  const has = (status: AgentStreamToolResultStatus) => ends.some((end) => end.status === status);
  if (has("in_progress")) return { status: "in_progress" };
  const endedAt = Math.max(...ends.map((end) => end.endedAt ?? Number.NEGATIVE_INFINITY));
  return {
    status: has("failed") ? "failed" : has("incomplete") ? "incomplete" : "completed",
    ...(Number.isFinite(endedAt) && { endedAt }),
  };
}

export function workState(work: AgentStreamWork, call: AgentStreamWorkCall): string {
  const { endedAt, status } = workStatus(work, call.work, call.time);
  return `${status}@${endedAt}`;
}

export function waitedWork(work: AgentStreamWork, call: AgentStreamWorkCall): readonly string[] {
  return call.work.filter((id) => workEnd(work, id, call.time).status === "in_progress");
}

export function noteWork(
  tools: AgentStreamToolFrames,
  stored: object,
  read: () => AgentStreamToolOutcome
): AgentStreamWorkCall | undefined {
  const { describer, work } = tools;
  if (describer?.work === undefined || work === undefined) return undefined;
  const key = storedKey(stored);
  const known = work.calls.get(key);
  if (known !== undefined) return known ?? undefined;
  const outcome = read();
  let facts: AgentStreamToolWork;
  try {
    facts = describer.work(outcome);
  } catch {
    facts = {};
  }
  for (const end of facts.ends ?? []) noteWorkEnd(work, end);
  const time = readAgentStreamToolTime(outcome.timestamp);
  const call =
    facts.work !== undefined && facts.work.length > 0
      ? { work: facts.work, ...(time !== undefined && { time }) }
      : null;
  work.calls.set(key, call);
  return call ?? undefined;
}

export function describedResult(
  tools: AgentStreamToolFrames | undefined,
  stored: object,
  read: () => AgentStreamToolOutcome
): AgentStreamToolResultFields {
  let outcome: AgentStreamToolOutcome | undefined;
  const once = () => {
    outcome ??= read();
    return outcome;
  };
  const call = tools === undefined ? undefined : noteWork(tools, stored, once);
  if (call !== undefined) tools?.results.delete(storedKey(stored));
  const described = resultOnce(tools, stored, once);
  return call === undefined || tools?.work === undefined
    ? described
    : { ...described, ...workStatus(tools.work, call.work, call.time) };
}

function resultOnce(
  tools: AgentStreamToolFrames | undefined,
  stored: object,
  read: () => AgentStreamToolOutcome
): AgentStreamToolResultFields {
  if (tools?.describer === undefined) return {};
  const key = storedKey(stored);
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
  const view = fitAgentStreamToolResultView(fields.view);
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
