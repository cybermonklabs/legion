import {
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts";
import {
  type AgentStreamBackgroundJob,
  readAgentStreamBackgroundJob,
} from "@legion/contracts/agent-stream";
import type {
  AgentWork,
  AgentWorkEnd,
  AgentWorkOwned,
  AgentWorkResult,
} from "@legion/pi-shared/agent-work";
import type { OmpLiveCut } from "./omp-live-ended";
import { fields, text } from "./omp-tool-kinds";
import {
  ASYNC_RESULT,
  type CallResult,
  callResult,
  entryTime,
  isTime,
  replyEnd,
  SESSION_EXIT,
  TOOL_EXECUTION_START,
  terminalYield,
  turnInput,
} from "./omp-turn-rules";

type JobState = "running" | "completed" | "failed" | "incomplete";

const JOB_ENDS: Readonly<Record<string, JobState>> = {
  cancelled: "incomplete",
  completed: "completed",
  failed: "failed",
  running: "running",
};

function jobStateIn(status: unknown): JobState | undefined {
  return typeof status === "string" && Object.hasOwn(JOB_ENDS, status)
    ? JOB_ENDS[status]
    : undefined;
}

const PROGRESS_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

export function progressState(status: unknown): AgentStreamSubagentState | undefined {
  return typeof status === "string" && Object.hasOwn(PROGRESS_STATES, status)
    ? PROGRESS_STATES[status]
    : undefined;
}

export function snapshotChild(job: Record<string, unknown>): string | undefined {
  if (job.type !== undefined && job.type !== "task") return undefined;
  return text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id);
}

const jobReports = new WeakMap<object, readonly unknown[] | null>();

function reportedJobs(record: object, source = record): readonly unknown[] | undefined {
  const kept = jobReports.get(source);
  if (kept !== undefined) return kept ?? undefined;
  const jobs = fields(fields(record)?.details)?.jobs;
  const report = Array.isArray(jobs) ? jobs : undefined;
  jobReports.set(source, report ?? null);
  return report;
}

export function asyncResultChildren(record: Record<string, unknown>, source = record): string[] {
  if (record.customType !== ASYNC_RESULT) return [];
  const jobs = reportedJobs(record, source);
  if (jobs === undefined) return [];
  return jobs.flatMap((item) => {
    const job = fields(item);
    const id = job === undefined ? undefined : snapshotChild(job);
    return id === undefined ? [] : [id];
  });
}

export function asyncResultBackgroundJobs(
  record: Record<string, unknown>,
  source: object
): AgentStreamBackgroundJob[] {
  return (reportedJobs(record, source) ?? []).flatMap((item) => {
    const job = fields(item);
    if (job === undefined) return [];
    return (
      readAgentStreamBackgroundJob({
        durationMs: job.durationMs,
        jobId: job.jobId,
        status: job.status,
        toolName: job.type,
      }) ?? []
    );
  });
}

function namedJob(
  details: unknown
): { readonly job: string; readonly state: JobState } | undefined {
  const async = fields(fields(details)?.async);
  const job = text(async?.jobId);
  const state = jobStateIn(async?.state);
  return job === undefined || state === undefined ? undefined : { job, state };
}

export interface OmpJob {
  readonly id: string;
  readonly agentId?: string;
  readonly status: string;
  readonly startTime?: number;
  readonly endTime?: number;
}

export interface CallWork {
  readonly kind: "call";
  readonly toolCallId: string;
  readonly toolName: string;
  readonly details: unknown;
  readonly at: number | undefined;
  readonly startedAt: number | undefined;
}

export type WorkRecord =
  | { readonly kind: "exit"; readonly at: number | undefined }
  | { readonly kind: "jobs"; readonly jobs: unknown; readonly at: number | undefined }
  | {
      readonly kind: "listed";
      readonly jobs: readonly OmpJob[];
      readonly at: number;
      readonly owned: AgentWorkOwned;
      readonly cutOf?: (id: string, startTime: number | undefined) => OmpLiveCut | undefined;
    }
  | { readonly kind: "opened"; readonly at: number }
  | { readonly kind: "prompted"; readonly at: number }
  | { readonly kind: "seen"; readonly at: number }
  | CallWork;

