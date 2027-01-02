import type { AgentStreamToolEnd } from "@legion/contracts/agent-stream-tools";
import type { AgentStreamHostJob, AgentStreamWorkEnd } from "@legion/pi-shared/agent-stream-tools";
import type { AsyncJob } from "@legion/pi-shared/pi-types";
import { readOnce } from "@legion/pi-shared/read-once";

function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)
    : undefined;
}

const ENDS = new Map<unknown, AgentStreamToolEnd>([
  ["completed", "completed"],
  ["failed", "failed"],
  ["aborted", "incomplete"],
  ["cancelled", "incomplete"],
]);

export interface RecordedEnd {
  readonly id: string;
  readonly state: AgentStreamToolEnd;
}

export type TimedEnd = RecordedEnd & { readonly endedAt?: number; readonly took?: number };

const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function time(value: unknown): { endedAt: number } | undefined {
  return typeof value === "number" && Number.isFinite(value) ? { endedAt: value } : undefined;
}

export function recordedEnd(job: unknown): RecordedEnd | undefined {
  const end = fields(job);
  const id = text(end?.agentId) ?? text(end?.agentUrlId) ?? text(end?.jobId) ?? text(end?.id);
  const state = ENDS.get(end?.status);
  return id === undefined || state === undefined ? undefined : { id, state };
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

export function timedEnds(jobs: readonly unknown[]): TimedEnd[] {
  return jobs.flatMap((raw) => {
    const end = recordedEnd(raw);
    const took = finite(fields(raw)?.durationMs);
    return end === undefined
      ? []
      : [{ ...end, ...time(fields(raw)?.settledAtMs), ...(took !== undefined && { took }) }];
  });
}

function recordOf(raw: unknown): Record<string, unknown> | undefined {
  const entry = fields(raw);
  return entry?.type === "message" ? fields(entry.message) : entry;
}

function reportedJobs(tool: unknown, details: unknown): unknown[] {
  const held = fields(details);
  const proc = fields(held?.proc);
  const killed = proc?.op === "cancel" ? proc : undefined;
  const report = tool === "write" ? killed : held;
  const jobs = list(report?.jobs);
  const ids = new Set(jobs.map((job) => fields(job)?.id));
  return [...jobs, ...list(report?.cancelled).filter((agent) => !ids.has(fields(agent)?.id))];
}

export const recordedJobs = readOnce((stored): unknown[] => {
  const record = recordOf(stored);
  return reportedJobs(record?.toolName, record?.details);
});

export function childEnds(stored: object): TimedEnd[] {
  const jobs = recordedJobs(stored) ?? [];
  return timedEnds(jobs.filter((job) => (fields(job)?.type ?? "task") === "task"));
}

export function hostEnds(jobs: readonly AsyncJob[]): TimedEnd[] {
  return timedEnds(
    jobs.flatMap(({ endTime, startTime, type, ...job }) =>
      type === "task"
        ? [{ ...job, settledAtMs: endTime, durationMs: endTime && endTime - startTime }]
        : []
    )
  );
}

function workEnds(ends: readonly TimedEnd[], at: number): AgentStreamWorkEnd[] {
  return ends.map(({ state, ...end }) => ({ ...end, at, status: state }));
}

export function jobEndsAt(holder: object, at: number): AgentStreamWorkEnd[] {
  return workEnds(timedEnds(recordedJobs(holder) ?? []), at);
}

export function resultEnds(tool: string, details: unknown, at: unknown): AgentStreamWorkEnd[] {
  if (typeof at !== "number" || (tool !== "wait" && tool !== "write")) return [];
  return workEnds(timedEnds(reportedJobs(tool, details)), at);
}

export function hostJob(job: AsyncJob): AgentStreamHostJob {
  const running = job.status === "running";
  return {
    id: text(job.agentId) ?? job.id,
    startedAt: job.startTime,
    status: running ? "in_progress" : (recordedEnd(job)?.state ?? "incomplete"),
    ...(!running && time(job.endTime)),
  };
}

export function runningWork(details: unknown): string[] | undefined {
  const held = fields(details);
  const job = fields(held?.async);
  if (job?.state !== "running") return undefined;
  const agents = list(held?.progress).flatMap((raw) => {
    const item = fields(raw);
    const id = text(item?.id);
    return id !== undefined && (item?.status === "pending" || item?.status === "running")
      ? [id]
      : [];
  });
  const id = text(job.jobId);
  if (job.type === "task" && agents.length > 0) return agents;
  return id === undefined ? undefined : [id];
}
