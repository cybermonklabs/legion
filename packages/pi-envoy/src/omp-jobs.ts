// Oh My Pi's records of the work a session's calls start, this process's own events of its
// subagents' runs and the host's list of jobs at a take-up, mapped to the lifecycle events of
// `AgentWork`: one function (`noteWork`) for the session's own entries and each subagent's session
// file alike, one (`noteRuns`) for a subagent's runs, and the calls a branch holds (`BranchCalls`).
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
import { readOnce } from "@legion/pi-shared/read-once";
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

/** A background job's state, as Oh My Pi's job statuses give it: a cancelled job's run was cut,
 *  neither completed nor failed (`async/job-manager.ts:695-703`), as the release judges a run its
 *  cancel aborts (`task/executor.ts:3214-3226`). */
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

/** A `task` item's progress status: an aborted run was cut (`task/executor.ts:3226`). */
const PROGRESS_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  aborted: "incomplete",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

/** The state a `task` item's progress `status` gives its child; undefined for any other value. */
export function progressState(status: unknown): AgentStreamSubagentState | undefined {
  return typeof status === "string" && Object.hasOwn(PROGRESS_STATES, status)
    ? PROGRESS_STATES[status]
    : undefined;
}

/** The child a job snapshot names, by the id the session's work keeps it under: a `task` job's
 *  agent; undefined for a job of another type, which runs no child, and one that names none. */
export function snapshotChild(job: Record<string, unknown>): string | undefined {
  if (job.type !== undefined && job.type !== "task") return undefined;
  return text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id);
}

/** The jobs an `async-result` message reports, read once per process for every reader: its
 *  details hold the background jobs' output, which each read parses whole. */
const reportedJobs = readOnce((record: object) => {
  const jobs = fields(fields(record)?.details)?.jobs;
  return Array.isArray(jobs) ? jobs : undefined;
});

/** The children the `async-result` message `record` reports the end of, by the id the session's
 *  work keeps each under, in its order; none for any other record. */
export function asyncResultChildren(record: Record<string, unknown>): string[] {
  if (record.customType !== ASYNC_RESULT) return [];
  const jobs = reportedJobs(record);
  if (jobs === undefined) return [];
  return jobs.flatMap((item) => {
    const job = fields(item);
    const id = job === undefined ? undefined : snapshotChild(job);
    return id === undefined ? [] : [id];
  });
}

/** The background job a call's result or live update names (`details.async`). Oh My Pi's own
 *  terminal and ACP mapper keep such a call in progress while that job's state is `running`, and
 *  settle it on the job's end (`interactive-mode.ts`, `acp-event-mapper.ts` at the pinned
 *  release). Its id names a job only within one job manager, one root session's
 *  (`sdk.ts:2851-2859`), which numbers its jobs anew in each process (`bg_<n>`,
 *  `async/job-manager.ts:1146`) and never gives an id a live job holds to another
 *  (`:1140-1160`): so the id of an earlier process's job can name a new one, which
 *  `AgentWork.jobStarted` tells apart by when each started. */
function namedJob(
  details: unknown
): { readonly job: string; readonly state: JobState } | undefined {
  const async = fields(fields(details)?.async);
  const job = text(async?.jobId);
  const state = jobStateIn(async?.state);
  return job === undefined || state === undefined ? undefined : { job, state };
}

/** A job as the host's own snapshot lists it (`getAsyncJobSnapshot`'s running and recent jobs,
 *  `session/async-job-views.ts:14-28`). */
