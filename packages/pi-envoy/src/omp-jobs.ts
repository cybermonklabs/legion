// Oh My Pi's records of the work a session's calls start, mapped to the lifecycle events of
// `AgentWork` by one function (`noteWork`) for the session's own entries and for each subagent's
// session file alike.
import {
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts";
import type {
  AgentWork,
  AgentWorkEnd,
  AgentWorkOwned,
  AgentWorkResult,
} from "@legion/pi-shared/agent-work";
import { fields, text } from "./omp-tool-kinds";

/** The journal entry Oh My Pi appends when its process ends (`session_exit`). */
const SESSION_EXIT = "session_exit";

/** The journal entry Oh My Pi appends as each call starts (`TOOL_EXECUTION_START_CUSTOM_TYPE`). */
export const TOOL_EXECUTION_START = "tool_execution_start";

/** The message Oh My Pi delivers a background job's end in (`ASYNC_RESULT_MESSAGE_TYPE`). */
const ASYNC_RESULT = "async-result";

/** The message Oh My Pi hands a session an IRC message in (`session/irc-bridge.ts:299-301`). */
const IRC_INCOMING = "irc:incoming";

/** A background job's state, as Oh My Pi's job statuses give it. */
type JobState = "running" | "completed" | "failed";

const JOB_ENDS: Readonly<Record<string, JobState>> = {
  cancelled: "failed",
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
  aborted: "failed",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

export function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

export function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** When the journal wrote the entry `raw`, by its own stamp. */
export function entryTime(raw: unknown): number | undefined {
  const at = Date.parse(String(fields(raw)?.timestamp));
  return Number.isFinite(at) ? at : undefined;
}

/** The background job a call's result or live update names (`details.async`). Oh My Pi's own
 *  terminal and ACP mapper keep such a call in progress while that job's state is `running`, and
 *  settle it on the job's end (`interactive-mode.ts`, `acp-event-mapper.ts` at the pinned
 *  release). */
function namedJob(
  details: unknown
): { readonly job: string; readonly state: JobState } | undefined {
  const async = fields(fields(details)?.async);
  const job = text(async?.jobId);
  const state = jobStateIn(async?.state);
  return job === undefined || state === undefined ? undefined : { job, state };
}

/** A job as the host's own snapshot lists it (`getAsyncJobSnapshot`'s running and recent jobs). */
export interface OmpJob {
  readonly id: string;
  readonly agentId?: string;
  readonly status: string;
  readonly endTime?: number;
}

/** A call's result or live update, written at `at`, as `noteWork` reads it. */
export interface CallWork {
  readonly kind: "call";
  readonly toolCallId: string;
  readonly toolName: string;
  readonly details: unknown;
  readonly at: number | undefined;
  /** When the call started, where the session's records say so. */
  readonly startedAt: number | undefined;
}

/** A record of the work a session's calls start, as `noteWork` reads it: the end of the session's
 *  process, the jobs an `async-result` message reports (Oh My Pi's job snapshots), the jobs the
 *  host lists when it takes the session up, the first record of a child's own file, or a call's
 *  result or live update. */
export type WorkRecord =
  | { readonly kind: "exit"; readonly at: number | undefined }
  | { readonly kind: "jobs"; readonly jobs: unknown; readonly at: number | undefined }
  | {
      readonly kind: "listed";
      readonly jobs: readonly OmpJob[];
      /** When the host listed them. */
      readonly at: number;
      /** Which work is the serving process's own (`AgentWork.takeUp`). */
      readonly owned: AgentWorkOwned;
      /** When the newest record the session's branch holds was written: the end of the work the
       *  take-up finds of an ended process. */
      readonly lastAt?: number;
    }
  | { readonly kind: "opened"; readonly at: number }
  | { readonly kind: "prompted"; readonly at: number }
  | { readonly kind: "seen"; readonly at: number }
  | CallWork;

/** What one journal entry records of that work (`jobRecord`), a call's result with its own error
 *  flag. */
export type JobRecord =
  | Extract<WorkRecord, { readonly kind: "exit" | "jobs" }>
  | (CallWork & { readonly failed: boolean });

/** Reads what one journal entry records of the work its session's calls start: the end of the
 *  session's process, the jobs an `async-result` message reports, or a call's result. */
export function jobRecord(raw: unknown): JobRecord | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom" && entry.customType === SESSION_EXIT) {
    return { at: entryTime(raw), kind: "exit" };
  }
  if (entry?.type === "custom_message" && entry.customType === ASYNC_RESULT) {
    return { at: entryTime(raw), jobs: fields(entry.details)?.jobs, kind: "jobs" };
  }
  const message = entry?.type === "message" ? fields(entry.message) : undefined;
  const toolCallId = text(message?.toolCallId);
  if (message?.role !== "toolResult" || toolCallId === undefined) return undefined;
  return {
    at: isTime(message.timestamp) ? message.timestamp : undefined,
    details: message.details,
    failed: message.isError === true,
    kind: "call",
    startedAt: undefined,
    toolCallId,
    toolName: text(message.toolName) ?? "",
  };
}