export type JobRecord =
  | Extract<WorkRecord, { readonly kind: "exit" | "jobs" }>
  | (CallWork & { readonly failed: boolean });

function resultRecord(result: CallResult): Extract<JobRecord, { readonly kind: "call" }> {
  const { at, details, isError, toolCallId, toolName } = result;
  return { at, details, failed: isError, kind: "call", startedAt: undefined, toolCallId, toolName };
}

export function jobRecord(raw: unknown): JobRecord | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom" && entry.customType === SESSION_EXIT) {
    const recordedAt = Date.parse(String(fields(entry.data)?.recordedAt));
    return { at: Number.isFinite(recordedAt) ? recordedAt : entryTime(raw), kind: "exit" };
  }
  if (entry?.type === "custom_message" && entry.customType === ASYNC_RESULT) {
    return { at: entryTime(raw), jobs: reportedJobs(entry), kind: "jobs" };
  }
  const result = entry?.type === "message" ? callResult(entry.message) : undefined;
  return result === undefined ? undefined : resultRecord(result);
}

export function recordSnapshots(record: WorkRecord | JobRecord): Record<string, unknown>[] {
  const jobs =
    record.kind === "jobs"
      ? record.jobs
      : record.kind === "call" && record.toolName === "wait"
        ? fields(record.details)?.jobs
        : undefined;
  return (Array.isArray(jobs) ? jobs : []).flatMap((item) => {
    const job = fields(item);
    return job === undefined ? [] : [job];
  });
}

export interface ChildTimes {
  readonly since: number | undefined;
}

export type LiveRunState = "framed" | "held";

export interface OmpLiveRun {
  readonly index: number;
  readonly start?: number;
  readonly end?: number;
  readonly state?: AgentWorkEnd;
  readonly stopped?: boolean;
  readonly framed?: boolean;
  readonly parked?: boolean;
  readonly first: boolean;
  readonly source: "hook" | "frame";
  readonly current: boolean;
}

export function liveRunState(
  runs: readonly OmpLiveRun[] | undefined,
  reported: boolean
): LiveRunState | undefined {
  if (runs === undefined) return undefined;
  const last = runs.at(-1);
  if (last === undefined || last.end !== undefined) return "held";
  if (!last.current) return undefined;
  return last.source === "frame" && !reported ? "framed" : "held";
}

export function workEnded<T>(work: AgentWork<T>, id: string): boolean {
  const state = work.state(id)?.state;
  return state !== undefined && agentStreamSubagentEnded(state);
}

export interface ChildKeeper<T extends ChildTimes> {
  readonly make: (id: string, record: Record<string, unknown>, since: number | undefined) => T;
  readonly heard?: (
    id: string,
    child: T,
    record: { readonly progress?: Record<string, unknown> }
  ) => void;
  readonly live?: (id: string) => LiveRunState | undefined;
}

function recordGives<T extends ChildTimes>(
  keeper: ChildKeeper<T>,
  id: string,
  ending: boolean
): boolean {
  const live = keeper.live?.(id);
  return live === undefined || (live === "framed" && ending);
}

export function noteWork<T extends ChildTimes>(
  work: AgentWork<T>,
  record: WorkRecord,
  keeper: ChildKeeper<T>,
  scope?: readonly string[]
): boolean {
  if (record.kind === "exit") {
    const child = scope?.at(-1);
    if (child === undefined && record.at !== undefined) work.processExited(record.at);
    else work.processGone(record.at, child);
    return false;
  }
  if (record.kind === "jobs") {
    noteSnapshots(work, recordSnapshots(record), record.at, keeper);
    return false;
  }
  if (record.kind === "listed") {
    noteListed(work, record, keeper);
    return false;
  }
  if (record.kind === "prompted" || record.kind === "seen") {
    const child = scope?.at(-1);
    if (child === undefined || !recordGives(keeper, child, false)) return false;
    const known = work.state(child);
    if (
      record.kind === "prompted" &&
      known?.endedAt !== undefined &&
      agentStreamSubagentEnded(known.state) &&
      record.at > known.endedAt
    ) {
      work.restarted(child, record.at);
    } else {
      work.dated(child, record.at);
    }
    return false;
  }
  if (record.kind === "opened") {
    const child = scope?.at(-1);
    if (child === undefined) return false;
    work.opened(child, record.at);
    if (work.state(child)?.state === "pending") noteRunning(work, keeper, child, record.at, true);
    else work.dated(child, record.at);
    return false;
  }
  if (record.toolName === "task") {
    noteTask(work, record, keeper, scope);
    return true;
  }
  const named = namedJob(record.details);
  const started =
    named !== undefined &&
    work.jobStarted(named.job, record.toolCallId, { at: record.startedAt ?? record.at, scope });
  const ended =
    named !== undefined &&
    named.state !== "running" &&
    work.ended(named.job, { at: record.at, state: named.state });
  noteSnapshots(work, recordSnapshots(record), record.at, keeper);
  return started || ended;
}

