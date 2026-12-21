import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
  agentStreamSubagentPinned,
  agentStreamSubagentToEvict,
} from "@legion/contracts/agent-stream-tools";
import { CallsWork, runningIn } from "./agent-work-calls";
import { WorkEndings } from "./agent-work-endings";
import {
  type AgentWorkOwned,
  type AgentWorkServed,
  type ProcessBoundary,
  ProcessEnds,
} from "./agent-work-ends";
import { OmittedByScope, RememberedWork, readableScopes } from "./agent-work-remembered";
import {
  type AgentWorkEnd,
  type AgentWorkState,
  ends,
  keepLater,
  older,
  openCount,
  ownEnd,
  ownedEnd,
  stateOf,
  type Work,
} from "./agent-work-state";

export type { AgentWorkOwned, AgentWorkServed } from "./agent-work-ends";
export type { AgentWorkEnd, AgentWorkState } from "./agent-work-state";

/** The status a call's result goes out with, and its end where it has a known one. */
export interface AgentWorkResult {
  readonly status: AgentStreamToolStatus;
  readonly endedAt?: number;
}

/** A child the session's frame lists, with what the adapter keeps of it (`facts`): `toolCallId`
 *  is the call that started it, whichever call a resume made its run the work of, and its state
 *  and times are those of its newest run (`AgentWorkState`). */
export interface AgentWorkChild<T> extends AgentWorkState {
  readonly id: string;
  readonly toolCallId: string;
  readonly facts: T;
}

export interface AgentWorkOptions<T> {
  /** The most children kept, which a `subagents` frame lists. */
  readonly limit?: number;
  /** Lets go of what the adapter holds for a child the module forgets: past `limit`
   *  (`pastLimit`), or with the records of a file that moved to another branch. */
  readonly forget?: (id: string, facts: T, pastLimit: boolean) => void;
  /** Names, once for each event, every call whose `callStatus` or end (`callEndedAt`) that event
   *  changed, so the adapter draws exactly those results again. A conversation's `clear` names
   *  none. */
  readonly callsMoved?: (toolCallIds: readonly string[]) => void;
  /** The times the process serving the session served it, read at each use, which tell its own
   *  records from the earlier processes' (`recorded`, `takeUp`). */
  readonly served?: () => AgentWorkServed | undefined;
  /** When the session's newest turn started, as the adapter's `subagents` frame reads it, read at
   *  each use: an ended child the module forgot leaves the count of those the frame still pins
   *  (`omitted`) at the next turn, as a kept one leaves the frame. Undefined before the session's
   *  first turn. */
  readonly turnStartedAt: () => number | undefined;
  /** Whether the adapter's `subagents` frame pins the ended child `id` after the session's first
   *  turn, the frame's own test, so a child the module forgot leaves the count as a kept one would
   *  leave the frame; by default, where its end has no known time or that turn took it
   *  (`agentStreamSubagentPinned`). The frame's answer for a child changes only with the turn
   *  (`turnStartedAt`) or the child. */
  readonly pinned?: (
    id: string,
    child: { readonly endedAt?: number | undefined; readonly state: AgentStreamSubagentState }
  ) => boolean;
}

/**
 * The state of one session's work, derived in this one place from the lifecycle events its
 * runtime's adapter reads from the runtime's records. Work is anything that can outlive its call's
 * result: a subagent (a child), or background work that is no child (a job), such as Oh My Pi's
 * async job, Claude Code's `Bash` with `run_in_background` and `Monitor`, or Codex's
 * `exec_command` that yields. An adapter says only which record means which event; every state
 * below is derived here.
 *
 * Each event may carry the time its record was written (`at`). An event dated before the one that
 * last named a piece of work's state is older news and changes nothing, since an adapter reads its
 * runtime's records from more than one file, in no fixed order.
 *
 * The children kept are those a `subagents` frame lists, at most `limit`, in the order the module
 * first heard of each. Past it, the module forgets the child `agentStreamSubagentToEvict` picks
 * and remembers its id, so a later record that names it neither makes it again nor counts it
 * again. A child forgotten while it runs counts apart (`runningOmitted`) until an event ends it or
 * the process ends, and one that ended counts among those the frame still pins (`omitted`) until
 * the turn after the one that took its end starts, as a kept child stays in the frame. The module
 * remembers only the newest `REMEMBERED` forgotten children and jobs, those that ended first, so
 * work whose id it no longer remembers keeps its call in progress until the process ends.
 *
 * Work a subagent's own records start belongs to that subagent's scope: the ids of the children
 * whose own records hold those records, root first, that subagent last; the session's own work
 * has none. So one module holds every child of a session at any depth, in one order and with one
 * count of those left out, while the end of a subagent's process (`processGone`), a take-up that
 * finds it no work of the process serving the session (`takeUp`) and a move of its records to
 * another branch (`clear`) reach the work of its scope and no other.
 */
