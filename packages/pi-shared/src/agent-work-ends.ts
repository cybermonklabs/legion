import { REMEMBERED } from "./agent-work-remembered";
import type { Work } from "./agent-work-state";

const ENDS_KEPT = 8;

export type AgentWorkOwned = (
  ids: readonly string[],
  rootCall: string | undefined,
  child?: string,
  at?: number
) => boolean;

export interface AgentWorkServed {
  readonly start: number;
  readonly earlier: readonly { readonly start: number; readonly end: number }[];
  readonly ran?: (id: string, at: number, ownEnds?: readonly number[]) => boolean;
}

export interface ProcessBoundary {
  readonly at: number;
  readonly by: "session" | "exit" | "child" | "takeUp";
}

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

export class ProcessEnds {
  readonly #served: () => AgentWorkServed | undefined;
  readonly #rootCall: (id: string) => string | undefined;
  readonly #readable: () => ReadonlySet<string>;
  #goneAt: number | undefined;
  #exited = false;
  readonly #scopeGone = new Map<string, { readonly at: number; readonly takenUp: boolean }>();
  readonly #ownGone = new Map<string, number[]>();
  #takenUp:
    | {
        readonly present: ReadonlySet<string>;
        readonly at: number;
        readonly owned: AgentWorkOwned;
      }
    | undefined;
  readonly #newest = new Map<number, number>();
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

  sessionGone(at: number, exited = false): void {
    if (at >= (this.#goneAt ?? at)) this.#exited = exited;
    this.#goneAt = Math.max(this.#goneAt ?? at, at);
    if (exited) this.#exitAt(at);
  }

  #exitAt(at: number): void {
    if (this.#exits.includes(at)) return;
    this.#exits.push(at);
    this.#exits.sort((one, other) => one - other);
    if (this.#exits.length > REMEMBERED) this.#exits.shift();
  }

  isExit(at: number | undefined): boolean {
    return at !== undefined && this.#exits.includes(at);
  }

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

  #bound(ends: Map<string, unknown>): void {
    if (ends.size <= REMEMBERED) return;
    const readable = this.#readable();
    for (const id of ends.keys()) {
      if (readable.has(id)) continue;
      ends.delete(id);
      return;
    }
  }

  scopeReaped(scope: string, at: number): void {
    this.#scopeGone.delete(scope);
    this.#ownGone.delete(scope);
    this.scopeGone(scope, at);
  }

  takeUp(present: readonly string[], at: number, owned: AgentWorkOwned): void {
    this.#takenUp = { at, owned, present: new Set(present) };
  }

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

  exitRead(at: number): boolean {
    this.#exitAt(at);
    return this.#raise(placeOf(this.#served(), at).after, at);
  }

  #raise(after: number, at: number): boolean {
    if (at <= (this.#newest.get(after) ?? Number.NEGATIVE_INFINITY)) return false;
    this.#newest.set(after, at);
    return true;
  }

  #newestUpTo(after: number): number | undefined {
    let newest: number | undefined;
    for (const [stretch, at] of this.#newest) {
      if (stretch <= after && at > (newest ?? Number.NEGATIVE_INFINITY)) newest = at;
    }
    return newest;
  }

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

  owns(work: Work, owned: AgentWorkOwned): boolean {
    const root = work.scope[0];
    return owned(
      work.child ? [...work.scope, work.id] : work.scope,
      root === undefined ? work.toolCallId : this.#rootCall(root),
      work.child ? work.id : undefined,
      work.namedAt ?? work.startedAt
    );
  }

  keptBy(work: Work): boolean {
    const takenUp = this.#takenUp;
    if (takenUp === undefined) return false;
    return (
      (!work.apart && takenUp.present.has(work.id)) ||
      work.scope.some((id) => takenUp.present.has(id)) ||
      this.owns(work, takenUp.owned)
    );
  }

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

  ranBefore(work: Work): boolean {
    const start = this.#served()?.start;
    return start !== undefined && work.startedAt !== undefined && work.startedAt < start;
  }

  clear(): void {
    this.#goneAt = undefined;
    this.#exited = false;
    this.#scopeGone.clear();
    this.#ownGone.clear();
    this.#takenUp = undefined;
  }
}