/** What a reader keeps of each child its records name beyond the child's state (`AgentWork`):
 *  what dates the events of the records that follow. */
export interface ChildTimes {
  /** When its call started, else when the first record of it was written: a record that says it
   *  runs dates its run from here, so such a record is older news than any end. */
  readonly since: number | undefined;
}

/** How far this process's own events give a child's runs (`ChildKeeper.live`): `framed` while a
 *  run only a lifecycle frame reported runs, whose end a dropped frame can leave to its records;
 *  `held` while its own binding reports its runs, or once the last one ended. */
export type LiveRunState = "framed" | "held";

/** How the session keeps the children its records and its children's own files name. */
export interface ChildKeeper<T extends ChildTimes> {
  /** What it keeps of the new child `id`, made from the first record that names it. */
  readonly make: (id: string, record: Record<string, unknown>, since: number | undefined) => T;
  /** A record of the kept child `id` that is no older than the child's state: a `task` call's
   *  progress row (`progress`), or an end, with the outcome it gives (`outcome`). */
  readonly heard?: (
    id: string,
    child: T,
    record: { readonly progress?: Record<string, unknown>; readonly outcome?: string }
  ) => void;
  /** How far this process's own events give the runs of the child `id`, undefined where none
   *  does: then its records give its state. */
  readonly live?: (id: string) => LiveRunState | undefined;
}

/** Whether a record may give the child `id` a state, an end where `ending`: one whose runs this
 *  process's events give takes nothing from a record, but the end of a run only a lifecycle frame
 *  reported, whose end frame the release can drop (`thread/runtime-remote.ts:191-196`). */
function recordGives<T extends ChildTimes>(
  keeper: ChildKeeper<T>,
  id: string,
  ending: boolean
): boolean {
  const live = keeper.live?.(id);
  return live === undefined || (live === "framed" && ending);
}