export interface RunsNoted {
  readonly runs: number;
  readonly ended: boolean;
  readonly stopped: boolean;
  readonly reaped?: boolean;
  readonly start?: number;
}

export function noteRuns<T>(
  work: AgentWork<T>,
  id: string,
  runs: readonly OmpLiveRun[],
  noted: RunsNoted = { ended: false, runs: 0, stopped: false }
): RunsNoted {
  const last = runs.at(-1);
  const reaps = (run: OmpLiveRun) =>
    run.end !== undefined &&
    (run.stopped === true || (run.first && (run.parked !== true || run.framed === true)));
  for (const run of runs) {
    if (run.index < noted.runs - 1) continue;
    const fresh = run.index >= noted.runs;
    const moved = !fresh && run.start !== noted.start && !workEnded(work, id);
    if ((fresh || moved) && run.start !== undefined && (run.current || run.end !== undefined)) {
      if (fresh && run.source === "frame" && !workEnded(work, id)) {
        work.running(id, run.start);
        work.dated(id, run.start);
      } else {
        work.restarted(id, run.start, { began: fresh && run.first });
      }
    }
    if (run === last && !fresh && noted.ended && run.end === undefined && !noted.stopped) {
      work.running(id, undefined, { sameRun: true });
    }
    if (run.end !== undefined && (fresh || !noted.ended || (noted.stopped && !run.stopped))) {
      if (!run.stopped) work.ended(id, { at: run.end, state: run.state ?? "completed" });
      if (reaps(run)) work.processGone(run.end, id);
    } else if (run === last && run.end !== undefined && reaps(run) && noted.reaped !== true) {
      work.processGone(run.end, id);
    }
    if (run === last && !run.stopped && run.state !== undefined && run.state !== "completed") {
      work.endJudged(id, run.state, run.end);
    }
  }
  return {
    ended: last?.end !== undefined,
    reaped: last !== undefined && reaps(last),
    runs: last === undefined ? 0 : last.index + 1,
    ...(last?.start !== undefined && { start: last.start }),
    stopped: last?.stopped === true,
  };
}

function noteTask<T extends ChildTimes>(
  work: AgentWork<T>,
  record: CallWork,
  keeper: ChildKeeper<T>,
  scope?: readonly string[]
): void {
  const details = fields(record.details);
  if (details === undefined) return;
  const { at, toolCallId } = record;
  const since = record.startedAt ?? at;
  const child = (id: string, first: Record<string, unknown>, state?: AgentStreamSubagentState) =>
    work.child(id, toolCallId, () => keeper.make(id, first, since), {
      at: since,
      scope,
      startKnown: false,
      state: state === undefined || state === "pending" ? "pending" : "running",
    });
  for (const item of Array.isArray(details.progress) ? details.progress : []) {
    const progress = fields(item);
    const id = text(progress?.id);
    if (progress === undefined || id === undefined) continue;
    const state = progressState(progress.status);
    const kept = child(id, progress, state);
    if (state === undefined) continue;
    if (agentStreamSubagentEnded(state)) {
      noteEnd(work, keeper, id, state, { at, child: true });
    } else if (state === "running" && kept !== undefined) {
      noteRunning(work, keeper, id, kept.since, false);
    }
    const shown = work.state(id)?.state;
    if (kept === undefined || (shown !== state && keeper.live?.(id) === undefined)) continue;
    keeper.heard?.(id, kept, { progress });
  }
  for (const item of Array.isArray(details.results) ? details.results : []) {
    const result = fields(item);
    const id = text(result?.id);
    if (result === undefined || id === undefined) continue;
    const error = text(result.error);
    const failed = result.aborted === true || result.exitCode !== 0 || error !== undefined;
    const end = result.aborted === true ? "incomplete" : failed ? "failed" : "completed";
    const kept = child(id, result, end);
    const live = keeper.live?.(id) !== undefined;
    const ended = noteEnd(work, keeper, id, end, { at, child: true });
    if ((ended || live) && kept !== undefined) keeper.heard?.(id, kept, {});
  }
}

