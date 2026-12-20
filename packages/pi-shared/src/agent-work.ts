import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
  agentStreamSubagentToEvict,
} from "@legion/contracts/agent-stream-tools";
import { type AgentWorkOwned, ProcessEnds } from "./agent-work-ends";
import {
  type AgentWorkEnd,
  type AgentWorkState,
  ends,
  keepLater,
  OmittedByScope,
  older,
  openCount,
  ownedEnd,
  REMEMBERED,
  RememberedWork,
  readableScopes,
  stateOf,
  type Work,
} from "./agent-work-remembered";
import { rememberBounded } from "./bounded-set";

export type { AgentWorkOwned } from "./agent-work-ends";
export type { AgentWorkEnd, AgentWorkState } from "./agent-work-remembered";

/** The status a call's result goes out with, and its end where it has a known one. */
export interface AgentWorkResult {
  readonly status: AgentStreamToolStatus;
  readonly endedAt?: number;
}

/** A child the session's frame lists, with what the adapter keeps of it (`facts`). */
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
  /** Names, once for each event, every call whose `callStatus` or listed children
   *  (`listedChildren`) that event changed, so the adapter draws exactly those results again. A
   *  conversation's `clear` names none. */
  readonly callsMoved?: (toolCallIds: readonly string[]) => void;
  /** The session's first take-up, which a reader of the session before this one made: this one
   *  starts from it as from a first take-up of its own (`takeUp`). */
  readonly takenUp?: { readonly at: number; readonly lastAt?: number };
  /** Hears the session's first take-up each time it is made or a record read later moves its
   *  `lastAt` on (`recorded`), so a later reader of the session starts from it (`takenUp`). */
  readonly tookUp?: (at: number, lastAt: number | undefined) => void;
}

/** The work one call started. */
interface CallWork {
  /** The scope of the records that started its work, as its first piece of work gives it. */
  readonly scope: readonly string[];
  /** How many of its children the module forgot past its limit, then let go of by id while they
   *  had no end: counted in `runningOmitted`, and kept here, since a call with work that runs is
   *  never let go of, so the end of their process can take them out again. */
  forgottenRunning: number;
  /** How many of them stand in each state, those whose id the module no longer remembers
   *  included, since only the end of the process can end such work now. */
  readonly counts: Record<AgentStreamSubagentState, number>;
  /** How many of them the module still knows by id. */
  held: number;
  /** The latest end of each piece of its work that ended under it, by id, undefined where that
   *  end has no known time; one that runs again is read only once it ends again. A run a later
   *  call resumed ends under that call, so this keeps the end before it. */
  readonly ends: Map<string, number | undefined>;
  /** Whether work of it that the module no longer knew by id ended with the process, an end with
   *  no known time that no id holds in `ends`. */
  forgottenEnded: boolean;
}

