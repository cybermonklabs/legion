import { REMEMBERED } from "./agent-work-remembered";
import type { Work } from "./agent-work-state";

/** Whether work is the process serving the session's own, which it saw start: `ids` are the
 *  children whose own records started it, root first, with its own id for a child, and
 *  `rootCall` the session's call it hangs under (`AgentWork.takeUp`). */
export type AgentWorkOwned = (ids: readonly string[], rootCall: string | undefined) => boolean;

/** The newest end of a process that ran a piece of work, and what ended: the session's process,
 *  at an exit it recorded (`exit`) or no later than `at` (`session`), that of a child whose own
 *  records started the work, or the host's take-up of the session. */
export interface ProcessBoundary {
  readonly at: number;
  readonly by: "session" | "exit" | "child" | "takeUp";
}

/** When work that ran in a process before a take-up, whose newest record is dated `at`, ended with
 *  that process: at `lastAt`, the newest record of that process, where that is later, since the
 *  work ran until that process ended. */
function takenUpEnd(at: number | undefined, lastAt: number | undefined): number | undefined {
  return lastAt === undefined ? at : Math.max(at ?? lastAt, lastAt);
}

/**
 * When the processes that ran one session's work ended, for `AgentWork`: the session's own
 * (`processGone`), each child's (`processGone` with a scope) and the host's take-ups of the
 * session (`takeUp`). `rootCall` gives the call the child `id` hangs under, and `readable` the
 * children whose files the adapter can still read.
 */
export class ProcessEnds {
  readonly #rootCall: (id: string) => string | undefined;
  readonly #readable: () => ReadonlySet<string>;
  /** When the newest dated end of the session's process was, and whether it recorded that end. */
  #goneAt: number | undefined;
  #exited = false;
  /** When the process of each child ended, by the child, the newest `REMEMBERED` and every one a
   *  readable file lies under. */
  readonly #scopeGone = new Map<string, number>();
  /** The host's take-up of the session: the work it lists, when it took the session up, and which
   *  work is the serving process's own. */
  #takenUp:
    | {
        readonly present: ReadonlySet<string>;
        readonly at: number;
        readonly owned: AgentWorkOwned;
      }
    | undefined;
  /** The session's first take-up, this reader's or an earlier reader's: when it was, and the
   *  newest record of the processes before it, which a read after it no longer tells apart from
   *  the serving process's records. A clear keeps it. */
  #first: { readonly at: number; readonly lastAt: number | undefined } | undefined;
  /** The newest record of the session's files read before the first take-up (`recordRead`). */
  #readBefore: number | undefined;

  /** Hears the session's first take-up each time it is made or its `lastAt` moves on. */
  readonly #tookUp: ((at: number, lastAt: number | undefined) => void) | undefined;

  constructor(
    first: { readonly at: number; readonly lastAt?: number } | undefined,
    rootCall: (id: string) => string | undefined,
    readable: () => ReadonlySet<string>,
    tookUp?: (at: number, lastAt: number | undefined) => void
  ) {
    if (first !== undefined) this.#first = { at: first.at, lastAt: first.lastAt };
    this.#rootCall = rootCall;
    this.#readable = readable;
    this.#tookUp = tookUp;
  }