function noteSnapshots<T extends ChildTimes>(
  work: AgentWork<T>,
  jobs: readonly Record<string, unknown>[],
  at: number | undefined,
  keeper: ChildKeeper<T>
): void {
  for (const job of jobs) {
    const state = jobStateIn(job.status);
    if (state === undefined) continue;
    if (job.type !== undefined && job.type !== "task") {
      const id = text(job.jobId) ?? text(job.id);
      const settledAt = isTime(job.settledAtMs) ? job.settledAtMs : at;
      if (id !== undefined && state !== "running") work.ended(id, { at: settledAt, state });
      continue;
    }
    const id = snapshotChild(job) ?? "";
    const child = work.facts(id);
    if (state === "running") {
      const ran = work.state(id)?.state;
      const since = ran !== undefined && agentStreamSubagentEnded(ran) ? at : child?.since;
      if (child === undefined || !noteRunning(work, keeper, id, since, false)) continue;
      keeper.heard?.(id, child, {});
      continue;
    }
    const live = keeper.live?.(id) !== undefined;
    const ended = noteEnd(work, keeper, id, state, {
      at,
      child: true,
      settledAt: isTime(job.settledAtMs) ? job.settledAtMs : undefined,
    });
    if ((!ended && !live) || child === undefined) continue;
    keeper.heard?.(id, child, {});
  }
}

function noteListed<T extends ChildTimes>(
  work: AgentWork<T>,
  record: Extract<WorkRecord, { readonly kind: "listed" }>,
  keeper: ChildKeeper<T>
): void {
  const { at, cutOf, owned } = record;
  const jobs = record.jobs.filter((job) => {
    const cut = cutOf?.(job.id, job.startTime);
    const holder = work.state(job.agentId ?? job.id)?.startedAt;
    return cut === undefined || (cut.here && (holder === undefined || holder <= cut.at));
  });
  for (const id of work.open()) {
    const job = jobs.find((each) => each.agentId === id || each.id === id);
    if (job === undefined) continue;
    const state = jobStateIn(job.status);
    const child = work.facts(id);
    const cut = job.status === "cancelled" ? cutOf?.(job.id, job.startTime) : undefined;
    const settledAt = cut?.at ?? (isTime(job.endTime) ? job.endTime : at);
    if (state === "running") {
      if (child !== undefined) noteRunning(work, keeper, id, child.since, false);
    } else if (job.status === "cancelled" && job.agentId !== undefined) {
      if (recordGives(keeper, id, true)) {
        if (cut?.later === true || work.ranAgain(id)) work.laterRunCancelled(id, settledAt);
        else work.processGone(settledAt, id);
      }
    } else if (state !== undefined) {
      noteEnd(work, keeper, id, state, { child: job.agentId !== undefined, settledAt });
    }
    if (child !== undefined && work.state(id)?.state === state) keeper.heard?.(id, child, {});
  }
  work.takeUp(
    jobs.flatMap((job) => (job.agentId === undefined ? [job.id] : [job.agentId, job.id])),
    at,
    owned
  );
}

function noteRunning<T extends ChildTimes>(
  work: AgentWork<T>,
  keeper: ChildKeeper<T>,
  id: string,
  at: number | undefined,
  started: boolean
): boolean {
  if (!recordGives(keeper, id, false)) return false;
  work.running(id, at, { startKnown: started });
  return work.state(id)?.state === "running";
}