/** The key of the call `toolCallId` that a resume moved the child `id` away from (`#movedAway`). */
function movedKey(toolCallId: string, id: string): string {
  return JSON.stringify([toolCallId, id]);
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
 * again (`omitted`). A child forgotten while it runs counts apart (`runningOmitted`) until an event
 * ends it or the process ends. The module remembers only the newest `REMEMBERED` forgotten
 * children and jobs, those that ended first, so work whose id it no longer remembers keeps its
 * call in progress until the process ends.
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
  /** The work each call started, by the call, in the order the module first heard of each. */
  readonly #calls = new Map<string, CallWork>();
  /** Each call the current event changed the work of, with its status before the event. */
  readonly #touched = new Map<string, AgentStreamToolStatus | undefined>();
  /** Each call the current event moved a child's run away from (`resumed`). */
  readonly #relisted = new Set<string>();
  /** Each call a resume moved a child's run away from, with that child (`movedKey`), the newest
   *  `REMEMBERED`: kept apart from the call's own record, which the module lets go of past its
   *  bound while the call's result can still be drawn. */
  readonly #movedAway = new Set<string>();
  readonly #limit: number;
  readonly #forget: AgentWorkOptions<T>["forget"];
  readonly #callsMoved: AgentWorkOptions<T>["callsMoved"];
  #omitted = 0;
  #runningOmitted = 0;
  /** When the processes that ran the work ended (`processGone`, `takeUp`). */
  readonly #ends: ProcessEnds;
  /** Of `omitted`, how many children each subagent's own records started. */
  readonly #scopeOmitted = new OmittedByScope(() => readableScopes(this.#kept.values()));
  #revision = 0;
  /** `openScopes` as worked out at `revision`, so a pass that finds the work unchanged walks none
   *  of it. */
  #openScopes: { readonly revision: number; readonly scopes: ReadonlySet<string> } | undefined;

  constructor(options: AgentWorkOptions<T> = {}) {
    this.#limit = options.limit ?? AGENT_STREAM_TOOL_LIMITS.subagents;
    this.#forget = options.forget;
    this.#callsMoved = options.callsMoved;
    this.#ends = new ProcessEnds(
      options.takenUp,
      (id) => this.#work(id)?.toolCallId,
      () => readableScopes(this.#kept.values()),
      options.tookUp
    );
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
    };
    const facts = make();
    this.#add(work);
    this.#kept.set(id, { facts, work });
    this.#endIfGone(work, start.at);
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
   * end a record gave the work, the work ran on when that process ended, so it ends `incomplete`
   * with no record of how. A child whose own session's first record was read starts when that
   * record was written (`opened`), and a record that says it runs but not since when
   * (`startKnown` false) gives it no other start. Whether its state changed.
   */
  running(id: string, at?: number, options: { readonly startKnown?: boolean } = {}): boolean {
    const work = this.#work(id);
    if (work === undefined || older(work, at)) return false;
    const start = work.openedAt ?? (options.startKnown === false ? undefined : at);
    const gone = work.goneAt ?? this.#ends.boundary(work)?.at;
    if (gone !== undefined && (at === undefined ? work.goneAt !== undefined : at <= gone)) {
      work.startedAt ??= start;
      if (!work.recorded || at === undefined || at <= (work.stateAt ?? Number.NEGATIVE_INFINITY)) {
        return false;
      }
      work.endedAt = undefined;
      this.#end(work, "incomplete", undefined, undefined, false);
      work.stateAt = at;
      work.goneAt = gone;
      this.#report();
      return true;
    }
    work.stateAt = at ?? work.stateAt;
    if (work.state === "running") return false;
    if (agentStreamSubagentEnded(work.state)) work.again = true;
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
   * already ended, at or after its start, ends at once as the owner's end ends it, and so does one
   * started at or before the newest dated end of the process, as that end ended its work.
   * `start.scope` is as `child`'s. A runtime gives the id of a live job to no other job, but can
   * give the id of an ended job to a later one, as one that numbers its jobs anew in each process
   * does. So where the module knows the id for a job another call started, a job started after
   * that one takes the id, and every later record naming the id reads the new one: the known one,
   * ended or not, ended first, so one with no end ends `incomplete` with no record of how, at its
   * newest record, or as a take-up ends it where it started at or before the session's first
   * take-up, and it is let go of by id, its counts staying with its call. A job started before
   * the known one, an earlier process's read late, is kept apart under its call, which only a
   * record dated before the new one's start reaches (`ended`). Whether it is new: false for an id
   * the module knows otherwise.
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
          this.#end(known, "incomplete", this.#ends.replacedEnd(known), undefined, false);
        }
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
    };
    this.#add(work);
    this.#remembered.remember(work);
    this.#endIfGone(work, at);
    const parent = owner === undefined ? undefined : this.#work(owner);
    if (
      work.state === "running" &&
      parent?.child === true &&
      agentStreamSubagentEnded(parent.state) &&
      (at === undefined || parent.endedAt === undefined || at <= parent.endedAt)
    ) {
      const owned = ownedEnd(parent.state);
      this.#end(work, owned, parent.endedAt, undefined, parent.recorded && owned !== "incomplete");
    }
    this.#report();
    return true;
  }

  /**
   * The child or job `id` ended at `at` as `end.state` says, with `end.message`. A child's end ends
   * each job it owns that has no end, or none on record, with the same end, but a failed child's
   * as `incomplete` with no record of how the job went, whenever that job started. An end is
   * final, but for an `incomplete` one no record says (the process's end, a failed child's), which
   * a recorded end replaces; a stop this event records is final. Whether it ended: false for an id
   * the module does not know, older news, and work that has ended already.
   */
  ended(
    id: string,
    end: { readonly state: AgentWorkEnd; readonly message?: string; readonly at?: number }
  ): boolean {
    const work = this.#endedWork(id, end.at);
    if (work === undefined) return false;
    if (!ends(work, end.state)) {
      keepLater(work, end.state, end.message, end.at);
      return false;
    }
    this.#end(work, end.state, end.at, end.message, true);
    if (work.child) this.#endOwned(id, end.state, end.at);
    this.#report();
    return true;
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
   *  (`opened`), and an end no record gave, a process's, which moves to the newest such record,
   *  since the child ran until then. */
  dated(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    const ended = agentStreamSubagentEnded(work.state);
    const start = work.startedAt === undefined;
    const end = ended && !work.recorded && work.endedAt !== undefined && at > work.endedAt;
    if (!start && !end) return;
    if (start) work.startedAt = work.openedAt ?? at;
    if (end) work.endedAt = at;
    this.#revision += 1;
    this.#report();
  }

  /**
   * The child `id`'s own session's last record is `reply`, a reply that ended a turn at `reply.at`
   * with `reply.state`, or no such reply (`undefined`). A run that ended leaves that reply as its
   * last record, its `agent_end` writing none, so where the end of a process or a take-up ended
   * the child with no record of how, its run ended at that reply as it stopped; a later record of
   * its own takes the reply's place. An end its own events or records gave stays.
   */
  replied(
    id: string,
    reply: { readonly at: number; readonly state: AgentWorkEnd } | undefined
  ): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    work.lastReply = reply;
    if (this.#endWithReply(work)) this.#report();
  }

  /**
   * The child `id`'s own session's first record was written at `at`, as the session was made for
   * its first run: that run started then. A child that runs takes it as its start, in place of one
   * an event's arrival gave it; one that waits as `pending` takes it once it runs (`running`); one
   * that ran again since (`ranAgain`) keeps the start of that later run. Whether its start moved.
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
   * A call acts on the child `id` without starting it (Codex's `send_message_to_thread` and
   * `wait_threads`): whether the view may draw that child under the call, which it may only for a
   * child this session started, kept or forgotten. A link drives no status: a call that only links
   * children started no work, so its own result decides its status (`callStatus`).
   */
  linked(id: string): boolean {
    return this.#kept.has(id) || this.#remembered.get(id)?.child === true;
  }

  /**
   * The ids of `children`, the children the result of the call `toolCallId` names, that the result
   * lists: each but one whose run that call ran and a later call resumed (`resumed`), whose card
   * now draws that later run, under the call that resumed it. A call that only links children
   * (`linked`) lists every one.
   */
  listedChildren(toolCallId: string, children: readonly string[]): string[] {
    return children.filter((id) => !this.#movedAway.has(movedKey(toolCallId, id)));
  }

  /**
   * The call `toolCallId` sends the ended child `id` a message that runs it again, from `at`, as
   * Claude Code's `SendMessage` resumes a finished background agent: the child's next run is that
   * call's work, and its start is `at`, the start of that run. The call that ran it before keeps
   * the end that run had and lists it no more (`listedChildren`), and the child runs under the new
   * call by `running`'s rules, so a record of an ended process does not run it. Whether it moved:
   * false for an id that is no child the module knows, a child with no end, one the call already
   * runs, and older news.
   */
  resumed(id: string, toolCallId: string, at?: number): boolean {
    const work = this.#work(id);
    if (
      work?.child !== true ||
      work.toolCallId === toolCallId ||
      !agentStreamSubagentEnded(work.state) ||
      older(work, at)
    ) {
      return false;
    }
    const before = this.#calls.get(work.toolCallId);
    if (before !== undefined) before.held -= 1;
    this.#relisted.add(work.toolCallId);
    rememberBounded(this.#movedAway, movedKey(work.toolCallId, id), REMEMBERED);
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
   * forgotten, its id remembered or not, ends `incomplete`, and no later record dated at or before
   * `at`, nor an undated one, runs it again (`running`); with no `at`, none does. Work a later
   * record dated at or before `at` starts ends at once (`child`, `jobStarted`). A child's process
   * ran the child itself, with its run still open where its own events gave it no end, and the
   * work its own file records and that of every file below it (`scope` of `child` and
   * `jobStarted`), and nothing else: each ends at `at`, as a child's process that ended ran its
   * work until then, the child itself where that end is no older news than its state. Whether any
   * had no end.
   */
  processGone(at?: number, scope?: string): boolean {
    if (scope === undefined) {
      if (at !== undefined) this.#ends.sessionGone(at);
      const changed = this.#endRan(at, () => true, []);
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
   * how, at its newest record the module holds or at `lastAt`, the newest record of that process
   * the adapter gives, whichever is later, since it ran until that process ended, a child waiting
   * on work of its own too; a later record of a child's own moves that end (`dated`). So does all
   * the work its child's own file and those below it record. Work of that kind a later read of a
   * file adds ends at once, at the record that names it or at `lastAt`, whichever is later, where
   * that record is dated at or before `at`, the take-up's time bounding what that process wrote;
   * nothing the serving process saw start is ended by the take-up, whatever its list leaves out.
   * A take-up after the session's first goes by the first's `lastAt`, since a read after the
   * first holds the serving process's records too.
   */
  takeUp(present: readonly string[], at: number, owned: AgentWorkOwned, lastAt?: number): void {
    this.#ends.takeUp(present, at, owned, lastAt);
    const gone = this.#known().filter(
      (work) => !agentStreamSubagentEnded(work.state) && !this.#ends.keptBy(work)
    );
    const ran = new Set(gone);
    const children = new Set(gone.filter((work) => work.child).map((work) => work.id));
    const ended: Work[] = [];
    this.#endRan(
      at,
      (path, work) =>
        (work !== undefined && ran.has(work)) || path.some((scope) => children.has(scope)),
      [...children],
      (work) => {
        ended.push(work);
        return this.#ends.takenUpEnd(work.stateAt);
      }
    );
    for (const work of ended) work.takenUp = true;
    this.#report();
  }

  /**
   * A record dated `at` of one of the session's files was read. One of the processes before the
   * session's first take-up that is newer than the newest record that take-up had moves on the
   * end it gave each piece of work, since those processes ran until then (`takeUp`'s `lastAt`).
   */
  recorded(at: number): void {
    if (!this.#ends.recordRead(at)) return;
    if (this.#moveTakenUpEnds((work) => this.#ends.takenUpEnd(work.stateAt))) this.#report();
  }

  /**
   * The session's process recorded its exit at `at`: as `processGone` ends what it ran, each child
   * and job with no end ends then, and so does the work a take-up ended at an earlier record, as
   * where that exit comes after another process took the session up. Whether any work moved.
   */
  processExited(at: number): boolean {
    this.#ends.sessionGone(at, true);
    const moved = this.#moveTakenUpEnds(() => at);
    const changed = this.#endRan(
      at,
      () => true,
      [],
      () => at,
      true
    );
    this.#report();
    return changed || moved;
  }

  /** Moves the end a take-up gave each piece of work to `endedAt(work)` where that is later.
   *  Whether any moved. */
  #moveTakenUpEnds(endedAt: (work: Work) => number | undefined): boolean {
    let changed = false;
    for (const work of this.#known()) {
      if (work.takenUp !== true || work.state !== "incomplete") continue;
      const at = endedAt(work);
      if (at === undefined || at <= (work.endedAt ?? Number.NEGATIVE_INFINITY)) continue;
      this.#moveEnd(work, at);
      changed = true;
    }
    return changed;
  }

  /** Dates the end of `work` `at`, its call's end with it, and lists that call again, whose
   *  status may stay as it was, so a viewer draws its result with the new end. */
  #moveEnd(work: Work, at: number | undefined): void {
    this.#touch(work.toolCallId);
    work.endedAt = at;
    this.#calls.get(work.toolCallId)?.ends.set(work.id, at);
    this.#relisted.add(work.toolCallId);
    this.#revision += 1;
  }

  /**
   * The host cancelled every job the session's own calls started at `at`, as a move to another
   * session does: each such job that is no child ends `incomplete` with no record of how, and
   * each such child that has no end is cut there as the end of its process ends it
   * (`processGone`), with all the work its own records started, so an end of its own replaces
   * that end and a later cut, take-up or exit does not.
   */
  jobsCancelled(at: number): void {
    const cut: string[] = [];
    for (const work of this.#known()) {
      if (work.scope.length > 0 || agentStreamSubagentEnded(work.state)) continue;
      if (work.child) cut.push(work.id);
      else this.#end(work, "incomplete", at, undefined, false);
    }
    for (const id of cut) this.#childProcessGone(id, at);
    this.#report();
  }

  /**
   * The child `id` starts a run at `at`, as an event or a record of the process running it says,
   * a later run after its end included: its start is `at`, its end and its end's message are
   * gone, and no end of a process before keeps it ended, but an end dated after `at` that came
   * too early for it (`ended`) ends that run. A run started at or before the end of a process that
   * has ended ends at once, as `jobStarted`'s does. Whether it was known.
   */
  restarted(id: string, at: number): boolean {
    const work = this.#work(id);
    if (work === undefined) return false;
    if (agentStreamSubagentEnded(work.state)) work.again = true;
    work.startedAt = at;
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
      this.#endIfGone(work, at);
    }
    this.#report();
    return true;
  }

  /**
   * Forgets all work, as a conversation's clear does; whether it held any. The session's first
   * take-up stays, which a take-up after a read again goes by (`takeUp`). With `scope`, forgets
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
    this.#touched.clear();
    this.#movedAway.clear();
    this.#omitted = 0;
    this.#runningOmitted = 0;
    this.#ends.clear();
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
    const counts = this.#calls.get(toolCallId)?.counts;
    if (counts === undefined) return undefined;
    if (counts.pending + counts.running > 0) return "in_progress";
    if (counts.failed > 0) return "failed";
    return counts.incomplete > 0 ? "incomplete" : "completed";
  }

  /** When the work the call `toolCallId` started ended, once all of it has: the newest end of it
   *  under that call. Undefined while some runs, where one of its ends has no known time, and for
   *  a call that started no work. */
  callEndedAt(toolCallId: string): number | undefined {
    const call = this.#calls.get(toolCallId);
    if (
      call === undefined ||
      call.forgottenEnded ||
      call.counts.pending + call.counts.running > 0
    ) {
      return undefined;
    }
    let newest: number | undefined;
    for (const ended of call.ends.values()) {
      if (ended === undefined) return undefined;
      newest = Math.max(newest ?? ended, ended);
    }
    return newest;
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

  /** The children kept, in the order the module first heard of each, with their facts and states,
   *  for the `subagents` frame. */
  children(): AgentWorkChild<T>[] {
    return Array.from(this.#kept.values(), ({ facts, work }) => ({
      ...stateOf(work),
      facts,
      id: work.id,
      toolCallId: work.toolCallId,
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
      if (call.counts.pending + call.counts.running > 0) for (const id of call.scope) open.add(id);
    }
    this.#openScopes = { revision: this.#revision, scopes: open };
    return open;
  }

  /** Moves on whenever a child or job starts, changes its state or is let go of, so an adapter can
   *  act on the work only when it changed. */
  get revision(): number {
    return this.#revision;
  }

  /** How many children the module forgot past its limit. */
  get omitted(): number {
    return this.#omitted;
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

  /** Ends the work of the call `toolCallId` that the module no longer knows by id and has no end;
   *  whether there was any. */
  #endCallWork(toolCallId: string, call: CallWork): boolean {
    const running = call.counts.pending + call.counts.running;
    if (running === 0) return false;
    this.#touch(toolCallId);
    call.counts.incomplete += running;
    call.counts.pending = 0;
    call.counts.running = 0;
    call.forgottenEnded = true;
    this.#revision += 1;
    return true;
  }

  /** Ends what the process of the child `id` ran, that process having ended at `at`
   *  (`processGone`). Whether any of it had no end. */
  #childProcessGone(id: string, at: number | undefined): boolean {
    const child = this.#work(id);
    const own =
      child?.child === true && !agentStreamSubagentEnded(child.state) && !older(child, at);
    if (own && !this.#endWithReply(child, at ?? Number.POSITIVE_INFINITY)) {
      this.#endByProcess(child, at);
      child.goneAt = at ?? Number.POSITIVE_INFINITY;
    }
    const changed = this.#endRan(
      at,
      (path) => path.includes(id),
      [id],
      () => at,
      true
    );
    return own || changed;
  }

  /**
   * Ends what processes that ended at `at` ran: each child and job with no end, kept or
   * forgotten, that `ran` names by its scope or itself, at the time `endedAt` gives it, and each
   * call's work the module no longer knows by id whose scope `ran` names. With `at`, keeps the end
   * of each child of `scopes`, whose process this is, so a record of it read later ends what it
   * starts; an undated end keeps none, so it ends nothing that runs after it. An end that
   * `byProcess` says is dated by the process's end (`#endByProcess`). Whether any work had no end.
   */
  #endRan(
    at: number | undefined,
    ran: (scope: readonly string[], work?: Work) => boolean,
    scopes: readonly string[],
    endedAt: (work: Work) => number | undefined = () => undefined,
    byProcess = false
  ): boolean {
    if (at !== undefined) for (const scope of scopes) this.#ends.scopeGone(scope, at);
    const goneAt = at ?? Number.POSITIVE_INFINITY;
    let changed = false;
    for (const work of this.#known()) {
      if (agentStreamSubagentEnded(work.state) || !ran(work.scope, work)) continue;
      if (!this.#endWithReply(work, goneAt)) {
        if (byProcess) this.#endByProcess(work, endedAt(work));
        else this.#end(work, "incomplete", endedAt(work), undefined, false);
        work.goneAt = goneAt;
      }
      changed = true;
    }
    for (const [toolCallId, call] of this.#calls) {
      if (!ran(call.scope)) continue;
      changed = this.#endCallWork(toolCallId, call) || changed;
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
      this.#touch(work.toolCallId);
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
    for (const [toolCallId, call] of this.#calls) {
      if (!call.scope.includes(scope)) continue;
      held = true;
      this.#touch(toolCallId);
      this.#runningOmitted -= call.forgottenRunning;
      this.#calls.delete(toolCallId);
    }
    this.#omitted -= this.#scopeOmitted.take(scope);
    this.#report();
    return held;
  }

  /** Notes, before the current event changes the work of the call `toolCallId`, the status the
   *  call had. */
  #touch(toolCallId: string): void {
    if (!this.#touched.has(toolCallId)) {
      this.#touched.set(toolCallId, this.callStatus(toolCallId));
    }
  }

  /** Names the calls whose status or listed children the current event changed. */
  #report(): void {
    const moved = [...this.#touched].flatMap(([toolCallId, before]) =>
      this.callStatus(toolCallId) === before ? [] : [toolCallId]
    );
    for (const toolCallId of this.#relisted) {
      if (!moved.includes(toolCallId)) moved.push(toolCallId);
    }
    this.#touched.clear();
    this.#relisted.clear();
    if (moved.length > 0) this.#callsMoved?.(moved);
  }

  /** Counts new work in its call's. Past the bound, lets go of the oldest call the module knows
   *  no work of by id and whose work has all ended. */
  #add(work: Work): void {
    this.#touch(work.toolCallId);
    let call = this.#calls.get(work.toolCallId);
    if (call === undefined) {
      call = {
        counts: { completed: 0, failed: 0, incomplete: 0, pending: 0, running: 0 },
        ends: new Map(),
        forgottenEnded: false,
        forgottenRunning: 0,
        scope: work.scope,
        held: 0,
      };
      this.#calls.set(work.toolCallId, call);
    }
    call.counts[work.state] += 1;
    call.held += 1;
    this.#revision += 1;
    if (agentStreamSubagentEnded(work.state)) call.ends.set(work.id, work.endedAt);
    if (this.#calls.size <= REMEMBERED) return;
    for (const [key, held] of this.#calls) {
      if (held.held > 0 || held.counts.pending + held.counts.running > 0) continue;
      this.#calls.delete(key);
      break;
    }
  }

  #become(work: Work, state: AgentStreamSubagentState): void {
    this.#touch(work.toolCallId);
    const call = this.#calls.get(work.toolCallId);
    if (call !== undefined) {
      call.counts[work.state] -= 1;
      call.counts[state] += 1;
      if (agentStreamSubagentEnded(state)) call.ends.set(work.id, work.endedAt);
    }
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
      if (ends(job, owned)) this.#end(job, owned, at, undefined, owned !== "incomplete");
    }
  }

  /** Ends `work`, which a record dated `at` started, where that record is of a process that has
   *  ended: dated at or before the newest dated end of the process. Where the take-up is that end,
   *  the work ends as the take-up ends it, its newest record being `at` (`takenUpEnd`); where a
   *  child's process or a recorded exit of the session's is, at that end, as `processGone` ends
   *  the work that process ran. */
  #endIfGone(work: Work, at: number | undefined): void {
    const boundary = this.#ends.boundary(work);
    if (boundary === undefined || at === undefined || at > boundary.at) return;
    const byProcess = boundary.by === "child" || boundary.by === "exit";
    const endedAt =
      boundary.by === "takeUp" ? this.#ends.takenUpEnd(at) : byProcess ? boundary.at : undefined;
    if (byProcess) this.#endByProcess(work, endedAt);
    else this.#end(work, "incomplete", endedAt, undefined, false);
    work.goneAt = boundary.at;
    work.takenUp = boundary.by === "takeUp";
    if (work.child) this.#ends.scopeGone(work.id, boundary.at);
  }

  /** Ends `work` `incomplete` at `at`, the end of a child's process that ran it, which no record
   *  says how it went: a record of its own end dated before then is no older news than it, since
   *  the work may have ended first. */
  #endByProcess(work: Work, at: number | undefined): void {
    const stateAt = work.stateAt;
    this.#end(work, "incomplete", at, undefined, false);
    work.stateAt = stateAt;
  }

  /** Ends the child `work` at its own session's last reply, where that is its last record
   *  (`replied`): one with no end where a process's end or a take-up at `goneAt` ends it, or one
   *  such an end already ended with no record of how. Whether it did. */
  #endWithReply(work: Work, goneAt?: number): boolean {
    const reply = work.lastReply;
    if (!work.child || reply === undefined) return false;
    const open = !agentStreamSubagentEnded(work.state);
    const byProcess = work.state === "incomplete" && !work.recorded && work.goneAt !== undefined;
    if (open ? goneAt === undefined : !byProcess) return false;
    // A reply that ended a turn while work of its own still ran paused the run on that work
    // (`session/agent-session.ts:8834-8840` at the pinned release), so it ended no run.
    if (this.#unsettledBelow(work.id).length > 0 || this.openScopes().has(work.id)) return false;
    const gone = goneAt ?? work.goneAt;
    this.#end(work, reply.state, reply.at, undefined, true);
    work.goneAt = gone;
    // The end of the run its `task` call began reaps the child's own work
    // (`task/executor.ts:5417` at the pinned release), so that work ended at the reply too.
    if (work.again !== true) this.#reapAt(work.id, reply.at);
    return true;
  }

  /** Ends the work the child `id`'s own records started at `at`, the end of the run that reaped
   *  it (`#unsettledBelow`). */
  #reapAt(id: string, at: number): void {
    this.#ends.scopeGone(id, at);
    for (const below of this.#unsettledBelow(id)) {
      this.#endByProcess(below, at);
      below.goneAt = at;
    }
  }

  /** The work the child `id`'s own records started that no end of its own ended: work with no
   *  end, and work an end of a process or a take-up ended with no record of how. */
  #unsettledBelow(id: string): Work[] {
    return this.#known().filter(
      (below) =>
        below.scope.includes(id) &&
        (!agentStreamSubagentEnded(below.state) ||
          (below.state === "incomplete" && !below.recorded && below.goneAt !== undefined))
    );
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
    const call = this.#calls.get(work.toolCallId);
    if (call === undefined) return;
    call.held -= 1;
    if (work.child) call.forgottenRunning += openCount(work.state);
  }
}