export class AgentWork<T> {
  readonly #kept = new Map<string, { readonly work: Work; readonly facts: T }>();
  readonly #remembered = new RememberedWork((work) => this.#released(work));
  /** The work each call started, and the calls the current event changed. */
  readonly #calls = new CallsWork();
  readonly #limit: number;
  readonly #forget: AgentWorkOptions<T>["forget"];
  readonly #callsMoved: AgentWorkOptions<T>["callsMoved"];
  #omitted = 0;
  #runningOmitted = 0;
  /** When the processes that ran the work ended (`processGone`, `takeUp`). */
  readonly #ends: ProcessEnds;
  /** How those ends, and a child's own run end, end the work they ran, and how a later read moves
   *  the ends a take-up or an exit gave. */
  readonly #endings: WorkEndings;
  /** Of the children forgotten, how many each subagent's own records started. */
  readonly #scopeOmitted = new OmittedByScope(() => readableScopes(this.#kept.values()));
  #revision = 0;
  /** `openScopes` as worked out at `revision`, so a pass that finds the work unchanged walks none
   *  of it. */
  #openScopes: { readonly revision: number; readonly scopes: ReadonlySet<string> } | undefined;
  readonly #turnStartedAt: () => number | undefined;
  readonly #pinned: AgentWorkOptions<T>["pinned"];
  /** `omitted` as worked out at `revision` for a turn that started at `turnStartedAt`. */
  #pinnedOmitted:
    | { readonly revision: number; readonly turnStartedAt: number; readonly count: number }
    | undefined;

