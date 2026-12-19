// Oh My Pi's background jobs as a session's journal records them, read by one walker for the
// session's own entries and for each subagent's session file.
import type { AgentStreamToolStatus } from "@legion/contracts";
import { fields, text } from "./omp-tool-kinds";

/** The journal entry Oh My Pi appends when its process ends (`session_exit`). */
const SESSION_EXIT = "session_exit";

/** The message Oh My Pi delivers a background job's end in (`ASYNC_RESULT_MESSAGE_TYPE`). */
const ASYNC_RESULT = "async-result";

/** A background job's state: Oh My Pi's job statuses, and `incomplete` for a job whose session
 *  ended with no record of its end. */
export type JobState = "running" | "completed" | "failed" | "incomplete";

const JOB_ENDS: Readonly<Record<string, JobState>> = {
  cancelled: "failed",
  completed: "completed",
  failed: "failed",
  running: "running",
};

export function jobStateIn(status: unknown): JobState | undefined {
  return typeof status === "string" && Object.hasOwn(JOB_ENDS, status)
    ? JOB_ENDS[status]
    : undefined;
}

/** The background job a call's result or update names (`details.async`), and its state. */
export interface NamedJob {
  readonly job: string;
  readonly state: JobState;
}

/** The background job a call's result or live update names (`details.async`). Oh My Pi's own
 *  terminal and ACP mapper keep such a call in progress while that job's state is `running`, and
 *  settle it on the job's end (`interactive-mode.ts`, `acp-event-mapper.ts` at the pinned
 *  release). */
export function namedJob(details: unknown): NamedJob | undefined {
  const async = fields(fields(details)?.async);
  const job = text(async?.jobId);
  const state = jobStateIn(async?.state);
  return job === undefined || state === undefined ? undefined : { job, state };
}

/** What one journal entry records of background jobs (`jobRecord`): the end of the session's
 *  process, the jobs an `async-result` message reports, or a call's result. */
export type JobRecord =
  | { readonly kind: "exit" }
  | { readonly kind: "jobs"; readonly jobs: unknown }
  | {
      readonly kind: "result";
      readonly toolCallId: string;
      readonly message: Record<string, unknown>;
      readonly named: NamedJob | undefined;
    };

/** Reads what one journal entry records of the jobs: the end of the session's process, the jobs
 *  an `async-result` message reports (Oh My Pi's job snapshots), and a call's result with the job
 *  it names (`namedJob`). */
export function jobRecord(raw: unknown): JobRecord | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom" && entry.customType === SESSION_EXIT) return { kind: "exit" };
  if (entry?.type === "custom_message" && entry.customType === ASYNC_RESULT) {
    return { jobs: fields(entry.details)?.jobs, kind: "jobs" };
  }
  const message = entry?.type === "message" ? fields(entry.message) : undefined;
  const toolCallId = text(message?.toolCallId);
  if (message?.role !== "toolResult" || toolCallId === undefined) return undefined;
  return { kind: "result", message, named: namedJob(message.details), toolCallId };
}

/** Each background job's state as a session's records say it; a job's end, once a record gives
 *  it, is final. */
class JobLedger {
  readonly #states = new Map<string, JobState>();

  /** Reads one journal entry (`jobRecord`) and notes what it says of the jobs: the end of the
   *  session's process ends each job still running with it, a `wait` result and an `async-result`
   *  message report jobs (Oh My Pi's job snapshots), and a call's result names its job. */
  entry(raw: unknown): JobRecord | undefined {
    const record = jobRecord(raw);
    if (record?.kind === "exit") {
      for (const [job, state] of this.#states) {
        if (state === "running") this.#states.set(job, "incomplete");
      }
    } else if (record?.kind === "jobs") {
      this.#snapshots(record.jobs);
    } else if (record?.kind === "result") {
      if (record.message.toolName === "wait") {
        this.#snapshots(fields(record.message.details)?.jobs);
      }
      if (record.named !== undefined) this.#note(record.named.job, record.named.state);
    }
    return record;
  }

  state(job: string): JobState | undefined {
    return this.#states.get(job);
  }

  #note(job: string, state: JobState): void {
    const held = this.#states.get(job);
    if (held === undefined || held === "running") this.#states.set(job, state);
  }

  #snapshots(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
    for (const item of jobs) {
      const job = fields(item);
      const id = text(job?.jobId) ?? text(job?.id);
      const state = jobStateIn(job?.status);
      if (id !== undefined && state !== undefined) this.#note(id, state);
    }
  }
}

/** One finished call of a session's branch, with its status as that session's records give it. */
export interface BranchCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly intent: string | undefined;
  readonly status: AgentStreamToolStatus;
}

/** The finished calls of a session's branch, oldest first, as its entries are added root first: a
 *  call whose result names a background job is in progress until the branch records the job's
 *  end. */
export class BranchCalls {
  readonly #jobs = new JobLedger();
  readonly #named = new Map<string, { readonly toolName: string; readonly intent?: string }>();
  readonly #finished: {
    readonly toolCallId: string;
    readonly toolName?: string;
    readonly failed: boolean;
    readonly job?: string;
  }[] = [];

  add(raw: unknown): void {
    const record = this.#jobs.entry(raw);
    if (record?.kind === "result") {
      const toolName = text(record.message.toolName);
      this.#finished.push({
        failed: record.message.isError === true,
        toolCallId: record.toolCallId,
        ...(toolName && { toolName }),
        ...(record.named && { job: record.named.job }),
      });
      return;
    }
    if (record !== undefined) return;
    const entry = fields(raw);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message?.role !== "assistant" || !Array.isArray(message.content)) return;
    for (const item of message.content) {
      const part = fields(item);
      const id = text(part?.id);
      const name = text(part?.name);
      if (part?.type !== "toolCall" || id === undefined || name === undefined) continue;
      const intent = text(part.intent);
      this.#named.set(id, { toolName: name, ...(intent && { intent }) });
    }
  }

  /** The newest `count` finished calls, else all of them. */
  calls(count?: number): BranchCall[] {
    const finished = count === undefined ? this.#finished : this.#finished.slice(-count);
    return finished.map(({ failed, job, toolCallId, toolName }) => {
      const call = this.#named.get(toolCallId);
      const state = job === undefined ? "completed" : (this.#jobs.state(job) ?? "completed");
      return {
        intent: call?.intent,
        status: failed ? "failed" : state === "running" ? "in_progress" : state,
        toolCallId,
        toolName: toolName ?? call?.toolName ?? "tool",
      };
    });
  }
}

/** Each finished call of `branch`, oldest first (`BranchCalls`). */
export function branchCalls(branch: readonly unknown[]): BranchCall[] {
  const walk = new BranchCalls();
  for (const raw of branch) walk.add(raw);
  return walk.calls();
}
