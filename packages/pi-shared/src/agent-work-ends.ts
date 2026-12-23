import { REMEMBERED } from "./agent-work-remembered";
import type { Work } from "./agent-work-state";

/** How many ends of one child's process are kept: one per run, a wake's included, would grow for
 *  good. */
const ENDS_KEPT = 8;

/** Whether work is the process serving the session's own, which it saw start: `ids` are the
 *  children whose own records started it, root first, with its own id for a child, which `child`
 *  names too, `rootCall` the session's call it hangs under (`AgentWork.takeUp`), and `at` when it
 *  started, by the record that named it, where that has a time. */
export type AgentWorkOwned = (
  ids: readonly string[],
  rootCall: string | undefined,
  child?: string,
  at?: number
) => boolean;

/** The times the process serving a session served it, which tell its own records from those of
 *  the processes before it: the start of its current serving, `Infinity` for a session it does not
 *  serve now, and each earlier serving, from its start to the move that left it, oldest first.
 *  `ran` says whether it ran the child `id` at `at`, a time in none of those servings, in a run of
 *  that child it gave from that run's start to its end, or, for a run whose end it never heard, to
 *  the first of the ends the child's own records gave its process after that start (`ownEnds`):
 *  that child's own records dated then are its own too, since it ran the child on across the time
 *  it did not serve the session, or began running it then. */
export interface AgentWorkServed {
  readonly start: number;
  readonly earlier: readonly { readonly start: number; readonly end: number }[];
  readonly ran?: (id: string, at: number, ownEnds?: readonly number[]) => boolean;
}

/** The newest end of a process that ran a piece of work, and what ended: the session's process,
 *  at an exit it recorded (`exit`) or no later than `at` (`session`), that of a child whose own
 *  records started the work, or the host's take-up of the session. */
export interface ProcessBoundary {
  readonly at: number;
  readonly by: "session" | "exit" | "child" | "takeUp";
}

/** Where a record dated `at` lies against `served`: in the stretch of time after the serving that
 *  ended at `after`, or before the first, which another process may have written in; and where it
 *  lies inside a serving, that one (`own`), with its end, none for the current serving. */
function placeOf(
  served: AgentWorkServed | undefined,
  at: number
): { readonly after: number; readonly own?: { readonly end?: number } } {
  let after = Number.NEGATIVE_INFINITY;
  if (served === undefined) return { after };
  for (const { end, start } of served.earlier) {
    if (at < start) return { after };
    if (at <= end) return { after, own: { end } };
    after = end;
  }
  return at < served.start ? { after } : { after, own: {} };
}

/**
 * When the processes that ran one session's work ended, for `AgentWork`: the session's own
 * (`processGone`), each child's (`processGone` with a scope) and the host's take-ups of the
 * session (`takeUp`). `served` tells the serving process's own records from the earlier
 * processes' (`AgentWorkServed`), `rootCall` gives the call the child `id` hangs under, and
 * `readable` the children whose files the adapter can still read.
 */
export class ProcessEnds {
  readonly #served: () => AgentWorkServed | undefined;
  readonly #rootCall: (id: string) => string | undefined;
  readonly #readable: () => ReadonlySet<string>;
  /** When the newest dated end of the session's process was, and whether it recorded that end. */
  #goneAt: number | undefined;
  #exited = false;
  /** When the process of each child ended, by the child, the newest `REMEMBERED` and every one a
   *  readable file lies under, and whether that end is a take-up's. */
  readonly #scopeGone = new Map<string, { readonly at: number; readonly takenUp: boolean }>();
  /** Of those, the ends a child's own records or events gave its process, not a take-up's, each
   *  child's oldest first, the newest `ENDS_KEPT` of them: a child woken after an end runs again. */
  readonly #ownGone = new Map<string, number[]>();
  /** The host's take-up of the session: the work it lists, when it took the session up, and which
   *  work is the serving process's own. */
  #takenUp:
    | {
        readonly present: ReadonlySet<string>;
        readonly at: number;
        readonly owned: AgentWorkOwned;
      }
    | undefined;
  /** The newest record of the session's files read in each stretch of time the serving process
   *  did not serve the session, by the end of the serving before it (`placeOf`). A clear keeps
   *  them, since a record read is a record written. */
  readonly #newest = new Map<number, number>();
  /** The exits the session's processes before the serving one recorded, read in order or off the
   *  branch, oldest first; a clear keeps them too. */
  readonly #exits: number[] = [];