/**
 * Gives `work` the lifecycle events `record` says of the work a session's calls start, keeping
 * each child as `keeper` does. The session's own records and a child's file are both mapped here,
 * a child's file under its `scope` (`AgentWork.child`): the ids of the children whose files hold
 * it, root first, its own child last. A child whose runs this process's own events give takes its
 * start and end from them alone (`noteRunning`, `noteEnd`).
 * - the end of a process ends all the work it ran (`processGone`): the session's, or with a
 *   `scope` that of the child whose own file records it;
 * - a record of the end of the run a child's `task` call began also ends all the work the
 *   child's own records start (`processGone` with the child's scope): Oh My Pi cancels and reaps
 *   every job a subagent owns as that run ends, and a later run of a subagent it keeps alive,
 *   which a record that runs it again after its end shows (`AgentWork.ranAgain`), reaps none
 *   (`task/executor.ts:5417`, `:5456` and `:5461` at 18.18.6-sami.20261216-034156, the release
 *   `.omp-pin` names);
 * - a job snapshot ends the job it names, and gives the child a `task` job runs, which its
 *   `agentId` names, its state, end and outcome, each dated by the record;
 * - the jobs the host lists when it takes the session up give each of them its state, and the
 *   take-up ends the work no event of the serving process saw start (`AgentWork.takeUp`);
 * - a child's own file's first record, written at `at`, is that child's start: a child still
 *   pending runs from then, since once the parent's `task` call has returned no record of the
 *   parent's says when a background child began, a child with any later state keeps it, and one
 *   whose start nothing gave takes it (`AgentWork.dated`);
 * - each dated record of a child's own file is that child's (`seen`): it gives the child its start
 *   where nothing did, and moves an end no record gave, a process's, to the newest such record
 *   (`AgentWork.dated`); and a message handed to the child, a prompt or a delivery, dated after
 *   its end starts a later run of it then (`prompted`), as a revive or a wake does, whose end a
 *   record of it dated later gives (`AgentWork.restarted`);
 * - a `task` call's details make each child their `progress` and `results` name and give it its
 *   state, and start no job: the job its result names (`details.async`) is its first background
 *   child;
 * - any other call starts the job its result names (`namedJob`), which ends where the record
 *   says so, and a `wait` result's job snapshots are read as above.
 * Whether the job a call names moved; true for a `task` call's details.
 */
export function noteWork<T extends ChildTimes>(
  work: AgentWork<T>,
  record: WorkRecord,
  keeper: ChildKeeper<T>,
  scope?: readonly string[]
): boolean {
  if (record.kind === "exit") {
    work.processGone(record.at, scope?.at(-1));
    return false;
  }
  if (record.kind === "jobs") {
    noteSnapshots(work, record.jobs, record.at, keeper);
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
    if (work.state(child)?.state === "pending") noteRunning(work, keeper, child, record.at);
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
  if (record.toolName === "wait") {
    noteSnapshots(work, fields(record.details)?.jobs, record.at, keeper);
  }
  return started || ended;
}

/** A `task` call's details (`TaskToolDetails`): each child's progress, and each one's result once
 *  it ended. A child the reader forgot takes only its end from them. */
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
      state: state === undefined || state === "pending" ? "pending" : "running",
    });
  for (const item of Array.isArray(details.progress) ? details.progress : []) {
    const progress = fields(item);
    const id = text(progress?.id);
    if (progress === undefined || id === undefined) continue;
    const { status } = progress;
    const state =
      typeof status === "string" && Object.hasOwn(PROGRESS_STATES, status)
        ? PROGRESS_STATES[status]
        : undefined;
    const kept = child(id, progress, state);
    if (state === undefined) continue;
    if (agentStreamSubagentEnded(state)) {
      noteEnd(work, keeper, id, state, { at, child: true });
    } else if (state === "running" && kept !== undefined) {
      noteRunning(work, keeper, id, kept.since);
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
    // Oh My Pi's own rule (`task/index.ts` at the pinned release): a run that exited 0 and
    // carries an error, a failed merge of its work included, needs recovery, so it failed.
    const failed = result.aborted === true || result.exitCode !== 0 || error !== undefined;
    const end = failed ? "failed" : "completed";
    const kept = child(id, result, end);
    const live = keeper.live?.(id) !== undefined;
    const ended = noteEnd(work, keeper, id, end, { at, child: true });
    if ((ended || live) && kept !== undefined) {
      keeper.heard?.(id, kept, {
        outcome: failed ? (error ?? text(result.output)) : text(result.output),
      });
    }
  }
}

/** The jobs a `wait` result or an `async-result` message written at `at` reports (Oh My Pi's job
 *  snapshots): each task job's state, end and outcome, for the child it runs, and each other
 *  job's end. A snapshot that a child runs after its end, as a job a later run of a child Oh My
 *  Pi kept alive registers (`attachIrcWakeTurnMonitor`, `task/executor.ts:3553-3581`), starts
 *  that run at the record's time. */