function noteEnd<T extends ChildTimes>(
  work: AgentWork<T>,
  keeper: ChildKeeper<T>,
  id: string,
  end: AgentWorkEnd,
  record: { readonly at?: number; readonly settledAt?: number; readonly child: boolean }
): boolean {
  const known = work.state(id);
  if (known === undefined) return false;
  const endedAt = record.settledAt ?? record.at;
  if (!recordGives(keeper, id, true)) {
    if (end === "failed") work.endJudged(id, end, endedAt);
    return work.state(id)?.state === end;
  }
  const since = known.startedAt ?? work.facts(id)?.since;
  if (known.state === "pending" && since !== undefined) {
    work.running(id, since, { startKnown: false });
  }
  const ended = work.ended(id, { at: endedAt, state: end });
  if (work.state(id)?.state !== end) return false;
  if (ended && record.child && !work.ranAgain(id)) work.processGone(endedAt, id);
  return true;
}

export interface BranchCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly intent: string | undefined;
  readonly result: AgentWorkResult | undefined;
  readonly status: AgentStreamToolStatus | undefined;
}

interface CallRecord {
  readonly toolCallId: string;
  toolName?: string;
  intent?: string;
  started?: boolean;
  requested?: { readonly names: readonly string[]; readonly at: number | undefined };
  returned?: {
    readonly failed: boolean;
    readonly at: number | undefined;
    readonly toolName?: string;
    readonly heard: boolean;
  };
}

export function requestedChildren(args: unknown): string[] {
  const call = fields(args);
  const items: unknown[] = Array.isArray(call?.tasks) ? call.tasks : [call];
  return items.flatMap((item) => {
    const name = typeof item === "string" ? item : text(fields(item)?.name);
    const id = name
      ?.trim()
      .replace(/[^A-Za-z0-9_-]+/g, "")
      .slice(0, 48);
    return id === undefined || id === "" ? [] : [id];
  });
}

export interface OpenTaskCall {
  readonly toolCallId: string;
  readonly names: readonly string[];
  readonly at: number | undefined;
}

export function openTaskCalls(entries: readonly unknown[]): OpenTaskCall[] {
  const open = new Map<string, OpenTaskCall>();
  for (const raw of entries) {
    const entry = fields(raw);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const result = callResult(message);
    if (result !== undefined) {
      open.delete(result.toolCallId);
      continue;
    }
    if (message?.role !== "assistant" || !Array.isArray(message.content)) continue;
    for (const item of message.content) {
      const part = fields(item);
      const toolCallId = text(part?.id);
      if (part?.type !== "toolCall" || part.name !== "task" || toolCallId === undefined) continue;
      const names = requestedChildren(part.arguments);
      if (names.length > 0) open.set(toolCallId, { at: entryTime(raw), names, toolCallId });
    }
  }
  return [...open.values()];
}

export class BranchCalls<T extends ChildTimes> {
  readonly #work: AgentWork<T>;
  readonly #keeper: ChildKeeper<T>;
  readonly #scope: readonly string[] | undefined;
  readonly #calls: CallRecord[] = [];
  readonly #byId = new Map<string, CallRecord>();
  readonly #undelivered = new Set<string>();
  #replyAt: number | undefined;

  constructor(work: AgentWork<T>, keeper: ChildKeeper<T>, scope?: readonly string[]) {
    this.#work = work;
    this.#keeper = keeper;
    this.#scope = scope;
  }

  add(raw: unknown): void {
    const entry = fields(raw);
    const at = entryTime(raw);
    if (at !== undefined && this.#scope !== undefined) this.#work.recorded(at, this.#scope.at(-1));
    const record = jobRecord(raw);
    if (record?.kind !== "exit") {
      this.#dated(at, turnInput(raw));
      this.#replied(entry, at);
    }
    if (record !== undefined) {
      this.#note(record, false);
      return;
    }
    if (entry?.type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      const toolCallId = text(fields(entry.data)?.toolCallId);
      if (toolCallId !== undefined) this.#call(toolCallId).started = true;
      return;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message?.role !== "assistant" || !Array.isArray(message.content)) return;
    for (const item of message.content) {
      const part = fields(item);
      const id = text(part?.id);
      const name = text(part?.name);
      if (part?.type !== "toolCall" || id === undefined || name === undefined) continue;
      const call = this.#call(id);
      call.toolName = name;
      call.intent = text(part.intent);
      if (name === "task") call.requested = { at, names: requestedChildren(part.arguments) };
    }
  }

  openTasks(): OpenTaskCall[] {
    return this.#calls.flatMap(({ requested, returned, toolCallId }) =>
      requested === undefined || returned !== undefined || requested.names.length === 0
        ? []
        : [{ at: requested.at, names: requested.names, toolCallId }]
    );
  }