export interface OmpJob {
  readonly id: string;
  readonly agentId?: string;
  readonly status: string;
  readonly startTime?: number;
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
      /** The cut that ended a listed job, made by a move of this process away from the session
       *  that job was of (`OmpLiveSource.cutOf`). */
      readonly cutOf?: (id: string, startTime: number | undefined) => OmpLiveCut | undefined;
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

/** What a call's result records of the work its call started. */
function resultRecord(result: CallResult): Extract<JobRecord, { readonly kind: "call" }> {
  const { at, details, isError, toolCallId, toolName } = result;
  return { at, details, failed: isError, kind: "call", startedAt: undefined, toolCallId, toolName };
}

/** Reads what one journal entry records of the work its session's calls start: the end of the
 *  session's process, the jobs an `async-result` message reports, or a call's result. */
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

/** The job snapshots `record` carries, each a record: an `async-result` message's, and a `wait`
 *  result's. */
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

/** One run of a subagent as this process's events gave it (`OmpLiveRuns`). */
export interface OmpLiveRun {
  /** Its place among all the subagent's runs, the oldest kept ones let go of. */
  readonly index: number;
  /** When it started, by its start frame or its `agent_start`; none where only its end was
   *  heard. */
  readonly start?: number;
  /** When it ended, by its `agent_end`, its end frame or its binding's stop; none while it runs
   *  or waits on work. */
  readonly end?: number;
  readonly state?: AgentWorkEnd;
  /** Whether its binding's stop ended it and no end frame judged it since: an end of its process,
   *  not of how it went. */
  readonly stopped?: boolean;
  /** Whether its end frame came, the release's word that it finalized the run, which it sends
   *  once it reaped every job a first run's subagent owns (`task/executor.ts:5413-5425`). */
  readonly framed?: boolean;
  /** Whether its `agent_end` came at a terminal `yield`'s result, where the release parks a run
   *  whose own jobs still run and goes on from it with a notice turn rather than finalize it
   *  (`task/executor.ts:2143-2150`, `:2845-2868`). */
  readonly parked?: boolean;
  /** Whether it is the run the subagent's `task` call began, at whose end the release cancels
   *  and reaps every job the subagent owns (`task/executor.ts:5417`, `:5456`, `:5461`); a later
   *  run, a wake turn, reaps none. */
  readonly first: boolean;
  /** What reported its start: the subagent's own binding (`hook`), or only a lifecycle frame. */
  readonly source: "hook" | "frame";
  /** Whether it started while the process serves its session now, since its latest
   *  `session_start` or `session_switch`. */
  readonly current: boolean;
}

/** How far `runs`, a child's runs as this process's events gave them, give that child's runs,
 *  where `reported` says whether a binding of this process reports its own session: a run that
 *  started in an earlier serving of the session and never ended gives none, its process having
 *  let it go. */
export function liveRunState(
  runs: readonly OmpLiveRun[] | undefined,
  reported: boolean
): LiveRunState | undefined {
  if (runs === undefined) return undefined;
  const last = runs.at(-1);
  if (last === undefined || last.end !== undefined) return "held";
  if (!last.current) return undefined;
  // A run its start frame opened is the binding's once one reports the child, before the
  // binding's `agent_start` comes.
  return last.source === "frame" && !reported ? "framed" : "held";
}

/** Whether the child or job `id` has ended, as `work` reads it now. */
export function workEnded<T>(work: AgentWork<T>, id: string): boolean {
  const state = work.state(id)?.state;
  return state !== undefined && agentStreamSubagentEnded(state);
}

/** How the session keeps the children its records and its children's own files name. */
export interface ChildKeeper<T extends ChildTimes> {
  /** What it keeps of the new child `id`, made from the first record that names it. */
  readonly make: (id: string, record: Record<string, unknown>, since: number | undefined) => T;
  /** A record of the kept child `id` that is no older than the child's state: a `task` call's
   *  progress row (`progress`), or an end. */
  readonly heard?: (
    id: string,
    child: T,
    record: { readonly progress?: Record<string, unknown> }
  ) => void;
  /** How far this process's own events give the runs of the child `id`, undefined where none
   *  does: then its records give its state. */
  readonly live?: (id: string) => LiveRunState | undefined;
}

/** Whether a record may give the child `id` a state, an end where `ending`: one whose runs this
 *  process's events give takes nothing from a record, but the end of a run only a lifecycle frame
 *  reported, whose end frame the release can drop
 *  (`thread/services/runtime-remote.ts:191-196`). */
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
 *   (`task/executor.ts:5417`, `:5456` and `:5461` at 18.18.6-sami.20261219-064046, the release
 *   `.omp-pin` names);
 * - a job snapshot ends the job it names, and gives the child a `task` job runs, which its
 *   `agentId` names, its state and end, each dated by the record;
 * - the jobs the host lists when it takes the session up give each of them its state, and the
 *   take-up ends the work no event of the serving process saw start (`AgentWork.takeUp`);
 * - a child's own file's first record, written at `at`, is that child's start: a child still
 *   pending runs from then, since once the parent's `task` call has returned no record of the
 *   parent's says when a background child began, a child with any later state keeps it, and one
 *   whose start nothing gave takes it (`AgentWork.dated`);
 * - each dated record of a child's own file is that child's (`seen`): it gives the child its start
 *   where nothing did, and moves an end no record gave, a process's, to the newest such record
 *   (`AgentWork.dated`); and a message that runs the child, a prompt or a delivery that starts a
 *   turn, dated after its end starts a later run of it then (`prompted`), as a revive or a wake
 *   does, whose end a record of it dated later gives (`AgentWork.restarted`);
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

/** How many of a child's runs this process's events gave (`OmpLiveRun`) its work holds, and
 *  whether the last of those had its end then (`noteRuns`). */
export interface RunsNoted {
  readonly runs: number;
  readonly ended: boolean;
  /** Whether that end was its binding's stop, which an end frame may judge later. */
  readonly stopped: boolean;
  /** Whether that end reaped the work below the child (`noteRuns`). */
  readonly reaped?: boolean;
  /** When the last of those started then. */
  readonly start?: number;
}

/**
 * Gives `work` each start and end of `runs`, the runs of the child `id` this process's events
 * gave, that `noted` says it does not hold yet: a run's start, but for one that started in an
 * earlier serving of the session and never ended, and its end; and an end frame's judgment that a
 * run its `agent_end` ended `completed` failed or was cut, keeping that end's time. The run its
 * `task` call began also ends all the work the child's own records started, at its end, as the
 * release reaps that work as it finalizes the run (`task/executor.ts:5413-5425`); but for a run
 * that ended at a terminal `yield` (`parked`), which the release parks while that work runs and
 * goes on from (`:2143-2150`, `:2845-2868`), as the child's records read that reply as a pause
 * (`BranchCalls`), so its work ends with it only once its end frame came or its binding stopped.
 * A later run ends none of it. A start only a frame reported moves no start the child's own
 * session gave before while the work reads it running, the frame coming late. The run its `task`
 * call began is no later run, though a record read before it ended the child, as a restore reads
 * the records before the runs (`AgentWork.restarted`'s `began`), so the first record of the
 * child's own session still gives its start, as it did live. A later run's start that the record
 * of its turn's first message moved while it runs moves in the work too. What the work holds of
 * the runs now.
 */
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
    // A run the release went on with after the end its own `agent_end` gave, as it does with its
    // reminder to answer through `yield` and a run it parked at one, runs again from the start it
    // had, as the same run (`OmpLiveRuns`).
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
    // Oh My Pi's own rule (`task/index.ts` at the pinned release): a run that exited 0 and
    // carries an error, a failed merge of its work included, needs recovery, so it failed; an
    // aborted run was cut (`task/executor.ts:3214-3226`).
    const failed = result.aborted === true || result.exitCode !== 0 || error !== undefined;
    const end = result.aborted === true ? "incomplete" : failed ? "failed" : "completed";
    const kept = child(id, result, end);
    const live = keeper.live?.(id) !== undefined;
    const ended = noteEnd(work, keeper, id, end, { at, child: true });
    if ((ended || live) && kept !== undefined) keeper.heard?.(id, kept, {});
  }
}

