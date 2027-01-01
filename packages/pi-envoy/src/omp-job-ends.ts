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

export type TimedEnd = RecordedEnd & { readonly at?: number; readonly took?: number };

const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function time(value: unknown): { endedAt: number } | undefined {
  return typeof value === "number" && Number.isFinite(value) ? { endedAt: value } : undefined;
}

export function recordedEnd(job: unknown): RecordedEnd | undefined {
  const end = fields(job);
  const id = text(end?.agentId) ?? text(end?.jobId) ?? text(end?.id);
  const state = ENDS.get(end?.status);
  return id === undefined || state === undefined ? undefined : { id, state };
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

function timedEnds(jobs: readonly unknown[]): TimedEnd[] {
  return jobs.flatMap((raw) => {
    const end = recordedEnd(raw);
    const at = finite(fields(raw)?.settledAtMs);
    const took = finite(fields(raw)?.durationMs);
    return end === undefined
      ? []
      : [{ ...end, ...(at !== undefined && { at }), ...(took !== undefined && { took }) }];
  });
}

function recordOf(raw: unknown): Record<string, unknown> | undefined {
  const entry = fields(raw);
  return entry?.type === "message" ? fields(entry.message) : entry;
}

export const recordedJobs = readOnce((stored): unknown[] =>
  list(fields(recordOf(stored)?.details)?.jobs)
);

export function jobEnds(holder: object): TimedEnd[] {
  return timedEnds(recordedJobs(holder) ?? []);
}

function workEnds(ends: readonly TimedEnd[], at: number): AgentStreamWorkEnd[] {
  return ends.map(({ state, at: settled, ...end }) => ({
    ...end,
    at,
    status: state,
    ...(settled !== undefined && { endedAt: settled }),
  }));
}

export function jobEndsAt(holder: object, at: number): AgentStreamWorkEnd[] {
  return workEnds(jobEnds(holder), at);
}

export function resultEnds(tool: string, details: unknown, at: unknown): AgentStreamWorkEnd[] {
  const proc = fields(fields(details)?.proc);
  const held = tool === "wait" ? fields(details) : proc?.op === "cancel" ? proc : undefined;
  if (typeof at !== "number" || held === undefined) return [];
  return workEnds(timedEnds([...list(held.jobs), ...list(held.cancelled)]), at);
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
