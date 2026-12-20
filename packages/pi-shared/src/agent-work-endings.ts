import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";
import type { ProcessBoundary, ProcessEnds } from "./agent-work-ends";
import { type AgentWorkEnd, endingReply, type Work } from "./agent-work-state";

/** What the rules of `WorkEndings` read and change of one session's work (`AgentWork`). */
export interface EndingsHost {
  readonly ends: ProcessEnds;
  /** Every child and job the work knows. */
  known(): Work[];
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
}

/**
 * How the end of a process, a take-up and the end of a child's own run end the work they ran,
 * for `AgentWork`: with no record of how (`endBy`), at a child's own last reply where that ended
 * its run (`endWithReply`), and the work a child's run end reaps (`reapAt`, `reapedAt`).
 */
export class WorkEndings {
  readonly #host: EndingsHost;

  constructor(host: EndingsHost) {
    this.#host = host;
  }

  /**
   * Ends `work` `incomplete` with no record of how, as the end of a process at `at` that ran it
   * ends it (`by`), and no record of that process, nor an undated one, runs it again (`goneAt`): a
   * take-up as it ends work whose newest record is dated `newest` (`ProcessEnds.takenUpEnd`); a
   * child's process or the session's recorded exit at that end; the session's process with no exit
   * at no known time. The work keeps the time of its own newest record: a record of its own end
   * dated after it is no older news than any of these ends, since the work may have ended first,
   * and an exit read later moves a take-up's end to the first exit after it (`AgentWork.lateExit`).
   */
  endBy(
    work: Work,
    by: ProcessBoundary["by"],
    at: number | undefined,
    newest: number | undefined
  ): void {
    const stateAt = work.stateAt;
    const byProcess = by === "child" || by === "exit";
    const endedAt =
      by === "takeUp" ? this.#host.ends.takenUpEnd(newest) : byProcess ? at : undefined;
    this.#host.end(work, "incomplete", endedAt, undefined, false);
    work.stateAt = stateAt;
    work.takenUp = by === "takeUp";
    work.goneAt = at ?? Number.POSITIVE_INFINITY;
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
   *  (`AgentWork.replied`): one with no end where a process's end or a take-up at `goneAt` ends
   *  it, or one such an end already ended with no record of how. Whether it did. */
  endWithReply(work: Work, goneAt?: number): boolean {
    const reply = endingReply(work);
    if (!work.child || reply === undefined) return false;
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