/** The jobs a `wait` result or an `async-result` message written at `at` reports (Oh My Pi's job
 *  snapshots): each task job's state and end, for the child it runs, and each other
 *  job's end. A snapshot that a child runs after its end, as a job a later run of a child Oh My
 *  Pi kept alive registers (`attachIrcWakeTurnMonitor`, `task/executor.ts:3553-3581`), starts
 *  that run at the record's time. */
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
      // Dated by the record, so a record of an earlier process's job under a reused id is older
      // news than the new job's start (`AgentWork.jobStarted`).
      const settledAt = isTime(job.settledAtMs) ? job.settledAtMs : at;
      if (id !== undefined && state !== "running") work.ended(id, { at: settledAt, state });
      continue;
    }
    const id = snapshotChild(job) ?? "";
    const child = work.facts(id);
    if (state === "running") {
      const ran = work.state(id)?.state;
      // A record of an ended process runs nothing again (`AgentWork.running`).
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

/** The jobs the host lists when it takes a session up, which are the process's own, of each
 *  session it served under its one agent (its owner filter, `asyncJobSnapshot` in
 *  `session/async-job-views.ts:32-44` at the pinned release): a job a move away from another
 *  session cut was that session's, so it is none of this one's (`cutOf`), and one a move away from
 *  this session cut ran no later than that cut, so it is none of the work that took its id after
 *  it, another process's job the runtime numbered alike (`AgentWork.jobStarted`). Each piece of
 *  work with no end they list takes the state they list it in, an end its `async-result` message
 *  has not recorded yet included, dated by the list where the job has no end time yet, and a
 *  cancelled one by the cut of the move that cancelled it, which comes before its run settles
 *  (`async/job-manager.ts:695-703`, then `:589`); a child's cancelled job ends the child as a cut
 *  does, an end of its own that its records give replacing it, since the host cancels the job of
 *  a run that already ended too, but for the job of a later run, a wake's, as the move's cut says
 *  or the records read so far do, which ends that run alone (`AgentWork.laterRunCancelled`); and
 *  the work they leave out that no event of the serving process saw start ends with all the work
 *  below it (`AgentWork.takeUp`). */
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

/** The child or job `id` runs, as a record written at `at` says, but for a child whose runs this
 *  process's events give (`recordGives`): from then where it is the child's own (`started`), and
 *  from no time a parent's record gives, which says it runs but not since when, a child running
 *  as its job holds its permit, before its session exists (`task/index.ts:1976-1981`). Whether it
 *  runs now. */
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

/**
 * The child or job `id` ended as `end`, as a record written at `at` says: at `settledAt` where the
 * record says when it settled, else at `at`. A child still pending ran first, from no time the
 * record gives. Where this ends a `child` in the run its `task` call began, it ends the work the
 * child's own records start too, at the same time (`noteWork`). A child whose runs this process's
 * events give takes from a record only the release's judgment that a run they ended `completed`
 * failed, as a `task` result's exit code gives it after the run's last reply
 * (`task/executor.ts:976-982`, `:2920-2944`), and the end of a run only a lifecycle frame
 * reported (`recordGives`). Whether it has that end now, so the rest of the record is no older
 * news.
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
  /** For a `task` call, the children its arguments request (`requestedChildren`), and when its
   *  assistant message was written. */
  requested?: { readonly names: readonly string[]; readonly at: number | undefined };
  returned?: {
    readonly failed: boolean;
    readonly at: number | undefined;
    readonly toolName?: string;
    /** Whether the session's binding heard it end, and the branch holds no entry of it yet. */
    readonly heard: boolean;
  };
}