function noteSnapshots<T extends ChildTimes>(
  work: AgentWork<T>,
  jobs: unknown,
  at: number | undefined,
  keeper: ChildKeeper<T>
): void {
  if (!Array.isArray(jobs)) return;
  for (const item of jobs) {
    const job = fields(item);
    const state = jobStateIn(job?.status);
    if (job === undefined || state === undefined) continue;
    if (job.type !== undefined && job.type !== "task") {
      const id = text(job.jobId) ?? text(job.id);
      // Dated by the record, so a record of an earlier process's job under a reused id is older
      // news than the new job's start (`AgentWork.jobStarted`).
      const settledAt = isTime(job.settledAtMs) ? job.settledAtMs : at;
      if (id !== undefined && state !== "running") work.ended(id, { at: settledAt, state });
      continue;
    }
    const id = text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id) ?? "";
    const child = work.facts(id);
    if (state === "running") {
      const ran = work.state(id)?.state;
      // A record of an ended process runs nothing again (`AgentWork.running`).
      const since = ran !== undefined && agentStreamSubagentEnded(ran) ? at : child?.since;
      if (child === undefined || !noteRunning(work, keeper, id, since)) continue;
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
    keeper.heard?.(id, child, {
      outcome:
        state === "completed"
          ? text(job.resultText)
          : (text(job.errorText) ?? text(job.resultText)),
    });
  }
}

/** The jobs the host lists when it takes a session up, which are the session's own (its owner
 *  filter, `asyncJobSnapshot` in `session/async-job-views.ts:32-44` at the pinned release): each
 *  piece of work with no end they list takes the state they list it in, an end its
 *  `async-result` message has not recorded yet included, dated by the list where the job has no
 *  end time yet, as one cancelled whose run has not settled (`async/job-manager.ts:700`, `:884`
 *  and `:589`); and the work they leave out that no event of the serving process saw start ends
 *  with all the work below it (`AgentWork.takeUp`). */
function noteListed<T extends ChildTimes>(
  work: AgentWork<T>,
  record: Extract<WorkRecord, { readonly kind: "listed" }>,
  keeper: ChildKeeper<T>
): void {
  const { at, jobs, lastAt, owned } = record;
  for (const id of work.open()) {
    const job = jobs.find((each) => each.agentId === id || each.id === id);
    if (job === undefined) continue;
    const state = jobStateIn(job.status);
    const child = work.facts(id);
    if (state === "running") {
      if (child !== undefined) noteRunning(work, keeper, id, child.since);
    } else if (state !== undefined) {
      noteEnd(work, keeper, id, state, {
        child: job.agentId !== undefined,
        settledAt: isTime(job.endTime) ? job.endTime : at,
      });
    }
    if (child !== undefined && work.state(id)?.state === state) keeper.heard?.(id, child, {});
  }
  work.takeUp(
    jobs.flatMap((job) => (job.agentId === undefined ? [job.id] : [job.agentId, job.id])),
    at,
    owned,
    lastAt
  );
}

/** The child or job `id` runs from `at`, as a record says, but for a child whose runs this
 *  process's events give (`recordGives`). Whether it runs now. */
function noteRunning<T extends ChildTimes>(
  work: AgentWork<T>,
  keeper: ChildKeeper<T>,
  id: string,
  at: number | undefined
): boolean {
  if (!recordGives(keeper, id, false)) return false;
  work.running(id, at);
  return work.state(id)?.state === "running";
}

