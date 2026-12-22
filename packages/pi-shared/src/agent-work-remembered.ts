import {
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
  agentStreamSubagentPinned,
  agentStreamSubagentToEvict,
} from "@legion/contracts/agent-stream-tools";
import type { Work } from "./agent-work-state";

/** How many forgotten children and jobs the module remembers by id, and how many calls whose work
 *  it no longer knows by id: enough for every child a long session starts, while a session that
 *  never ends keeps a bounded set. */
export const REMEMBERED = 4_096;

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

/** Whether the adapter's `subagents` frame pins the ended child `id` after the session's first
 *  turn, the frame's own test (`AgentWorkOptions.pinned`). */
export type PinnedTest = (
  id: string,
  child: { readonly endedAt?: number | undefined; readonly state: AgentStreamSubagentState }
) => boolean;

/**
 * How many children `AgentWork` forgot past its limit that a `subagents` frame still pins: each
 * with no end, and each ended one the frame's own test pins (`pinned`), by default where its end
 * has no known time or the session's newest turn took it (`agentStreamSubagentPinned`), every one
 * of them before the session's first turn (`turnStartedAt`). A child the module let go of by id
 * after its end, the oldest ended one it remembered, counts only before that first turn, since its
 * end is no longer known. The count is worked out once for each revision of the work and turn.
 */
export class PinnedOmitted {
  readonly #turnStartedAt: () => number | undefined;
  readonly #pinned: PinnedTest | undefined;
  #known:
    | { readonly revision: number; readonly turnStartedAt: number; readonly count: number }
    | undefined;

  constructor(turnStartedAt: () => number | undefined, pinned: PinnedTest | undefined) {
    this.#turnStartedAt = turnStartedAt;
    this.#pinned = pinned;
  }

  /** The count, of `omitted` children forgotten, `running` of them with no end, the forgotten ones
   *  still remembered among `remembered`, at the work's `revision`. */
  count(omitted: number, running: number, remembered: Iterable<Work>, revision: number): number {
    const turnStartedAt = this.#turnStartedAt();
    if (turnStartedAt === undefined) return omitted;
    const known = this.#known;
    if (known?.revision === revision && known.turnStartedAt === turnStartedAt) return known.count;
    let count = running;
    for (const work of remembered) {
      if (!work.child || !agentStreamSubagentEnded(work.state)) continue;
      if (this.#pinned?.(work.id, work) ?? agentStreamSubagentPinned(work, turnStartedAt)) {
        count += 1;
      }
    }
    this.#known = { count, revision, turnStartedAt };
    return count;
  }
}