/** The children a `task` call's arguments request, by the id the release makes of each name:
 *  one item, or a batch under `tasks`, each an item or a bare name (`task/types.ts:81-151` at the
 *  pinned release). The release keeps of a name only `A-Za-z0-9_-`, trimmed and cut at 48, and
 *  gives a name of none of them a generated id no record names (`task/index.ts:1595-1596`,
 *  `task/name-generator.ts:1573-1579`), so such a name requests no child found by name. */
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

/** A `task` call a branch holds no result of: the children its arguments request, and when its
 *  assistant message was written. */
export interface OpenTaskCall {
  readonly toolCallId: string;
  readonly names: readonly string[];
  readonly at: number | undefined;
}

/** The `task` calls of `entries` that have no result among them. */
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
  /** The background jobs a child's own calls started that no record of its session delivered
   *  yet, by id, a child's job by the child's: while one runs, a reply that stops normally or
   *  fails pauses the run (`#replied`). */
  readonly #undelivered = new Set<string>();
  /** When the newest reply of a child's own session ended, which the results of its calls follow
   *  (`#replied`). */
  #replyAt: number | undefined;

  constructor(work: AgentWork<T>, keeper: ChildKeeper<T>, scope?: readonly string[]) {
    this.#work = work;
    this.#keeper = keeper;
    this.#scope = scope;
  }

  add(raw: unknown): void {
    const entry = fields(raw);
    const at = entryTime(raw);
    // A child's own file dates the processes before the session's take-up as its own records do,
    // but where this process ran the child then.
    if (at !== undefined && this.#scope !== undefined) this.#work.recorded(at, this.#scope.at(-1));
    const record = jobRecord(raw);
    // A process's own end is no activity of the session, and dates no end it gives.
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

  /** The `task` calls of the branch it holds no result of (`OpenTaskCall`). */
  openTasks(): OpenTaskCall[] {
    return this.#calls.flatMap(({ requested, returned, toolCallId }) =>
      requested === undefined || returned !== undefined || requested.names.length === 0
        ? []
        : [{ at: requested.at, names: requested.names, toolCallId }]
    );
  }

  /** Gives the work a child's own session's newest record (`AgentWork.replied`): a reply that
   *  ended its run (`replyEnd`), by how it ended and the time the release stamped at its end
   *  (`session/agent-session.ts:7161-7163`), and a terminal `yield` result, which ended its run at
   *  the reply that called it (`terminalYield`), else none. One that stopped normally or failed
   *  while a job the child's calls started had not been delivered paused the run
   *  (`AgentWork.paused`), as the release goes on from it once the job's `async-result` is in
   *  (`session/agent-session.ts:5344-5358`, `:8876-8888`). */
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
      // A job that ended before the reply, as the end of the run before reaps it, ran no longer
      // then, though no record delivered it.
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

  /** Keeps which background jobs a child's own calls started that no record of its session
   *  delivered (`#undelivered`): the job a call's result names while it runs, and each child a
   *  background `task` call's result names, until a job snapshot or a result lists its end. */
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

  /** A call's result the session's binding heard end before the branch holds it: added as the
   *  entry the session will record of it is, for a call the branch holds with no result yet, so a
   *  read of a branch without it yet leaves the call with this result; a call a move of the branch
   *  cut takes none. */
  heard(result: CallResult): void {
    const call = this.#byId.get(result.toolCallId);
    if (call === undefined || call.returned !== undefined) return;
    this.#dated(result.at, false);
    this.#note(resultRecord(result), true);
  }

  /** Whether an entry of the branch gave the call `toolCallId` its result. */
  holds(toolCallId: string): boolean {
    return this.#byId.get(toolCallId)?.returned?.heard === false;
  }

  /** Gives the work what one record records, and its call the result it gives, one its binding
   *  `heard` end or the branch's own. */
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

  /** Gives a child's own session's record dated `at` to the work as that child's (`seen`), or,
   *  where `runs` says it is a message that runs the child, as such (`prompted`). */
  #dated(at: number | undefined, runs: boolean): void {
    if (at === undefined || this.#scope === undefined) return;
    noteWork(this.#work, { at, kind: runs ? "prompted" : "seen" }, this.#keeper, this.#scope);
  }

  /** The branch's calls, oldest first. */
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