/**
 * The child or job `id` ended as `end`, as a record written at `at` says: at `settledAt` where the
 * record says when it settled, else at `at`. A child still pending ran first, from its `since`.
 * Where this ends a `child` in the run its `task` call began, it ends the work the child's own
 * records start too, at the same time (`noteWork`). A child whose runs this process's events give
 * takes from a record only the release's judgment that a run they ended `completed` failed, as a
 * `task` result's exit code gives it after the run's last reply (`task/executor.ts:976-982`,
 * `:2920-2944`), and the end of a run only a lifecycle frame reported (`recordGives`). Whether it
 * has that end now, so the rest of the record is no older news.
 */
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
    if (end === "failed") work.endFailed(id, endedAt);
    return work.state(id)?.state === end;
  }
  const startedAt = known.startedAt ?? work.facts(id)?.since;
  if (known.state === "pending" && startedAt !== undefined) work.running(id, startedAt);
  const ended = work.ended(id, { at: endedAt, state: end });
  if (work.state(id)?.state !== end) return false;
  if (ended && record.child && !work.ranAgain(id)) work.processGone(endedAt, id);
  return true;
}

/** One call of a session's branch, with what that session's records give it. */
export interface BranchCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly intent: string | undefined;
  /** The status and end its result goes out with (`AgentWork.result`); none while the branch holds
   *  no result of it. */
  readonly result: AgentWorkResult | undefined;
  /** Its result's status, else `in_progress` where the branch records its start. */
  readonly status: AgentStreamToolStatus | undefined;
}

interface CallRecord {
  readonly toolCallId: string;
  toolName?: string;
  intent?: string;
  started?: boolean;
  returned?: {
    readonly failed: boolean;
    readonly at: number | undefined;
    readonly toolName?: string;
  };
}

/** The calls of a session's branch, oldest first, as its entries are added root first: each call
 *  its assistant messages name, and each result of one they do not, with the status and end the
 *  session's own rows give such a call, by the same events (`noteWork`) and rule
 *  (`AgentWork.result`). Each child the branch's calls start is kept as `keeper` keeps it. */
export class BranchCalls<T extends ChildTimes> {
  /** The session's one work, which the branch's records give the events of. */
  readonly #work: AgentWork<T>;
  readonly #keeper: ChildKeeper<T>;
  readonly #scope: readonly string[] | undefined;
  readonly #calls: CallRecord[] = [];
  readonly #byId = new Map<string, CallRecord>();

  constructor(work: AgentWork<T>, keeper: ChildKeeper<T>, scope?: readonly string[]) {
    this.#work = work;
    this.#keeper = keeper;
    this.#scope = scope;
  }

  add(raw: unknown): void {
    this.#dated(raw);
    const record = jobRecord(raw);
    if (record !== undefined) {
      noteWork(this.#work, record, this.#keeper, this.#scope);
      if (record.kind === "call") {
        this.#call(record.toolCallId).returned = {
          at: record.at,
          failed: record.failed,
          ...(record.toolName && { toolName: record.toolName }),
        };
      }
      return;
    }
    const entry = fields(raw);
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
    }
  }

  /** A call's result, `raw` the entry the session will record of it, that the session's binding
   *  heard end before the branch holds it: added as that entry is, unless the branch gave the call
   *  its result already, so a read of a branch without it yet leaves the call with this result. */
  heard(raw: unknown): void {
    const record = jobRecord(raw);
    if (record?.kind !== "call" || this.#byId.get(record.toolCallId)?.returned !== undefined)
      return;
    this.add(raw);
  }

  /** Gives a child's own session's dated record to the work as that child's (`seen`), and a
   *  message that runs it as such (`prompted`): a prompt, or an incoming IRC message, for which
   *  the release wakes an idle session (`wakeForIrc`, `session/irc-bridge.ts:299-351`). */
  #dated(raw: unknown): void {
    const at = entryTime(raw);
    if (at === undefined || this.#scope === undefined) return;
    const entry = fields(raw);
    const handed =
      (entry?.type === "custom_message" && entry.customType === IRC_INCOMING) ||
      (entry?.type === "message" && fields(entry.message)?.role === "user");
    noteWork(this.#work, { at, kind: handed ? "prompted" : "seen" }, this.#keeper, this.#scope);
  }

  /** The newest `count` calls, else all of them. */
  calls(count?: number): BranchCall[] {
    const calls = count === undefined ? this.#calls : this.#calls.slice(-count);
    return calls.map(({ intent, returned, started, toolCallId, toolName }) => {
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
