import {
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream-tools";

/** How work ended: `incomplete` where no record says how. */
export type AgentWorkEnd = "completed" | "failed" | "incomplete";

/** What the events say of one piece of work now. */
export interface AgentWorkState {
  readonly state: AgentStreamSubagentState;
  /** When the run it shows started, where the event that said so was dated: its first run, or the
   *  one a later call resumed it for (`resumed`). */
  readonly startedAt?: number;
  /** When it ended, where the event that ended it was dated; none while it runs. */
  readonly endedAt?: number;
  /** What its end said, such as a failure's message; none while it runs. */
  readonly message?: string;
}

export interface Work {
  readonly id: string;
  /** Whether it is a job of an earlier process read after the job that holds its id now started:
   *  kept apart under that id, which names the other job (`AgentWork.jobStarted`). */
  readonly apart: boolean;
  /** The call whose work its run is: the one that started it, else the newest that resumed it. */
  toolCallId: string;
  /** The call that started it, which no resume moves: the one a `subagents` frame names. */
  readonly startedBy: string;
  /** Whether it is a child; else it is a job. */
  readonly child: boolean;
  /** The child whose end ends this job too. */
  readonly owner: string | undefined;
  /** The scope of the records that started it (`child`'s `start.scope`), shared by every record
   *  of one file. */
  readonly scope: readonly string[];
  state: AgentStreamSubagentState;
  startedAt: number | undefined;
  /** When the record that named it was dated (`child`'s and `jobStarted`'s `start.at`): what dates
   *  a child still pending. */
  readonly namedAt: number | undefined;
  endedAt: number | undefined;
  message: string | undefined;
  /** When the newest event that named its state was dated. */
  stateAt: number | undefined;
  /** When the process that ended it with no record of its end ended (`processGone`): no record
   *  from that process or undated runs it again. */
  goneAt: number | undefined;
  /** Whether a record of it says how it ended (`ended`, or a child's end where it says how its
   *  jobs went), not the process's end or a failed child's, which say nothing of how it went. */
  recorded: boolean;
  /** Whether its end is the one the session's take-up gave it (`AgentWork.recorded`). */
  takenUp?: boolean;
  /** Whether a run of it started after an end (`restarted`): a later run, not the one its call
   *  began. */
  again?: boolean;
  /** When its own session's first record was written (`AgentWork.opened`): when its first run
   *  started. */
  openedAt?: number;
  /** An end dated after its end, which `ended` could not take: the end of a later run, which a
   *  record of that run's start (`restarted`) brings in. */
  later?:
    | { readonly at: number; readonly state: AgentWorkEnd; readonly message?: string }
    | undefined;
  /** When the host cancelled the job of a later run of it, a wake's, before any record read that
   *  run (`AgentWork.laterRunCancelled`): a record of that run's start (`restarted`) ends it then. */
  laterCancel?: number;
  /** Its own session's last record, where that is a reply that ended a turn (`AgentWork.replied`):
   *  when, and how it stopped. */
  lastReply?: { readonly at: number; readonly state: AgentWorkEnd } | undefined;
  /** When the newest reply of its own that paused its run was dated (`AgentWork.paused`): no reply
   *  dated then or before ended a run. */
  paused?: number;
}

/** 1 for a state with no end, else 0: what a piece of work in `state` adds to a count of those
 *  that still run. */
export function openCount(state: AgentStreamSubagentState): number {
  return agentStreamSubagentEnded(state) ? 0 : 1;
}

/** Whether an event dated `at` is older news than the one that gave `work` its state. */
export function older(work: Work, at: number | undefined): boolean {
  return at !== undefined && work.stateAt !== undefined && at < work.stateAt;
}

/** The end a child's end gives a job it owns that has no record of its own end: a child that
 *  failed says nothing of how its job went. */
export function ownedEnd(end: AgentWorkEnd): AgentWorkEnd {
  return end === "failed" ? "incomplete" : end;
}

/** Whether `end` may end `work`: work with no end, or work that ended `incomplete` with no record
 *  of how (the end of a process or a take-up, a cut, or a failed child's), which a recorded end
 *  replaces, and for a child an end of its own of any kind, that boundary saying nothing of how its
 *  run ended. A child that boundary ended before it ran, with no start and no session of its own,
 *  had no run for an end of its own to tell of, as a job the host cancelled before its launch has
 *  none, unless the event that ends it says a run of it started (`ran`). A stop a record says
 *  (`incomplete` by `ended`) is final as any recorded end is. */
export function ends(work: Work, end: AgentWorkEnd, ran = false): boolean {
  if (!agentStreamSubagentEnded(work.state)) return true;
  if (work.state !== "incomplete" || work.recorded) return false;
  if (work.child) return ran || work.startedAt !== undefined || work.openedAt !== undefined;
  return end !== "incomplete";
}

export function stateOf(work: Work): AgentWorkState {
  return {
    state: work.state,
    ...(work.startedAt === undefined ? {} : { startedAt: work.startedAt }),
    ...(work.endedAt === undefined ? {} : { endedAt: work.endedAt }),
    ...(work.message === undefined ? {} : { message: work.message }),
  };
}

/** Keeps an end the ended child `work` could not take where it is dated after the child's end:
 *  the end of a later run, which a record of that run's start brings in (`AgentWork.restarted`). */
export function keepLater(
  work: Work,
  state: AgentWorkEnd,
  message: string | undefined,
  at: number | undefined
): void {
  if (!work.child || at === undefined || work.endedAt === undefined || at <= work.endedAt) return;
  work.later = { at, state, ...(message !== undefined && { message }) };
}

/** The child's last reply that ended a turn, where none of its runtime's events said that reply
 *  paused its run (`Work.paused`). */
export function endingReply(work: Work): Work["lastReply"] {
  const reply = work.lastReply;
  return reply === undefined || reply.at <= (work.paused ?? Number.NEGATIVE_INFINITY)
    ? undefined
    : reply;
}

/** When the run of `work` that an end dated `at` ends ended, by the child's own records: at its
 *  last reply that ended a turn (`endingReply`) where that reply lies in that run, at or after the
 *  run's start and at or before `at`, since a run ends with that reply, as its `agent_end` dates
 *  it live; else, and for a job, at `at`. */
export function ownEnd(work: Work, at: number | undefined): number | undefined {
  const reply = endingReply(work);
  if (!work.child || reply === undefined || at === undefined) return at;
  return reply.at <= at && reply.at >= (work.startedAt ?? Number.NEGATIVE_INFINITY) ? reply.at : at;
}
