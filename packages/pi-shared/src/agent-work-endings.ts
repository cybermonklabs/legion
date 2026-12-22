import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";
import type { ProcessBoundary, ProcessEnds } from "./agent-work-ends";
import { REMEMBERED } from "./agent-work-remembered";
import { type AgentWorkEnd, endingReply, older, type Work } from "./agent-work-state";
import { rememberBounded } from "./bounded-set";

/** What ended work with no record of how (`WorkEndings.endBy`): the end of a process or a take-up
 *  (`ProcessBoundary`), the host's cancel of a job, a later job that took its id, or the end of the
 *  child that owns it, which says nothing of how its job went. */
export type EndedBy = ProcessBoundary["by"] | "cancel" | "replaced" | "owner";

/** What the rules of `WorkEndings` read and change of one session's work (`AgentWork`). */
export interface EndingsHost {
  readonly ends: ProcessEnds;
  /** Every child and job the work knows. */
  known(): Work[];
  /** The child or job that holds the id `id`. */
  work(id: string): Work | undefined;
  /** The children whose own records started work that has no end (`AgentWork.openScopes`). */
  openScopes(): ReadonlySet<string>;
  /** Ends `work` as `end` at `at`, recorded where `recorded` says so (`AgentWork.#end`). */
  end(
    work: Work,
    end: AgentWorkEnd,
    at: number | undefined,
    message: string | undefined,
    recorded: boolean
  ): void;
  /** Dates the end of `work` `at` with its call's end, and lists that call again
   *  (`AgentWork.#moveEnd`). */
  moveEnd(work: Work, at: number): void;
}

/**
 * How the end of a process, a take-up and the end of a child's own run end the work they ran,
 * for `AgentWork`: all the work a process ran (`endRan`, `childProcessGone`), each piece with no
 * record of how (`endBy`) or at a child's own last reply where that ended its run
 * (`endWithReply`), and the work a child's run end reaps (`reapAt`, `reapedAt`); and how a later
 * read moves the end a take-up or an exit gave (`moveTakenUpEnds`, `moveToFirstExit`).
 */
export class WorkEndings {
  readonly #host: EndingsHost;
  /** The jobs let go of by id as a later job took it, each ended where no record of its own holds
   *  its end, a take-up's or an exit's (`replaced`), the newest `REMEMBERED`. */
  readonly #replaced = new Set<Work>();

  constructor(host: EndingsHost) {
    this.#host = host;
  }

  /**
   * Ends `work` `incomplete` with no record of how, as `by` ends it, and no record dated at or
   * before `at`, nor an undated one, runs it again (`goneAt`): a take-up as it ends work whose
   * newest record is dated `newest` (`ProcessEnds.takenUpEnd`); the session's process, at the
   * latest it ran (`at`) or at no known time, a child's process, the session's recorded exit, the
   * host's cancel of a job, a later job that takes its id and the end of the job's owner at `at`.
   * The work keeps the time of its own newest record: a record of its own end dated after it is no
   * older news than any of these ends, since the work may have ended first, and an exit read later
   * moves a take-up's end to the first exit after it (`moveToFirstExit`).
   */
  endBy(work: Work, by: EndedBy, at: number | undefined, newest: number | undefined): void {
    const stateAt = work.stateAt;
    const endedAt = by === "takeUp" ? this.#host.ends.takenUpEnd(newest) : at;
    this.#host.end(work, "incomplete", endedAt, undefined, false);
    work.stateAt = stateAt;
    work.takenUp = by === "takeUp";
    work.goneAt = at ?? Number.POSITIVE_INFINITY;
  }

  /** Ends the later run of `work` that started at `at` at the host's cancel of its job, read
   *  before that run was (`AgentWork.laterRunCancelled`), where that cancel came at or after
   *  `at`. */
  takeLaterCancel(work: Work, at: number): void {
    const cancel = work.laterCancel;
    delete work.laterCancel;
    if (cancel !== undefined && cancel >= at && !agentStreamSubagentEnded(work.state)) {
      this.endBy(work, "cancel", cancel, undefined);
    }
  }

