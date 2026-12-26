import {
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
  agentStreamSubagentPinned,
  agentStreamSubagentToEvict,
} from "@legion/contracts/agent-stream-tools";
import type { Work } from "./agent-work-state";

export const REMEMBERED = 4_096;

export class RememberedWork {
  readonly #byId = new Map<string, Work>();
  readonly #apart = new Map<string, Work[]>();
  #apartCount = 0;
  readonly #owned = new Map<string, Set<Work>>();
  readonly #released: (work: Work) => void;

  constructor(released: (work: Work) => void) {
    this.#released = released;
  }

  get(id: string): Work | undefined {
    return this.#byId.get(id);
  }

  *values(): IterableIterator<Work> {
    yield* this.#byId.values();
    for (const jobs of this.#apart.values()) yield* jobs;
  }

  owned(owner: string): Iterable<Work> {
    return this.#owned.get(owner) ?? [];
  }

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

  keepsApart(id: string, toolCallId: string): boolean {
    return this.#apart.get(id)?.some((work) => work.toolCallId === toolCallId) === true;
  }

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

  letGo(work: Work): void {
    this.forget(work);
    this.#released(work);
  }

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

export function readableScopes(kept: Iterable<{ readonly work: Work }>): Set<string> {
  const readable = new Set<string>();
  for (const { work } of kept) {
    readable.add(work.id);
    for (const scope of work.scope) readable.add(scope);
  }
  return readable;
}

export class OmittedByScope {
  readonly #byScope = new Map<string, { readonly path: readonly string[]; count: number }>();
  readonly #readable: () => ReadonlySet<string>;

  constructor(readable: () => ReadonlySet<string>) {
    this.#readable = readable;
  }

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

export type PinnedTest = (
  id: string,
  child: { readonly endedAt?: number | undefined; readonly state: AgentStreamSubagentState }
) => boolean;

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
