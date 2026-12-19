// Oh My Pi's background jobs as a session's journal records them, read into the lifecycle events
// of `AgentWork` for the session's own entries and for each subagent's session file alike.
import type { AgentStreamToolStatus } from "@legion/contracts";
import { AgentWork } from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

/** The journal entry Oh My Pi appends when its process ends (`session_exit`). */
const SESSION_EXIT = "session_exit";

/** The message Oh My Pi delivers a background job's end in (`ASYNC_RESULT_MESSAGE_TYPE`). */
const ASYNC_RESULT = "async-result";

/** A background job's state, as Oh My Pi's job statuses give it. */
export type JobState = "running" | "completed" | "failed";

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

/** When the journal wrote the entry `raw`, by its own stamp. */
export function entryTime(raw: unknown): number | undefined {
  const at = Date.parse(String(fields(raw)?.timestamp));
  return Number.isFinite(at) ? at : undefined;
}

/** The events of the background job a call's result or live update names (`namedJob`): the call
 *  `toolCallId` started it, and it ended where the record says so. Whether they moved the job. */
export function noteNamedJob<T>(
  work: AgentWork<T>,
  toolCallId: string,
  named: NamedJob | undefined
): boolean {
  if (named === undefined) return false;
  const started = work.jobStarted(named.job, toolCallId);
  const ended = named.state !== "running" && work.ended(named.job, { state: named.state });
  return started || ended;
}

/** The status of the call `toolCallId` once it returned: the work it started gives it where it
 *  started any (`AgentWork.callStatus`), else its own error flag. The session's rows and a child's
 *  page and card all read a call's status by this rule. */
export function returnedStatus<T>(
  work: AgentWork<T>,
  toolCallId: string,
  failed: boolean
): AgentStreamToolStatus {
  return work.callStatus(toolCallId) ?? (failed ? "failed" : "completed");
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

/** One finished call of a session's branch, with its status as that session's records give it. */
export interface BranchCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly intent: string | undefined;
  readonly status: AgentStreamToolStatus;
}

/** The finished calls of a session's branch, oldest first, as its entries are added root first,
 *  each with the status the session's own rows give such a call (`returnedStatus`): a call whose
 *  result names a background job reads that job's state until the branch records its end. */
export class BranchCalls {
  /** The background jobs the branch's calls started. */
  readonly #work = new AgentWork<never>();
  readonly #named = new Map<string, { readonly toolName: string; readonly intent?: string }>();
  readonly #finished: {
    readonly toolCallId: string;
    readonly toolName?: string;
    readonly failed: boolean;
  }[] = [];

  add(raw: unknown): void {
    const record = jobRecord(raw);
    if (record?.kind === "exit") {
      this.#work.processGone(entryTime(raw));
      return;
    }
    if (record?.kind === "jobs") {
      this.#jobsEnded(record.jobs);
      return;
    }
    if (record?.kind === "result") {
      const { message, toolCallId } = record;
      const toolName = text(message.toolName);
      if (toolName === "wait") this.#jobsEnded(fields(message.details)?.jobs);
      noteNamedJob(this.#work, toolCallId, record.named);
      this.#finished.push({
        failed: message.isError === true,
        toolCallId,
        ...(toolName && { toolName }),
      });
      return;
    }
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
    return finished.map(({ failed, toolCallId, toolName }) => {
      const call = this.#named.get(toolCallId);
      return {
        intent: call?.intent,
        status: returnedStatus(this.#work, toolCallId, failed),
        toolCallId,
        toolName: toolName ?? call?.toolName ?? "tool",
      };
    });
  }

  /** The ends of the jobs a `wait` result or an `async-result` message reports (Oh My Pi's job
   *  snapshots). */
  #jobsEnded(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
    for (const item of jobs) {
      const job = fields(item);
      const id = text(job?.jobId) ?? text(job?.id);
      const state = jobStateIn(job?.status);
      if (id !== undefined && state !== undefined && state !== "running") {
        this.#work.ended(id, { state });
      }
    }
  }
}

/** Each finished call of `branch`, oldest first (`BranchCalls`). */
export function branchCalls(branch: readonly unknown[]): BranchCall[] {
  const walk = new BranchCalls();
  for (const raw of branch) walk.add(raw);
  return walk.calls();
}