  constructor(
    served: () => AgentWorkServed | undefined,
    rootCall: (id: string) => string | undefined,
    readable: () => ReadonlySet<string>
  ) {
    this.#served = served;
    this.#rootCall = rootCall;
    this.#readable = readable;
  }

  /** The session's process ended at `at`, an exit it recorded where `exited` says so. */
  sessionGone(at: number, exited = false): void {
    if (at >= (this.#goneAt ?? at)) this.#exited = exited;
    this.#goneAt = Math.max(this.#goneAt ?? at, at);
    if (exited) this.#exitAt(at);
  }

  /** Keeps `at` among the exits read (`#exits`). */
  #exitAt(at: number): void {
    if (this.#exits.includes(at)) return;
    this.#exits.push(at);
    this.#exits.sort((one, other) => one - other);
    if (this.#exits.length > REMEMBERED) this.#exits.shift();
  }

  /** Whether `at` is the time of an exit read, a record that holds an end there. */
  isExit(at: number | undefined): boolean {
    return at !== undefined && this.#exits.includes(at);
  }

  /** Keeps when the process of the child `scope` ended, by its own records or events, or as a
   *  take-up ended it (`takenUp`). Past the bound, lets go of the oldest end of a scope no file
   *  the adapter can still read lies under, so no late read of a kept child's file runs work an
   *  ended process ran. */
  scopeGone(scope: string, at: number, takenUp = false): void {
    const kept = this.#scopeGone.get(scope);
    if (kept === undefined || at >= kept.at) this.#scopeGone.set(scope, { at, takenUp });
    this.#bound(this.#scopeGone);
    if (takenUp) return;
    const own = this.#ownGone.get(scope) ?? [];
    if (!own.includes(at)) {
      own.push(at);
      own.sort((one, other) => one - other);
      if (own.length > ENDS_KEPT) own.shift();
    }
    this.#ownGone.set(scope, own);
    this.#bound(this.#ownGone);
  }

  /** Past `REMEMBERED` scopes, lets go of the oldest kept in `ends` that no file the adapter can
   *  still read lies under. */
  #bound(ends: Map<string, unknown>): void {
    if (ends.size <= REMEMBERED) return;
    const readable = this.#readable();
    for (const id of ends.keys()) {
      if (readable.has(id)) continue;
      ends.delete(id);
      return;
    }
  }

  /** The run the child `scope`'s `task` call began ended at `at` in place of the end a process or
   *  a take-up gave it: that run's end reaps the work below the child, which ends then, later or
   *  earlier than the end it replaces. */
  scopeReaped(scope: string, at: number): void {
    this.#scopeGone.delete(scope);
    this.#ownGone.delete(scope);
    this.scopeGone(scope, at);
  }

  /** The host took the session up at `at`, listing `present` and owning what `owned` says. */
  takeUp(present: readonly string[], at: number, owned: AgentWorkOwned): void {
    this.#takenUp = { at, owned, present: new Set(present) };
  }

  /** A record dated `at` of one of the session's files, the child `child`'s own where it names
   *  one, was read: one dated in no serving of the serving process, and in no run of the child
   *  that process ran across the stretch it lies in, is an earlier process's, which ran until
   *  then. Whether it is newer than any read before of its stretch. */
  recordRead(at: number, child?: string): boolean {
    const served = this.#served();
    const place = placeOf(served, at);
    if (place.own !== undefined) return false;
    const carried =
      child !== undefined &&
      place.after !== Number.NEGATIVE_INFINITY &&
      served?.ran?.(child, at, this.#ownGone.get(child) ?? []) === true;
    return !carried && this.#raise(place.after, at);
  }

  /** An earlier process's exit, recorded at `at`, was read where the records are not read along:
   *  it is the newest record of the stretch before the serving it falls in, if it falls in one,
   *  since the serving process records no exit while it lives. Whether it is newer than any read
   *  before of that stretch. */
  exitRead(at: number): boolean {
    this.#exitAt(at);
    return this.#raise(placeOf(this.#served(), at).after, at);
  }

  #raise(after: number, at: number): boolean {
    if (at <= (this.#newest.get(after) ?? Number.NEGATIVE_INFINITY)) return false;
    this.#newest.set(after, at);
    return true;
  }

  /** The newest record of the stretches up to the one after the serving that ended at `after`. */
  #newestUpTo(after: number): number | undefined {
    let newest: number | undefined;
    for (const [stretch, at] of this.#newest) {
      if (stretch <= after && at > (newest ?? Number.NEGATIVE_INFINITY)) newest = at;
    }
    return newest;
  }

  /** When work no process before the take-up ended, whose newest record is dated `at`, ended
   *  where a take-up ends it: work of an earlier serving of the serving process when the move
   *  away ended that serving, since the move cut it or it ran on unseen; any other work at the
   *  first exit recorded at or after that record in its stretch, that of the process that wrote
   *  it, else at the newest record of the stretches up to its own where that is later, since it
   *  ran until its process ended. */
  takenUpEnd(at: number | undefined): number | undefined {
    if (at === undefined) return this.#newestUpTo(Number.POSITIVE_INFINITY);
    const served = this.#served();
    const place = placeOf(served, at);
    if (place.own?.end !== undefined) return place.own.end;
    const until = [...(served?.earlier ?? []), { start: served?.start }].find(
      ({ start }) => start === undefined || start > at
    )?.start;
    const exit = this.#exits.find(
      (each) => each >= at && each < (until ?? Number.POSITIVE_INFINITY)
    );
    return exit ?? Math.max(at, this.#newestUpTo(place.after) ?? at);
  }

  /** Whether `owned` says `work` is the serving process's own, asked of its scope and own id, of
   *  the session's call its work hangs under and of when the record that named it was dated. */
  owns(work: Work, owned: AgentWorkOwned): boolean {
    const root = work.scope[0];
    return owned(
      work.child ? [...work.scope, work.id] : work.scope,
      root === undefined ? work.toolCallId : this.#rootCall(root),
      work.child ? work.id : undefined,
      work.namedAt ?? work.startedAt
    );
  }

  /** Whether the take-up leaves `work`: the host lists it or a child whose own records started it,
   *  or it is the serving process's own. The host never lists a job kept apart, whose id names
   *  another job. */
  keptBy(work: Work): boolean {
    const takenUp = this.#takenUp;
    if (takenUp === undefined) return false;
    return (
      (!work.apart && takenUp.present.has(work.id)) ||
      work.scope.some((id) => takenUp.present.has(id)) ||
      this.owns(work, takenUp.owned)
    );
  }

  /** The newest end of a process that ran `work`: that of a child whose own records started it
   *  by that child's own records or events, which ran it no longer than that process ran, the
   *  first such end at or after the record that named it, since a later run of the child starts
   *  work after an end and its process ends again; else the session's process, that of such a
   *  child as a take-up ended it where the take-up does not leave `work`, which a tie goes to, or
   *  the take-up where it does not leave `work`, which a tie with either goes to. */
  boundary(work: Work): ProcessBoundary | undefined {
    const named = work.namedAt ?? work.startedAt ?? Number.NEGATIVE_INFINITY;
    let own: number | undefined;
    for (const scope of work.scope) {
      const end = this.#ownGone.get(scope)?.find((each) => each >= named);
      if (end !== undefined) own = Math.max(own ?? end, end);
    }
    if (own !== undefined) return { at: own, by: "child" };
    let gone: ProcessBoundary | undefined =
      this.#goneAt === undefined
        ? undefined
        : { at: this.#goneAt, by: this.#exited ? "exit" : "session" };
    for (const scope of work.scope) {
      const ended = this.#scopeGone.get(scope);
      if (ended === undefined || (ended.takenUp && this.keptBy(work))) continue;
      if (ended.at >= (gone?.at ?? ended.at)) gone = { at: ended.at, by: "child" };
    }
    const takenUp = this.#takenUp;
    if (takenUp !== undefined && takenUp.at >= (gone?.at ?? takenUp.at) && !this.keptBy(work)) {
      return { at: takenUp.at, by: "takeUp" };
    }
    return gone;
  }

  /** Whether `work` started before the current serving of the serving process: a process before
   *  it ran it, so where a later job takes its id with no record of its end, it ended as a take-up
   *  ends it (`takenUpEnd`), else at its newest record. */
  ranBefore(work: Work): boolean {
    const start = this.#served()?.start;
    return start !== undefined && work.startedAt !== undefined && work.startedAt < start;
  }

  /** Forgets every end, as a conversation's clear does; the records read stay. */
  clear(): void {
    this.#goneAt = undefined;
    this.#exited = false;
    this.#scopeGone.clear();
    this.#ownGone.clear();
    this.#takenUp = undefined;
  }
}