  constructor(options: AgentWorkOptions<T>) {
    this.#limit = options.limit ?? AGENT_STREAM_TOOL_LIMITS.subagents;
    this.#forget = options.forget;
    this.#callsMoved = options.callsMoved;
    this.#turnStartedAt = options.turnStartedAt;
    this.#pinned = options.pinned;
    this.#ends = new ProcessEnds(
      options.served ?? (() => undefined),
      (id) => this.#work(id)?.toolCallId,
      () => readableScopes(this.#kept.values())
    );
    this.#endings = new WorkEndings({
      end: (work, end, at, message, recorded) => this.#end(work, end, at, message, recorded),
      ends: this.#ends,
      known: () => this.#known(),
      moveEnd: (work, at) => this.#moveEnd(work, at),
      openScopes: () => this.openScopes(),
      work: (id) => this.#work(id),
    });
  }

  /**
   * The child `id`, which the call `toolCallId` started: the facts kept of it, else `make()`'s,
   * kept as the newest child. A new child runs from `start.at`, or waits as `pending` where
   * `start` says so, a state no record of it running is older news than, since a runtime can write
   * a child's first own record before the one of the call that started it. A record that says it
   * runs but not since when (`start.startKnown` false), as its parent's does, dates its state and
   * gives it no start. One whose start is dated at or before the newest dated end of the process
   * is a record of that process read after its end, so it ends at once as that end ended its work
   * (`processGone`). `start.scope` is the scope of the records that start it, the session's own
   * where none. Undefined for a child the module forgot, now or before, and for the id of a job.
   */
  child(
    id: string,
    toolCallId: string,
    make: () => T,
    start: {
      readonly at?: number;
      readonly state?: "pending" | "running";
      readonly scope?: readonly string[];
      readonly startKnown?: boolean;
    } = {}
  ): T | undefined {
    const known = this.#kept.get(id);
    if (known !== undefined || this.#remembered.get(id) !== undefined) return known?.facts;
    const state = start.state ?? "running";
    const work: Work = {
      apart: false,
      child: true,
      endedAt: undefined,
      goneAt: undefined,
      recorded: false,
      id,
      message: undefined,
      owner: undefined,
      namedAt: start.at,
      scope: start.scope ?? [],
      startedAt: state === "running" && start.startKnown !== false ? start.at : undefined,
      state,
      stateAt: state === "running" ? start.at : undefined,
      toolCallId,
      startedBy: toolCallId,
    };
    const facts = make();
    this.#add(work);
    this.#kept.set(id, { facts, work });
    this.#endings.endIfGone(work, start.at);
    this.#forgetPastLimit();
    this.#report();
    return this.#kept.get(id)?.facts;
  }

  /**
   * The child or job `id` runs, from `at`: a pending child starts, and one that had ended works
   * again (it waits on work of its own, or its records go on past its end), so its end and the
   * message of its end are gone. Work the process's end ended runs again only by a record dated
   * after that end, since a record of the ended process may be read after it, from another file;
   * a record dated before it still gives the work the start it had, and where it is newer than the
   * end a record gave the work, the work ran on when that process ended, so that end ends it as
   * it ends work with no end (`WorkEndings.endBy`). A child whose own session's first record was
   * read starts when that record was written (`opened`), and a record that says it runs but not
   * since when (`startKnown` false) gives it no other start. A run that ended and goes on as the
   * same run (`sameRun`), as a runtime's reminder inside the run does, is no later run, so it
   * keeps whether the child ran again. Whether its state changed.
   */
  running(
    id: string,
    at?: number,
    options: { readonly startKnown?: boolean; readonly sameRun?: boolean } = {}
  ): boolean {
    const work = this.#work(id);
    if (work === undefined || older(work, at)) return false;
    const start = work.openedAt ?? (options.startKnown === false ? undefined : at);
    const boundary = this.#ends.boundary(work);
    const gone = work.goneAt ?? boundary?.at;
    if (gone !== undefined && (at === undefined ? work.goneAt !== undefined : at <= gone)) {
      work.startedAt ??= start;
      if (!work.recorded || at === undefined || at <= (work.stateAt ?? Number.NEGATIVE_INFINITY)) {
        return false;
      }
      work.stateAt = at;
      work.endedAt = undefined;
      const by = boundary?.at === gone ? boundary.by : "session";
      this.#endings.endBy(work, by, Number.isFinite(gone) ? gone : undefined, at);
      this.#report();
      return true;
    }
    work.stateAt = at ?? work.stateAt;
    if (work.state === "running") return false;
    if (agentStreamSubagentEnded(work.state) && options.sameRun !== true) work.again = true;
    work.startedAt ??= start;
    work.endedAt = undefined;
    work.message = undefined;
    work.goneAt = undefined;
    this.#become(work, "running");
    this.#report();
    return true;
  }

  /**
   * Background work `id` that is no child, which the call `toolCallId` started at `at`. An `owner`
   * is the child whose own call started it: that child's end ends it too. One whose owner has
   * already ended, at or after its start, ends at once as the owner's end ends it (`#endOwned`),
   * and so does one started at or before the newest dated end of the process, as that end ended
   * its work. `start.scope` is as `child`'s. A runtime gives the id of a live job to no other job,
   * but can give the id of an ended job to a later one, as one that numbers its jobs anew in each
   * process does. So where the module knows the id for a job another call started, a job started
   * after that one takes the id, and every later record naming the id reads the new one: the known
   * one, ended or not, ended first, so one with no end ends `incomplete` with no record of how, at
   * its newest record, or as a take-up ends it where it started before the current serving of the
   * process serving the session (`WorkEndings.endBy`), and it is let go of by id, its counts
   * staying with its call. A job started before the known one, an earlier process's read late, is
   * kept apart under its call, which only a record dated before the new one's start reaches
   * (`ended`). Whether it is new: false for an id the module knows otherwise.
   */
  jobStarted(
    id: string,
    toolCallId: string,
    start: {
      readonly owner?: string;
      readonly at?: number;
      readonly scope?: readonly string[];
    } = {}
  ): boolean {
    const known = this.#work(id);
    let apart = false;
    if (known !== undefined) {
      if (known.child || known.toolCallId === toolCallId) return false;
      if (start.at !== undefined && known.startedAt !== undefined && start.at < known.startedAt) {
        if (this.#remembered.keepsApart(id, toolCallId)) return false;
        apart = true;
      } else {
        if (!agentStreamSubagentEnded(known.state)) {
          const by = this.#ends.ranBefore(known) ? "takeUp" : "replaced";
          this.#endings.endBy(known, by, known.stateAt, known.stateAt);
        }
        if (!known.recorded) this.#endings.replaced(known);
        this.#remembered.letGo(known);
      }
    }
    const { at, owner } = start;
    const work: Work = {
      apart,
      child: false,
      endedAt: undefined,
      goneAt: undefined,
      recorded: false,
      id,
      message: undefined,
      owner,
      namedAt: at,
      scope: start.scope ?? [],
      startedAt: at,
      state: "running",
      stateAt: at,
      toolCallId,
      startedBy: toolCallId,
    };
    this.#add(work);
    this.#remembered.remember(work);
    this.#endings.endIfGone(work, at);
    const parent = owner === undefined ? undefined : this.#work(owner);
    if (
      work.state === "running" &&
      parent?.child === true &&
      agentStreamSubagentEnded(parent.state) &&
      (at === undefined || parent.endedAt === undefined || at <= parent.endedAt)
    ) {
      this.#endOwnedJob(work, ownedEnd(parent.state), parent.endedAt, parent.recorded);
    }
    this.#report();
    return true;
  }

  /**
   * The child or job `id` ended at `at` as `end.state` says, with `end.message`; a child's run
   * ends at its own last reply that ended a turn where that reply lies in the run (`ownEnd`), so
   * every source of its end gives one time. A child's end ends each job it owns that has no end,
   * or none on record, with the same end, but a failed child's as `incomplete` with no record of
   * how the job went, whenever that job started. An end is final, but for an `incomplete` one no
   * record says (the process's end, a failed child's), which a recorded end replaces; a stop this
   * event records is final. The end of the run a child's `task` call began that replaces such an
   * end reaps the work below it that end ended, at its own time. `end.ran` says a run of the child
   * started, which an end of its own then tells of (`ends`). Whether it ended: false for an id the
   * module does not know, older news, and work that has ended already.
   */
  ended(
    id: string,
    end: {
      readonly state: AgentWorkEnd;
      readonly message?: string;
      readonly at?: number;
      readonly ran?: boolean;
    }
  ): boolean {
    const work = this.#endedWork(id, end.at);
    if (work === undefined) return false;
    if (!ends(work, end.state, end.ran)) {
      keepLater(work, end.state, end.message, end.at);
      return false;
    }
    const boundary =
      work.child && work.state === "incomplete" && !work.recorded ? work.goneAt : undefined;
    const at = ownEnd(work, end.at);
    this.#end(work, end.state, at, end.message, true);
    if (work.child) this.#endOwned(id, end.state, at);
    if (boundary !== undefined && work.again !== true) this.#endings.reapedAt(id, boundary, at);
    this.#report();
    return true;
  }

  /** The child `id`'s reply at `at` paused its run on work of its own, as its own session's
   *  records show: that reply ended no run, so no end of the run is dated by it (`ownEnd`). */
  paused(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child === true) work.paused = Math.max(work.paused ?? at, at);
  }

  /**
   * The child `id`, whose run an event of its own process ended `completed` or `failed`, ended as
   * `end`, as its runtime judged after that run's last reply, which a later record gives: its end
   * keeps its time and message. Whether it changed.
   */
  endJudged(id: string, end: "failed" | "incomplete", at: number | undefined): boolean {
    const work = this.#work(id);
    const judged = work?.state === "completed" || work?.state === "failed";
    if (work === undefined || !judged || work.state === end || !work.child || older(work, at)) {
      return false;
    }
    this.#end(work, end, work.endedAt, work.message, true);
    this.#report();
    return true;
  }

  /** A record of the child `id`'s own, dated `at`, read after it ended or while it runs: its start
   *  where nothing gave one, the time its session's first record was written where that was read
   *  (`opened`), and an end no record gave, a process's, which moves to the newest such record
   *  with its call's end (`#moveEnd`), since the child ran until then. */
  dated(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    const ended = agentStreamSubagentEnded(work.state);
    const start = work.startedAt === undefined;
    const end = ended && !work.recorded && work.endedAt !== undefined && at > work.endedAt;
    if (!start && !end) return;
    if (start) work.startedAt = work.openedAt ?? at;
    if (end) this.#moveEnd(work, at);
    else this.#revision += 1;
    this.#report();
  }

  /** A later run of the child `id` started at `at`, as the events of the process serving the
   *  session gave it, where its records read that run as part of the run before, which left no
   *  record of its end: the child's start is `at`, its state and end as they are. Whether it
   *  moved. */
  laterStart(id: string, at: number): boolean {
    const work = this.#work(id);
    if (work?.child !== true || work.startedAt === undefined || work.startedAt >= at) return false;
    if (work.endedAt !== undefined && work.endedAt < at) return false;
    work.startedAt = at;
    work.again = true;
    this.#takeLaterCancel(work, at);
    this.#revision += 1;
    this.#report();
    return true;
  }

  /**
   * The child `id`'s own session's last record is `reply`, a reply that ended a turn at `reply.at`
   * with `reply.state`, or no such reply (`undefined`). A run that ended leaves that reply as its
   * last record, its `agent_end` writing none, so where the end of a process or a take-up ended
   * the child with no record of how, its run ended at that reply as it stopped, and an end a later
   * record of the run gave, its job's or its call's result, takes that reply's time (`ownEnd`); a
   * later record of its own takes the reply's place. How an end its own events or records gave
   * says the run went stays.
   */
  replied(
    id: string,
    reply: { readonly at: number; readonly state: AgentWorkEnd } | undefined
  ): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    work.lastReply = reply;
    if (this.#endings.endWithReply(work)) {
      this.#report();
      return;
    }
    const at = work.recorded ? ownEnd(work, work.endedAt) : work.endedAt;
    if (at === work.endedAt) return;
    const before = work.endedAt;
    this.#moveEnd(work, at);
    // The run's own end reaps the work below the child, which the later record's time ended.
    if (before !== undefined && work.again !== true) this.#endings.reapedAt(id, before, at);
    this.#report();
  }

  /**
   * The child `id`'s own session's first record was written at `at`, as the session was made for
   * its first run: that run started then. A child that runs takes it as its start, in place of one
   * an event's arrival gave it; one that waits as `pending` takes it once it runs (`running`,
   * `restarted`); one that ran again since (`ranAgain`) keeps the start of that later run. Whether
   * its start moved.
   */
  opened(id: string, at: number): boolean {
    const work = this.#work(id);
    if (work?.child !== true || work.again === true) return false;
    work.openedAt = at;
    if (work.state === "pending" || work.startedAt === at) return false;
    work.startedAt = at;
    this.#revision += 1;
    this.#report();
    return true;
  }

  /**
   * Whether `id` names a child this session started, kept or forgotten, as a call that acts on a
   * child without starting it names one (Codex's `send_message_to_thread` and `wait_threads`). A
   * link drives no status: a call that only links children started no work, so its own result
   * decides its status (`callStatus`).
   */
  linked(id: string): boolean {
    return this.#kept.has(id) || this.#remembered.get(id)?.child === true;
  }

  /**
   * The call `toolCallId` sends the ended child `id` a message that runs it again, from `at`, as
   * Claude Code's `SendMessage` resumes a finished background agent: the child's next run is that
   * call's work, and its start is `at`, the start of that run. The call that ran it before keeps
   * the end that run had, and the child runs under the new call by `running`'s rules, so a record
   * of an ended process does not run it. Whether it moved: false for an id that is no child the
   * module knows, a child with no end, one the call already runs, older news, and a child whose
   * one end is a process's that came before any record said it ran: no run of it had an end for
   * the call before to keep, so a later record of that run still reaches that call (`ends`).
   */
  resumed(id: string, toolCallId: string, at?: number): boolean {
    const work = this.#work(id);
    if (
      work?.child !== true ||
      work.toolCallId === toolCallId ||
      !agentStreamSubagentEnded(work.state) ||
      older(work, at) ||
      (work.state === "incomplete" &&
        !work.recorded &&
        work.startedAt === undefined &&
        work.openedAt === undefined)
    ) {
      return false;
    }
    this.#calls.handedOver(work.toolCallId);
    work.toolCallId = toolCallId;
    work.startedAt = at;
    this.#add(work);
    this.running(id, at);
    this.#report();
    return true;
  }

  /**
   * The session's process ended at `at`, or with `scope` the process of the child `scope` whose
   * own file recorded it: every child and job with no end that the process ran, kept or
   * forgotten, its id remembered or not, ends `incomplete` then, the latest it ran, and no later
   * record dated at or before `at`, nor an undated one, runs it again (`running`); with no `at`,
   * none does, and it ends at no known time. Work a later record dated at or before `at` starts
   * ends at once (`child`, `jobStarted`). A child's process ran the child itself, with its run
   * still open where its own events gave it no end, and the work its own file records and that of
   * every file below it (`scope` of `child` and `jobStarted`), and nothing else: each ends at
   * `at`, as a child's process that ended ran its work until then, the child itself where that end
   * is no older news than its state. Whether any had no end.
   */
  processGone(at?: number, scope?: string): boolean {
    if (scope === undefined) {
      if (at !== undefined) this.#ends.sessionGone(at);
      const changed = this.#endRan("session", at, () => true);
      this.#report();
      return changed;
    }
    const changed = this.#childProcessGone(scope, at);
    this.#report();
    return changed;
  }

  /**
   * The host took the session up at `at`, listing the work it runs for the session (`present`).
   * Each child or job with no end that the list leaves out and that is no work of the process
   * serving the session (`owned`, asked of its scope and own id and of the session's call its
   * work hangs under) ran in a process that has ended, so it ends `incomplete` with no record of
   * how: work of an earlier serving of the serving process when that serving ended, and any other
   * work at its newest record the module holds or at the newest record of the processes before it
   * (`recorded`), whichever is later, since it ran until that process ended, a child waiting on
   * work of its own too; a later record of a child's own moves that end (`dated`). So does all the
   * work its child's own file and those below it record, but for what the take-up leaves. Work of
   * that kind a later read of a file adds ends at once, by the same rule, where the record that
   * names it is dated at or before `at`, the take-up's time bounding what that process wrote;
   * nothing the serving process saw start is ended by the take-up, whatever its list leaves out
   * and though it ends a child above it.
   */
  takeUp(present: readonly string[], at: number, owned: AgentWorkOwned): void {
    this.#ends.takeUp(present, at, owned);
    const gone = this.#known().filter(
      (work) => !agentStreamSubagentEnded(work.state) && !this.#ends.keptBy(work)
    );
    const ran = new Set(gone);
    const children = new Set(gone.filter((work) => work.child).map((work) => work.id));
    this.#endRan(
      "takeUp",
      at,
      (path, work) =>
        work === undefined ? path.some((scope) => children.has(scope)) : ran.has(work),
      [...children]
    );
    this.#report();
  }

  /**
   * A record dated `at` of one of the session's files, the child `child`'s own where it names one,
   * was read. One in no serving of the process serving the session, of no child it ran then
   * (`AgentWorkOptions.served`), is a record of a process before it, which ran until then: where
   * it is newer than any read before of its stretch of time, it moves on the end a take-up gave
   * each piece of work of that stretch or a later one, never back. Any other moves nothing.
   */
  recorded(at: number, child?: string): void {
    if (!this.#ends.recordRead(at, child)) return;
    const moved = this.#endings.moveTakenUpEnds((work) => this.#endings.takenUpEnd(work));
    if (moved) this.#report();
  }

  /**
   * The session's process recorded its exit at `at`, read in the order of its records: as
   * `processGone` ends what it ran, each child and job with no end ends then, and so does the work
   * a take-up ended at an earlier record, as where that exit comes after another process took the
   * session up, but an end an earlier exit holds stays. Work a take-up ended at a later record,
   * before this exit was read, ends at it where it is the first exit after the work's own newest
   * record (`ProcessEnds.takenUpEnd`). Whether any work moved.
   */
  processExited(at: number): boolean {
    this.#ends.sessionGone(at, true);
    const moved = this.#endings.moveTakenUpEnds((work) =>
      this.#ends.isExit(work.endedAt) ? undefined : at
    );
    const first = this.#endings.moveToFirstExit(at);
    const changed = this.#endRan("exit", at, () => true);
    this.#report();
    return changed || moved || first;
  }

  /**
   * A process before the one serving the session recorded its exit at `at` where the records are
   * not read along, as the release keeps an exit that process wrote after another took the session
   * up. That exit, not a newer record, is the newest record of its stretch of time (`recorded`), so
   * it moves on the end a take-up gave its work; and each child and job with no end, started at or
   * before `at`, that the serving process did not see start (`owned`) ends then, as an exit ends
   * it. Work the serving process saw start runs on, though it started before that exit.
   */
  lateExit(at: number, owned: AgentWorkOwned): void {
    const raised = this.#ends.exitRead(at);
    this.#endRan(
      "exit",
      at,
      (_scope, work) =>
        work !== undefined &&
        (work.startedAt ?? work.namedAt ?? Number.POSITIVE_INFINITY) <= at &&
        !this.#ends.owns(work, owned)
    );
    if (raised) this.#endings.moveTakenUpEnds((work) => this.#endings.takenUpEnd(work));
    this.#endings.moveToFirstExit(at);
    this.#report();
  }

  /** Dates the end of `work` `at`, its call's end with it, and lists that call again, whose
   *  status may stay as it was, so a viewer draws its result with the new end. */
  #moveEnd(work: Work, at: number | undefined): void {
    this.#calls.touch(work.toolCallId);
    work.endedAt = at;
    this.#calls.get(work.toolCallId)?.ends.set(work.id, at);
    this.#calls.relist(work.toolCallId);
    this.#revision += 1;
  }

  /**
   * The host cancelled every job the session's own calls started at `at`, as a move to another
   * session does: each such job that is no child ends `incomplete` with no record of how, as the
   * cancel ends it (`WorkEndings.endBy`), so an end of its own replaces that end and no record
   * dated at or before the cancel, nor an undated one, runs it again; and each such child that
   * has no end is cut there as the end of its process ends it (`processGone`), with all the work
   * its own records started, so an end of its own replaces that end and a later cut, take-up or
   * exit does not. The job of a later run, a wake's, is one of the run alone: the cancel ends that
   * run as it ends a job, and the child's process, with the work it started, runs on
   * (`task/executor.ts:3553-3582`).
   */
  jobsCancelled(at: number): void {
    const cut: string[] = [];
    for (const work of this.#known()) {
      if (work.scope.length > 0 || agentStreamSubagentEnded(work.state)) continue;
      if (work.child && work.again !== true) cut.push(work.id);
      else this.#endings.endBy(work, "cancel", at, undefined);
    }
    for (const id of cut) this.#childProcessGone(id, at);
    this.#report();
  }

  /** The host cancelled the job of a later run of the child `id`, a wake's, at `at`, as a
   *  take-up's list says: that run ends as `jobsCancelled` ends it, once a record of its start is
   *  read where none was yet (`restarted`), and the work the child started runs on. */
  laterRunCancelled(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    if (work.again !== true) work.laterCancel = at;
    else if (!agentStreamSubagentEnded(work.state))
      this.#endings.endBy(work, "cancel", at, undefined);
    this.#report();
  }

  /**
   * The child `id` starts a run at `at`, as an event or a record of the process running it says,
   * a later run after its end included: its start is `at`, but for the run its call began, which
   * started when its own session's first record was written where that was read (`opened`),
   * before this event or after it. Its end and its end's message are gone, and no end of a
   * process before keeps it ended, but an end dated after `at` that came too early for it
   * (`ended`) ends that run, and so does the host's cancel of its job read before it
   * (`laterRunCancelled`). A run started at or before the end of a process that has ended ends
   * at once, as `jobStarted`'s does. Whether it was known.
   */
  restarted(id: string, at: number): boolean {
    const work = this.#work(id);
    if (work === undefined) return false;
    if (agentStreamSubagentEnded(work.state)) work.again = true;
    work.startedAt = work.again === true ? at : (work.openedAt ?? at);
    work.endedAt = undefined;
    work.message = undefined;
    work.goneAt = undefined;
    work.stateAt = at;
    const later = work.later;
    work.later = undefined;
    if (later !== undefined && later.at > at) {
      this.#end(work, later.state, later.at, later.message, true);
    } else {
      if (work.state === "running") this.#revision += 1;
      else this.#become(work, "running");
      this.#endings.endIfGone(work, at);
    }
    if (work.again === true) this.#takeLaterCancel(work, at);
    this.#report();
    return true;
  }

  /** Ends the later run of `work` that started at `at` at the host's cancel of its job, read
   *  before that run was (`laterRunCancelled`), where that cancel came at or after `at`. */
  #takeLaterCancel(work: Work, at: number): void {
    const cancel = work.laterCancel;
    delete work.laterCancel;
    if (cancel !== undefined && cancel >= at && !agentStreamSubagentEnded(work.state)) {
      this.#endings.endBy(work, "cancel", cancel, undefined);
    }
  }

  /**
   * Forgets all work, as a conversation's clear does; whether it held any. The records read of
   * each process before the serving one stay (`recorded`). With `scope`, forgets
   * only the work the child `scope`'s own file and those below it record, as a move of that file
   * to another branch does, and the children of it the module forgot past its limit with their
   * counts (`omitted`, `runningOmitted`); the ends of processes stay, so no record of an ended
   * process read again runs its work.
   */
  clear(scope?: string): boolean {
    if (scope !== undefined) return this.#clearScope(scope);
    const held = this.#calls.size > 0 || this.#omitted > 0;
    this.#revision += 1;
    this.#kept.clear();
    this.#remembered.clear();
    this.#calls.clear();
    this.#omitted = 0;
    this.#runningOmitted = 0;
    this.#ends.clear();
    this.#endings.clear();
    this.#scopeOmitted.clear();
    return held;
  }

  /**
   * The status of the call `toolCallId` by the work it started, children kept and forgotten and
   * jobs: `in_progress` while one has no end, else `failed` where one failed, else `incomplete`
   * where one ended with no record of how, else `completed`. Undefined for a call that started no
   * work (one that only links children included), whose own result decides its status.
   */
  callStatus(toolCallId: string): AgentStreamToolStatus | undefined {
    return this.#calls.status(toolCallId);
  }

  /** When the work the call `toolCallId` started ended, once all of it has: the newest end of it
   *  under that call. Undefined while some runs, where one of its ends has no known time, and for
   *  a call that started no work. */
  callEndedAt(toolCallId: string): number | undefined {
    return this.#calls.endedAt(toolCallId);
  }

  /**
   * The status and end the result of the call `toolCallId` goes out with: where the call started
   * work, that work's (`callStatus`, `callEndedAt`), since the work can outlive the call's own
   * record; else `own`, what that record says.
   */
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    const status = this.callStatus(toolCallId);
    if (status === undefined) return own;
    const endedAt = this.callEndedAt(toolCallId);
    return endedAt === undefined ? { status } : { endedAt, status };
  }

  /** What the events say of the child or job `id` now; undefined for an id the module does not
   *  know. */
  state(id: string): AgentWorkState | undefined {
    const work = this.#work(id);
    return work === undefined ? undefined : stateOf(work);
  }

  /** The facts kept of the child `id`; undefined for one the module does not keep. */
  facts(id: string): T | undefined {
    return this.#kept.get(id)?.facts;
  }

  /** Whether the child `id` runs, or last ran, a run that started after an end (`restarted`), a
   *  later run rather than the one its call began. */
  ranAgain(id: string): boolean {
    return this.#work(id)?.again === true;
  }

  /** The children kept, in the order the module first heard of each, with their facts, the state
   *  and times of their newest run and the call that started each, for the `subagents` frame. */
  children(): AgentWorkChild<T>[] {
    return Array.from(this.#kept.values(), ({ facts, work }) => ({
      ...stateOf(work),
      facts,
      id: work.id,
      toolCallId: work.startedBy,
    }));
  }

  /** The ids of the children and jobs with no end that the module knows by id, the children kept
   *  first, each in the order the module first heard of it. */
  open(): string[] {
    return this.#known()
      .filter((work) => !work.apart && !agentStreamSubagentEnded(work.state))
      .map((work) => work.id);
  }

  /** The ids of the children whose own records, or those of a file below theirs, started work
   *  that has no end: the children whose files can still record the end of such work. */
  openScopes(): ReadonlySet<string> {
    if (this.#openScopes?.revision === this.#revision) return this.#openScopes.scopes;
    const open = new Set<string>();
    for (const work of this.#known()) {
      if (!agentStreamSubagentEnded(work.state)) for (const id of work.scope) open.add(id);
    }
    for (const call of this.#calls.values()) {
      if (runningIn(call) > 0) for (const id of call.scope) open.add(id);
    }
    this.#openScopes = { revision: this.#revision, scopes: open };
    return open;
  }

  /** Moves on whenever a child or job starts, changes its state or is let go of, so an adapter can
   *  act on the work only when it changed. */
  get revision(): number {
    return this.#revision;
  }

  /**
   * How many children the module forgot past its limit that a `subagents` frame still pins: each
   * with no end, and each ended one the frame's own test pins (`AgentWorkOptions.pinned`), every
   * one of them before the session's first turn. A child the module let go of by id after its end,
   * the oldest ended one it remembered, counts only before that first turn, since its end is no
   * longer known.
   */
  get omitted(): number {
    const turnStartedAt = this.#turnStartedAt();
    if (turnStartedAt === undefined) return this.#omitted;
    const known = this.#pinnedOmitted;
    if (known?.revision === this.#revision && known.turnStartedAt === turnStartedAt) {
      return known.count;
    }
    let count = this.#runningOmitted;
    for (const work of this.#remembered.values()) {
      if (!work.child || !agentStreamSubagentEnded(work.state)) continue;
      const pinned =
        this.#pinned?.(work.id, work) ?? agentStreamSubagentPinned(work, turnStartedAt);
      if (pinned) count += 1;
    }
    this.#pinnedOmitted = { count, revision: this.#revision, turnStartedAt };
    return count;
  }

  /** How many of the children forgotten have no end. */
  get runningOmitted(): number {
    return this.#runningOmitted;
  }

  #work(id: string): Work | undefined {
    return this.#kept.get(id)?.work ?? this.#remembered.get(id);
  }

  /** Every child and job the module knows, kept first, those kept apart last. */
  #known(): Work[] {
    return [...Array.from(this.#kept.values(), ({ work }) => work), ...this.#remembered.values()];
  }

  /** Ends what a process that ended at `at` ran (`WorkEndings.endRan`), and the work of each call
   *  the module no longer knows by id whose scope `ran` names. Whether any of it had no end. */
  #endRan(
    by: ProcessBoundary["by"],
    at: number | undefined,
    ran: (scope: readonly string[], work?: Work) => boolean,
    scopes?: readonly string[]
  ): boolean {
    const changed = this.#endings.endRan(by, at, ran, scopes);
    return this.#endForgotten(ran) || changed;
  }

  /** Ends what the process of the child `id` ran, that process having ended at `at`
   *  (`WorkEndings.childProcessGone`), and the work of each call the module no longer knows by id
   *  whose scope holds `id`. Whether any of it had no end. */
  #childProcessGone(id: string, at: number | undefined): boolean {
    const changed = this.#endings.childProcessGone(id, at);
    return this.#endForgotten((scope) => scope.includes(id)) || changed;
  }

  /** Ends the work of each call the module no longer knows by id whose scope `ran` names. Whether
   *  any of it had no end. */
  #endForgotten(ran: (scope: readonly string[]) => boolean): boolean {
    let changed = false;
    for (const [toolCallId, call] of this.#calls.entries()) {
      if (!ran(call.scope)) continue;
      if (runningIn(call) > 0) {
        this.#calls.touch(toolCallId);
        this.#calls.endForgotten(call);
        this.#revision += 1;
        changed = true;
      }
      this.#runningOmitted -= call.forgottenRunning;
      call.forgottenRunning = 0;
    }
    return changed;
  }

  /** Forgets the work the child `scope`'s own file and those below it record (`clear`). */
  #clearScope(scope: string): boolean {
    let held = false;
    this.#revision += 1;
    for (const work of this.#known()) {
      if (!work.scope.includes(scope)) continue;
      held = true;
      this.#calls.touch(work.toolCallId);
      const call = this.#calls.get(work.toolCallId);
      if (call !== undefined && !call.scope.includes(scope)) {
        call.counts[work.state] -= 1;
        call.held -= 1;
        call.ends.delete(work.id);
      }
      const kept = this.#kept.get(work.id);
      if (kept !== undefined) {
        this.#kept.delete(work.id);
        this.#forget?.(work.id, kept.facts, false);
      } else if (work.child) {
        this.#runningOmitted -= openCount(work.state);
      }
      this.#remembered.forget(work);
    }
    for (const [toolCallId, call] of this.#calls.entries()) {
      if (!call.scope.includes(scope)) continue;
      held = true;
      this.#calls.touch(toolCallId);
      this.#runningOmitted -= call.forgottenRunning;
      this.#calls.delete(toolCallId);
    }
    this.#omitted -= this.#scopeOmitted.take(scope);
    this.#report();
    return held;
  }

  /** Names the calls whose status or end the current event changed. */
  #report(): void {
    const moved = this.#calls.takeMoved();
    if (moved.length > 0) this.#callsMoved?.(moved);
  }

  /** Counts new work in its call's (`CallsWork.add`). */
  #add(work: Work): void {
    this.#calls.touch(work.toolCallId);
    this.#calls.add(work);
    this.#revision += 1;
  }

  #become(work: Work, state: AgentStreamSubagentState): void {
    this.#calls.touch(work.toolCallId);
    this.#calls.become(work, state);
    if (work.child && !this.#kept.has(work.id)) {
      this.#runningOmitted += openCount(state) - openCount(work.state);
    }
    work.state = state;
    this.#revision += 1;
  }

  #end(
    work: Work,
    end: AgentWorkEnd,
    at: number | undefined,
    message: string | undefined,
    recorded: boolean
  ): void {
    work.recorded = recorded;
    work.takenUp = false;
    work.endedAt = at ?? work.endedAt;
    work.message = message;
    work.stateAt = at ?? work.stateAt;
    this.#become(work, end);
  }

  /** The work an end of `id` dated `at` reaches: the work that holds the id, else, where the end is
   *  older news for that job, the job kept apart under the id that it may end (`jobStarted`). None
   *  where the end is older news for each. */
  #endedWork(id: string, at: number | undefined): Work | undefined {
    const work = this.#work(id);
    if (work === undefined || !older(work, at)) return work;
    const apart = work.child ? undefined : this.#remembered.apart(id, at);
    return apart === undefined || older(apart, at) ? undefined : apart;
  }

  /** Ends each job the child `id` owns that the child's end, as `state` at `at`, may end, with the
   *  end it gives a job it owns (`ownedEnd`). */
  #endOwned(id: string, state: AgentWorkEnd, at: number | undefined): void {
    const owned = ownedEnd(state);
    for (const job of this.#remembered.owned(id)) {
      if (ends(job, owned)) this.#endOwnedJob(job, owned, at, true);
    }
  }

  /** Ends `job` as its owner's end, at `at`, gives it (`ownedEnd`): `incomplete`, which says
   *  nothing of how it went, as the end of that owner ends the work it ran (`WorkEndings.endBy`),
   *  so no record dated at or before it, nor an undated one, runs it again; else as the owner
   *  ended, recorded where the owner's end is. */
  #endOwnedJob(job: Work, end: AgentWorkEnd, at: number | undefined, recorded: boolean): void {
    if (end === "incomplete") this.#endings.endBy(job, "owner", at, undefined);
    else this.#end(job, end, at, undefined, recorded);
  }

  /** Forgets the children past the limit, each as `agentStreamSubagentToEvict` picks it. */
  #forgetPastLimit(): void {
    while (this.#kept.size > this.#limit) {
      const evicted = agentStreamSubagentToEvict(
        Array.from(this.#kept.values(), (kept) => kept.work)
      );
      const kept = evicted === undefined ? undefined : this.#kept.get(evicted.id);
      if (kept === undefined) break;
      this.#kept.delete(kept.work.id);
      this.#revision += 1;
      this.#omitted += 1;
      this.#scopeOmitted.add(kept.work.scope, 1);
      this.#runningOmitted += openCount(kept.work.state);
      this.#remembered.remember(kept.work);
      this.#forget?.(kept.work.id, kept.facts, true);
    }
  }

  /** Keeps the counts of `work`, which the module lets go of by id, with its call. */
  #released(work: Work): void {
    this.#calls.released(work);
  }
}