  /** Keeps `work`, a job let go of by id as a later job took it, whose end no record of its own
   *  holds: a later read still moves that end on (`moveTakenUpEnds`) or back to its own process's
   *  exit (`moveToFirstExit`). */
  replaced(work: Work): void {
    rememberBounded(this.#replaced, work, REMEMBERED);
  }

  /** Where a take-up ends `work` now: from its own newest record, else, for a child still
   *  pending, from the record that named it, as the take-up dated it (`endRan`). */
  takenUpEnd(work: Work): number | undefined {
    return this.#host.ends.takenUpEnd(work.stateAt ?? work.namedAt);
  }

  /** Moves the end a take-up gave each piece of work to `endedAt(work)` where that is later.
   *  Whether any moved. */
  moveTakenUpEnds(endedAt: (work: Work) => number | undefined): boolean {
    let changed = false;
    for (const work of [...this.#host.known(), ...this.#replaced]) {
      if (work.takenUp !== true || work.state !== "incomplete") continue;
      const at = endedAt(work);
      if (at === undefined || at <= (work.endedAt ?? Number.NEGATIVE_INFINITY)) continue;
      this.#host.moveEnd(work, at);
      changed = true;
    }
    return changed;
  }

  /** Ends at the exit `at` the work a take-up or a later exit ended, read before this exit, where
   *  this is the first exit after the work's own newest record (`ProcessEnds.takenUpEnd`): the exit
   *  of the process that wrote that record, as an earlier process's exit appended off the branch
   *  is read only after the newer exits on it. Whether any moved. */
  moveToFirstExit(at: number): boolean {
    let moved = false;
    for (const work of [...this.#host.known(), ...this.#replaced]) {
      if (work.state !== "incomplete" || work.recorded) continue;
      if (work.takenUp !== true && !this.#host.ends.isExit(work.endedAt)) continue;
      if ((work.endedAt ?? Number.NEGATIVE_INFINITY) <= at) continue;
      if (this.takenUpEnd(work) !== at) continue;
      this.#host.moveEnd(work, at);
      moved = true;
    }
    return moved;
  }

  /** Ends what the process of the child `id` ran, that process having ended at `at`
   *  (`AgentWork.processGone`): the child and the work below it with no end, and those an end of
   *  the session's process or a take-up as late or later ended with no record of how, since the
   *  child's process ended by then, as a read of the child's own file after the session's shows,
   *  so a later exit of the session moves none of them. The work of a call the module no longer
   *  knows by id is its caller's to end. Whether any of it had no end. */
  childProcessGone(id: string, at: number | undefined): boolean {
    const child = this.#host.work(id);
    const own =
      child?.child === true &&
      (agentStreamSubagentEnded(child.state) ? this.endedSince(child, at) : !older(child, at));
    if (own && !this.endWithReply(child, at ?? Number.POSITIVE_INFINITY)) {
      this.endBy(child, "child", at, undefined);
    }
    for (const below of this.#host.known()) {
      if (below.scope.includes(id) && this.endedSince(below, at)) {
        this.endBy(below, "child", at, undefined);
      }
    }
    const changed = this.endRan("child", at, (path) => path.includes(id), [id]);
    return own || changed;
  }

  /**
   * Ends what a process that ended at `at` ran, as `by` says it ended (`endBy`): each child and
   * job with no end, kept or forgotten, that `ran` names by its scope or itself. Work with no
   * record of its own state yet, a child still pending, is dated by the record that named it. With
   * `at`, keeps the end of each child of `scopes`, whose process this is, so a record of it read
   * later ends what it starts; an undated end keeps none, so it ends nothing that runs after it.
   * The work of a call the module no longer knows by id is its caller's to end. Whether any work
   * had no end.
   */
  endRan(
    by: ProcessBoundary["by"],
    at: number | undefined,
    ran: (scope: readonly string[], work?: Work) => boolean,
    scopes: readonly string[] = []
  ): boolean {
    if (at !== undefined) {
      for (const scope of scopes) this.#host.ends.scopeGone(scope, at, by === "takeUp");
    }
    let changed = false;
    for (const work of this.#host.known()) {
      if (agentStreamSubagentEnded(work.state) || !ran(work.scope, work)) continue;
      if (!this.endWithReply(work, at ?? Number.POSITIVE_INFINITY)) {
        this.endBy(work, by, at, work.stateAt ?? work.namedAt);
      }
      changed = true;
    }
    return changed;
  }

  /** Forgets the jobs let go of, as a conversation's clear does. */
  clear(): void {
    this.#replaced.clear();
  }

  /** Ends `work`, which a record dated `at` started, where that record is of a process that has
   *  ended: dated at or before the newest dated end of the process, as that end ends what the
   *  process ran (`endBy`), its newest record being `at`. */
  endIfGone(work: Work, at: number | undefined): void {
    const boundary = this.#host.ends.boundary(work);
    if (boundary === undefined || at === undefined || at > boundary.at) return;
    this.endBy(work, boundary.by, boundary.at, at);
    if (work.child) this.#host.ends.scopeGone(work.id, boundary.at, boundary.by === "takeUp");
  }

  /** Ends the child `work` at its own session's last reply, where that is its last record
   *  (`AgentWork.replied`) and lies in its run, at or after the run's start, since a read again of
   *  its session meets an earlier run's reply before the record of a later run's start: one with
   *  no end where a process's end or a take-up at `goneAt` ends it, or one such an end, or the
   *  host's cancel of a later run's job, already ended with no record of how. Whether it did. */
  endWithReply(work: Work, goneAt?: number): boolean {
    const reply = endingReply(work);
    if (!work.child || reply === undefined) return false;
    if (reply.at < (work.startedAt ?? Number.NEGATIVE_INFINITY)) return false;
    const open = !agentStreamSubagentEnded(work.state);
    const byProcess = work.state === "incomplete" && !work.recorded && work.goneAt !== undefined;
    if (open ? goneAt === undefined : !byProcess) return false;
    // A reply that ended a turn while work of its own still ran paused the run on that work
    // (`session/agent-session.ts:8875-8888` at the pinned release), so it ended no run; an aborted
    // reply ended its run whatever still ran, an aborting run settling at once (`:8869-8873`).
    // Work that ended before the reply, as the end of the run its `task` call began reaps it, ran
    // no longer then.
    const paused =
      this.unsettledBelow(work.id).some(
        (below) => (below.endedAt ?? Number.POSITIVE_INFINITY) >= reply.at
      ) || this.#host.openScopes().has(work.id);
    if (reply.state !== "incomplete" && paused) return false;
    const gone = goneAt ?? work.goneAt;
    this.#host.end(work, reply.state, reply.at, undefined, true);
    work.goneAt = gone;
    // The end of the run its `task` call began reaps the child's own work
    // (`task/executor.ts:5417` at the pinned release), so that work ended at the reply too.
    if (work.again !== true) this.reapAt(work.id, reply.at);
    return true;
  }

  /** Ends the work the child `id`'s own records started at `at`, the end of the run that reaped
   *  it (`unsettledBelow`). */
  reapAt(id: string, at: number): void {
    this.#host.ends.scopeGone(id, at);
    for (const below of this.unsettledBelow(id)) this.endBy(below, "child", at, undefined);
  }

  /** The end of the run the child `id`'s `task` call began, at `at`, replaced the end of a process
   *  or a take-up at `goneAt`: that end ended the work below the child as the run's end reaps it,
   *  so the work it ended with no record of how ends at the run's end. */
  reapedAt(id: string, goneAt: number, at: number | undefined): void {
    if (at === undefined) return;
    this.#host.ends.scopeReaped(id, at);
    for (const below of this.unsettledBelow(id)) {
      if (below.goneAt === goneAt && agentStreamSubagentEnded(below.state)) {
        this.endBy(below, "child", at, undefined);
      }
    }
  }

  /** The work the child `id`'s own records started that no end of its own ended: work with no
   *  end, and work an end of a process or a take-up ended with no record of how. */
  unsettledBelow(id: string): Work[] {
    return this.#host
      .known()
      .filter(
        (below) =>
          below.scope.includes(id) &&
          (!agentStreamSubagentEnded(below.state) ||
            (below.state === "incomplete" && !below.recorded && below.goneAt !== undefined))
      );
  }

  /** Whether the end of a process or a take-up ended `work` at or after `at`, with no record of
   *  how. */
  endedSince(work: Work, at: number | undefined): boolean {
    return (
      at !== undefined &&
      work.state === "incomplete" &&
      !work.recorded &&
      work.goneAt !== undefined &&
      (work.endedAt ?? Number.POSITIVE_INFINITY) >= at
    );
  }
}
