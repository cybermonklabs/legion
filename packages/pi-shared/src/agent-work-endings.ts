import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream-tools";
import type { ProcessBoundary, ProcessEnds } from "./agent-work-ends";
import { REMEMBERED } from "./agent-work-remembered";
import { type AgentWorkEnd, endingReply, older, type Work } from "./agent-work-state";
import { rememberBounded } from "./bounded-set";

export type EndedBy = ProcessBoundary["by"] | "cancel" | "replaced" | "owner";

export interface EndingsHost {
  readonly ends: ProcessEnds;
  known(): Work[];
  work(id: string): Work | undefined;
  openScopes(): ReadonlySet<string>;
  end(
    work: Work,
    end: AgentWorkEnd,
    at: number | undefined,
    message: string | undefined,
    recorded: boolean
  ): void;
  moveEnd(work: Work, at: number): void;
}

export class WorkEndings {
  readonly #host: EndingsHost;
  readonly #replaced = new Set<Work>();

  constructor(host: EndingsHost) {
    this.#host = host;
  }

  endBy(work: Work, by: EndedBy, at: number | undefined, newest: number | undefined): void {
    const stateAt = work.stateAt;
    const endedAt = by === "takeUp" ? this.#host.ends.takenUpEnd(newest) : at;
    this.#host.end(work, "incomplete", endedAt, undefined, false);
    work.stateAt = stateAt;
    work.takenUp = by === "takeUp";
    work.goneAt = at ?? Number.POSITIVE_INFINITY;
  }

  takeLaterCancel(work: Work, at: number): void {
    const cancel = work.laterCancel;
    delete work.laterCancel;
    if (cancel !== undefined && cancel >= at && !agentStreamSubagentEnded(work.state)) {
      this.endBy(work, "cancel", cancel, undefined);
    }
  }

  replaced(work: Work): void {
    rememberBounded(this.#replaced, work, REMEMBERED);
  }

  takenUpEnd(work: Work): number | undefined {
    return this.#host.ends.takenUpEnd(work.stateAt ?? work.namedAt);
  }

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

  clear(): void {
    this.#replaced.clear();
  }

  endIfGone(work: Work, at: number | undefined): void {
    const boundary = this.#host.ends.boundary(work);
    if (boundary === undefined || at === undefined || at > boundary.at) return;
    this.endBy(work, boundary.by, boundary.at, at);
    if (work.child) this.#host.ends.scopeGone(work.id, boundary.at, boundary.by === "takeUp");
  }

  endWithReply(work: Work, goneAt?: number): boolean {
    const reply = endingReply(work);
    if (!work.child || reply === undefined) return false;
    if (reply.at < (work.startedAt ?? Number.NEGATIVE_INFINITY)) return false;
    const open = !agentStreamSubagentEnded(work.state);
    const byProcess = work.state === "incomplete" && !work.recorded && work.goneAt !== undefined;
    if (open ? goneAt === undefined : !byProcess) return false;
    const paused =
      this.unsettledBelow(work.id).some(
        (below) => (below.endedAt ?? Number.POSITIVE_INFINITY) >= reply.at
      ) || this.#host.openScopes().has(work.id);
    if (reply.state !== "incomplete" && paused) return false;
    const gone = goneAt ?? work.goneAt;
    this.#host.end(work, reply.state, reply.at, undefined, true);
    work.goneAt = gone;
    if (work.again !== true) this.reapAt(work.id, reply.at);
    return true;
  }

  reapAt(id: string, at: number): void {
    this.#host.ends.scopeGone(id, at);
    for (const below of this.unsettledBelow(id)) this.endBy(below, "child", at, undefined);
  }

  reapedAt(id: string, goneAt: number, at: number | undefined): void {
    if (at === undefined) return;
    this.#host.ends.scopeReaped(id, at);
    for (const below of this.unsettledBelow(id)) {
      if (below.goneAt === goneAt && agentStreamSubagentEnded(below.state)) {
        this.endBy(below, "child", at, undefined);
      }
    }
  }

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