  /** The session's process ended at `at`, an exit it recorded where `exited` says so. */
  sessionGone(at: number, exited = false): void {
    if (at >= (this.#goneAt ?? at)) this.#exited = exited;
    this.#goneAt = Math.max(this.#goneAt ?? at, at);
  }

  /** Keeps when the process of the child `scope` ended. Past the bound, lets go of the oldest end
   *  of a scope no file the adapter can still read lies under, so no late read of a kept child's
   *  file runs work an ended process ran. */
  scopeGone(scope: string, at: number): void {
    this.#scopeGone.set(scope, Math.max(this.#scopeGone.get(scope) ?? at, at));
    if (this.#scopeGone.size <= REMEMBERED) return;
    const readable = this.#readable();
    for (const id of this.#scopeGone.keys()) {
      if (readable.has(id)) continue;
      this.#scopeGone.delete(id);
      return;
    }
  }

  /** The host took the session up at `at`, listing `present` and owning what `owned` says; the
   *  first take-up also gives `lastAt`, which a record read before it that is newer moves on, and
   *  which every later one goes by. */
  takeUp(present: readonly string[], at: number, owned: AgentWorkOwned, lastAt?: number): void {
    if (this.#first === undefined) {
      const read =
        this.#readBefore !== undefined && this.#readBefore <= at ? this.#readBefore : lastAt;
      this.#took(at, takenUpEnd(lastAt, read));
    }
    this.#takenUp = { at, owned, present: new Set(present) };
  }

  #took(at: number, lastAt: number | undefined): void {
    this.#first = { at, lastAt };
    this.#tookUp?.(at, lastAt);
  }

  /** When work whose newest record is dated `at` ended, where a take-up ends it
   *  (`takenUpEnd`). */
  takenUpEnd(at: number | undefined): number | undefined {
    return takenUpEnd(at, this.#first?.lastAt);
  }

  /** A record dated `at` of one of the session's files was read: one of the processes before the
   *  first take-up, dated at or before it and newer than its `lastAt`, moves that `lastAt` on,
   *  since those processes ran until then. Whether it moved. */
  recordRead(at: number): boolean {
    const first = this.#first;
    if (first === undefined) {
      this.#readBefore = Math.max(this.#readBefore ?? at, at);
      return false;
    }
    if (at > first.at || at <= (first.lastAt ?? Number.NEGATIVE_INFINITY)) return false;
    this.#took(first.at, at);
    return true;
  }

  /** Whether the take-up leaves `work`: the host lists it or a child whose own records started it,
   *  or it is the serving process's own. The host never lists a job kept apart, whose id names
   *  another job. */
  keptBy(work: Work): boolean {
    const takenUp = this.#takenUp;
    if (takenUp === undefined) return false;
    const root = work.scope[0];
    return (
      (!work.apart && takenUp.present.has(work.id)) ||
      work.scope.some((id) => takenUp.present.has(id)) ||
      takenUp.owned(
        work.child ? [...work.scope, work.id] : work.scope,
        root === undefined ? work.toolCallId : this.#rootCall(root)
      )
    );
  }

  /** The newest end of a process that ran `work`: the session's process, that of a child whose own
   *  records started it, which a tie goes to, or the take-up where it does not leave `work`, which
   *  a tie with either goes to. */
  boundary(work: Work): ProcessBoundary | undefined {
    let gone: ProcessBoundary | undefined =
      this.#goneAt === undefined
        ? undefined
        : { at: this.#goneAt, by: this.#exited ? "exit" : "session" };
    for (const scope of work.scope) {
      const boundary = this.#scopeGone.get(scope);
      if (boundary !== undefined && boundary >= (gone?.at ?? boundary)) {
        gone = { at: boundary, by: "child" };
      }
    }
    const takenUp = this.#takenUp;
    if (takenUp !== undefined && takenUp.at >= (gone?.at ?? takenUp.at) && !this.keptBy(work)) {
      return { at: takenUp.at, by: "takeUp" };
    }
    return gone;
  }

  /** When the job `work`, whose id a later job takes with no record of its end, ended: at its
   *  newest record, but as a take-up ends it where it started at or before the session's first
   *  take-up. */
  replacedEnd(work: Work): number | undefined {
    const first = this.#first;
    return first === undefined || work.startedAt === undefined || work.startedAt > first.at
      ? work.stateAt
      : takenUpEnd(work.stateAt, first.lastAt);
  }

  /** Forgets every end but the session's first take-up, as a conversation's clear does. */
  clear(): void {
    this.#goneAt = undefined;
    this.#exited = false;
    this.#scopeGone.clear();
    this.#takenUp = undefined;
  }
}
