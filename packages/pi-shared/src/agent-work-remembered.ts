import {
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
  agentStreamSubagentToEvict,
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

/** How many forgotten children and jobs the module remembers by id, and how many calls whose work
 *  it no longer knows by id: enough for every child a long session starts, while a session that
 *  never ends keeps a bounded set. */
export const REMEMBERED = 4_096;

export interface Work {
  readonly id: string;
  /** Whether it is a job of an earlier process read after the job that holds its id now started:
   *  kept apart under that id, which names the other job (`AgentWork.jobStarted`). */
  readonly apart: boolean;
  /** The call whose work its run is: the one that started it, else the newest that resumed it. */
  toolCallId: string;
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
  /** Its own session's last record, where that is a reply that ended a turn (`AgentWork.replied`):
   *  when, and how it stopped. */
  lastReply?: { readonly at: number; readonly state: AgentWorkEnd } | undefined;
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
 *  run ended. A stop a record says (`incomplete` by `ended`) is final as any recorded end is. */
export function ends(work: Work, end: AgentWorkEnd): boolean {
  return (
    !agentStreamSubagentEnded(work.state) ||
    (work.state === "incomplete" && !work.recorded && (end !== "incomplete" || work.child))
  );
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

/**
 * The work `AgentWork` remembers by id and keeps no facts of: the children it forgot past its
 * limit and the jobs, the newest `REMEMBERED` of them, with the jobs each child owns. A job kept
 * apart (`Work.apart`) is remembered under its id, which names another job, so only `apart` finds
 * it.
 */
export class RememberedWork {
  /** In the order each was remembered: a job as it started, a child as it was forgotten. */
  readonly #byId = new Map<string, Work>();
  /** The jobs kept apart, by their id. */
  readonly #apart = new Map<string, Work[]>();
  #apartCount = 0;
  /** The jobs each child owns, by the child's id. */
  readonly #owned = new Map<string, Set<Work>>();
  readonly #released: (work: Work) => void;

  /** `released` takes each piece of work let go of by id (`letGo`). */
  constructor(released: (work: Work) => void) {
    this.#released = released;
  }

  /** The work remembered by `id`; none for a job kept apart under it. */
  get(id: string): Work | undefined {
    return this.#byId.get(id);
  }

  /** Every piece of work remembered, the jobs kept apart last. */
  *values(): IterableIterator<Work> {
    yield* this.#byId.values();
    for (const jobs of this.#apart.values()) yield* jobs;
  }

  /** The jobs the child `owner` owns. */
  owned(owner: string): Iterable<Work> {
    return this.#owned.get(owner) ?? [];
  }

  /** The job kept apart under `id` that started at or before `at`, the latest such. */
  apart(id: string, at: number | undefined): Work | undefined {
    let found: Work | undefined;
    for (const work of this.#apart.get(id) ?? []) {
      if (at !== undefined && work.startedAt !== undefined && work.startedAt > at) continue;
      if (
        (found?.startedAt ?? Number.NEGATIVE_INFINITY) <=
        (work.startedAt ?? Number.NEGATIVE_INFINITY)
      ) {
        found = work;
      }
    }
    return found;
  }

  /** Whether a job the call `toolCallId` started is kept apart under `id`. */
  keepsApart(id: string, toolCallId: string): boolean {
    return this.#apart.get(id)?.some((work) => work.toolCallId === toolCallId) === true;
  }

  /** Remembers `work`, a forgotten child or a job, with the child that owns it. Past the bound,
   *  lets go of the one `agentStreamSubagentToEvict` picks. */
  remember(work: Work): void {
    if (work.apart) {
      const jobs = this.#apart.get(work.id);
      if (jobs === undefined) this.#apart.set(work.id, [work]);
      else jobs.push(work);
      this.#apartCount += 1;
    } else {
      this.#byId.set(work.id, work);
    }
    if (work.owner !== undefined) {
      const jobs = this.#owned.get(work.owner);
      if (jobs === undefined) this.#owned.set(work.owner, new Set([work]));
      else jobs.add(work);
    }
    if (this.#byId.size + this.#apartCount <= REMEMBERED) return;
    const dropped = agentStreamSubagentToEvict(this.values());
    if (dropped !== undefined) this.letGo(dropped);
  }

  /** Lets go of `work` by its id, as `forget` does, for `released` to keep its counts with its
   *  call. */
  letGo(work: Work): void {
    this.forget(work);
    this.#released(work);
  }

  /** Forgets `work`, and for a child the jobs it owns. */
  forget(work: Work): void {
    if (work.apart) {
      const jobs = this.#apart.get(work.id) ?? [];
      const index = jobs.indexOf(work);
      if (index >= 0) {
        jobs.splice(index, 1);
        this.#apartCount -= 1;
        if (jobs.length === 0) this.#apart.delete(work.id);
      }
    } else if (this.#byId.get(work.id) === work) {
      this.#byId.delete(work.id);
    }
    if (work.child) this.#owned.delete(work.id);
    if (work.owner === undefined) return;
    const jobs = this.#owned.get(work.owner);
    jobs?.delete(work);
    if (jobs?.size === 0) this.#owned.delete(work.owner);
  }

  clear(): void {
    this.#byId.clear();
    this.#apart.clear();
    this.#apartCount = 0;
    this.#owned.clear();
  }
}

/** The ids of the kept children (`kept`) and of every child whose file holds a kept child's
 *  record: the scopes whose file the adapter can still read and move to another branch. */
export function readableScopes(kept: Iterable<{ readonly work: Work }>): Set<string> {
  const readable = new Set<string>();
  for (const { work } of kept) {
    readable.add(work.id);
    for (const scope of work.scope) readable.add(scope);
  }
  return readable;
}

/**
 * Of the children `AgentWork` forgot past its limit, how many each subagent's own records
 * started, by the subagent, with its scope, so a move of that subagent's file to another branch
 * takes them out of the count again. Past the bound, the count of the oldest scope no readable
 * file lies under (`readable`) moves to its parent's scope, where a move of a file above it still
 * finds it; a top-level child's count stays only in the module's total.
 */
export class OmittedByScope {
  readonly #byScope = new Map<string, { readonly path: readonly string[]; count: number }>();
  readonly #readable: () => ReadonlySet<string>;

  constructor(readable: () => ReadonlySet<string>) {
    this.#readable = readable;
  }

  /** Counts `count` children the file of `path`'s last child recorded. */
  add(path: readonly string[], count: number): void {
    const id = path.at(-1);
    if (id === undefined) return;
    const known = this.#byScope.get(id);
    if (known !== undefined) known.count += count;
    else this.#byScope.set(id, { count, path });
    if (this.#byScope.size <= REMEMBERED) return;
    const readable = this.#readable();
    for (const [scope, folded] of this.#byScope) {
      if (readable.has(scope)) continue;
      this.#byScope.delete(scope);
      this.add(folded.path.slice(0, -1), folded.count);
      return;
    }
  }

  /** Lets go of the counts of the file of `scope` and those below it: how many they held. */
  take(scope: string): number {
    let count = 0;
    for (const [id, omitted] of this.#byScope) {
      if (!omitted.path.includes(scope)) continue;
      count += omitted.count;
      this.#byScope.delete(id);
    }
    return count;
  }

  clear(): void {
    this.#byScope.clear();
  }
}