  #replied(entry: Record<string, unknown> | undefined, at: number | undefined): void {
    const child = this.#scope?.at(-1);
    if (child === undefined) return;
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const stamped = isTime(message?.completedAt) ? message.completedAt : at;
    if (message?.role === "assistant") this.#replyAt = stamped;
    const yielded = terminalYield(message);
    const state = yielded ? "completed" : replyEnd(message);
    const ended = yielded ? this.#replyAt : stamped;
    if (state !== undefined && state !== "incomplete" && ended !== undefined) {
      const waits = [...this.#undelivered].some(
        (id) => (this.#work.state(id)?.endedAt ?? Number.POSITIVE_INFINITY) >= ended
      );
      if (waits) this.#work.paused(child, ended);
    }
    this.#work.replied(
      child,
      state === undefined || ended === undefined ? undefined : { at: ended, state }
    );
  }

  #track(record: JobRecord): void {
    if (this.#scope === undefined || record.kind === "exit") return;
    for (const job of recordSnapshots(record)) {
      if (jobStateIn(job.status) === "running") continue;
      for (const id of [job.jobId, job.agentId, job.id]) {
        if (typeof id === "string") this.#undelivered.delete(id);
      }
    }
    if (record.kind !== "call") return;
    const named = namedJob(record.details);
    if (named === undefined) return;
    const ids = [named.job];
    if (record.toolName === "task") {
      const progress = fields(record.details)?.progress;
      for (const item of Array.isArray(progress) ? progress : []) {
        const id = text(fields(item)?.id);
        if (id !== undefined) ids.push(id);
      }
    }
    for (const id of ids) {
      if (named.state === "running") this.#undelivered.add(id);
      else this.#undelivered.delete(id);
    }
  }

  heard(result: CallResult): void {
    const call = this.#byId.get(result.toolCallId);
    if (call === undefined || call.returned !== undefined) return;
    this.#dated(result.at, false);
    this.#note(resultRecord(result), true);
  }

  holds(toolCallId: string): boolean {
    return this.#byId.get(toolCallId)?.returned?.heard === false;
  }

  #note(record: JobRecord, heard: boolean): void {
    noteWork(this.#work, record, this.#keeper, this.#scope);
    this.#track(record);
    if (record.kind !== "call") return;
    this.#call(record.toolCallId).returned = {
      at: record.at,
      failed: record.failed,
      heard,
      ...(record.toolName && { toolName: record.toolName }),
    };
  }

  #dated(at: number | undefined, runs: boolean): void {
    if (at === undefined || this.#scope === undefined) return;
    noteWork(this.#work, { at, kind: runs ? "prompted" : "seen" }, this.#keeper, this.#scope);
  }

  calls(): BranchCall[] {
    return this.#calls.map(({ intent, returned, started, toolCallId, toolName }) => {
      const result =
        returned === undefined
          ? undefined
          : this.#work.result(toolCallId, {
              status: returned.failed ? "failed" : "completed",
              ...(returned.at !== undefined && { endedAt: returned.at }),
            });
      return {
        intent,
        result,
        status: result?.status ?? (started === true ? "in_progress" : undefined),
        toolCallId,
        toolName: returned?.toolName ?? toolName ?? "tool",
      };
    });
  }

  #call(toolCallId: string): CallRecord {
    let call = this.#byId.get(toolCallId);
    if (call === undefined) {
      call = { toolCallId };
      this.#byId.set(toolCallId, call);
      this.#calls.push(call);
    }
    return call;
  }
}
