import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
  agentStreamSubagentToEvict,
} from "@legion/contracts/agent-stream-tools";
import { CallsWork, PendingResumes, runningIn, takesNextRun } from "./agent-work-calls";
import { WorkEndings } from "./agent-work-endings";
import { type AgentWorkOwned, type ProcessBoundary, ProcessEnds } from "./agent-work-ends";
import {
  OmittedByScope,
  PinnedOmitted,
  RememberedWork,
  readableScopes,
} from "./agent-work-remembered";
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
import type { AgentWorkChild, AgentWorkOptions, AgentWorkResult } from "./agent-work-types";

export type { AgentWorkOwned, AgentWorkServed } from "./agent-work-ends";
export type { AgentWorkEnd, AgentWorkState } from "./agent-work-state";
export type { AgentWorkChild, AgentWorkOptions, AgentWorkResult } from "./agent-work-types";

export class AgentWork<T> {
  readonly #kept = new Map<string, { readonly work: Work; readonly facts: T }>();
  readonly #remembered = new RememberedWork((work) => this.#calls.released(work));
  readonly #calls = new CallsWork();
  readonly #limit: number;
  readonly #options: AgentWorkOptions<T>;
  #omitted = 0;
  #runningOmitted = 0;
  readonly #ends: ProcessEnds;
  readonly #endings: WorkEndings;
  readonly #scopeOmitted = new OmittedByScope(() => readableScopes(this.#kept.values()));
  #revision = 0;
  #openScopes: { readonly revision: number; readonly scopes: ReadonlySet<string> } | undefined;
  readonly #pinnedOmitted: PinnedOmitted;
  readonly #resumes = new PendingResumes();

  constructor(options: AgentWorkOptions<T>) {
    this.#limit = options.limit ?? AGENT_STREAM_TOOL_LIMITS.subagents;
    this.#options = options;
    this.#pinnedOmitted = new PinnedOmitted(options.turnStartedAt, options.pinned);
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
    const resume = work.child ? this.#resumes.take(id, at) : undefined;
    if (resume !== undefined) this.resumed(id, resume.toolCallId, resume.at);
    this.#report();
    return true;
  }

  paused(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child === true) work.paused = Math.max(work.paused ?? at, at);
  }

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

  laterStart(id: string, at: number): boolean {
    const work = this.#work(id);
    if (work?.child !== true || work.startedAt === undefined || work.startedAt >= at) return false;
    if (work.endedAt !== undefined && work.endedAt < at) return false;
    work.startedAt = at;
    work.again = true;
    this.#endings.takeLaterCancel(work, at);
    this.#revision += 1;
    this.#report();
    return true;
  }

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
    if (before !== undefined && work.again !== true) this.#endings.reapedAt(id, before, at);
    this.#report();
  }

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

  linked(id: string): boolean {
    return this.#kept.has(id) || this.#remembered.get(id)?.child === true;
  }

  resumed(id: string, toolCallId: string, at?: number): boolean {
    const work = this.#work(id);
    if (work?.child !== true || work.toolCallId === toolCallId || older(work, at)) return false;
    if (
      !agentStreamSubagentEnded(work.state) ||
      (work.state === "incomplete" &&
        !work.recorded &&
        work.startedAt === undefined &&
        work.openedAt === undefined)
    ) {
      if (at !== undefined) this.#resumes.keep(id, toolCallId, at);
      return false;
    }
    if (at !== undefined && work.endedAt !== undefined && !takesNextRun(at, work.endedAt)) {
      return false;
    }
    this.#calls.handedOver(work.toolCallId);
    work.toolCallId = toolCallId;
    work.startedAt = at;
    this.#add(work);
    this.running(id, at);
    this.#options.resumed?.(id, toolCallId);
    this.#report();
    return true;
  }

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

  recorded(at: number, child?: string): void {
    if (!this.#ends.recordRead(at, child)) return;
    const moved = this.#endings.moveTakenUpEnds((work) => this.#endings.takenUpEnd(work));
    if (moved) this.#report();
  }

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

  #moveEnd(work: Work, at: number | undefined): void {
    this.#calls.touch(work.toolCallId);
    work.endedAt = at;
    this.#calls.get(work.toolCallId)?.ends.set(work.id, at);
    this.#calls.relist(work.toolCallId);
    this.#revision += 1;
  }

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

  laterRunCancelled(id: string, at: number): void {
    const work = this.#work(id);
    if (work?.child !== true) return;
    if (work.again !== true) work.laterCancel = at;
    else if (!agentStreamSubagentEnded(work.state))
      this.#endings.endBy(work, "cancel", at, undefined);
    this.#report();
  }

  restarted(id: string, at: number, options: { readonly began?: boolean } = {}): boolean {
    const work = this.#work(id);
    if (work === undefined) return false;
    if (agentStreamSubagentEnded(work.state) && options.began !== true) work.again = true;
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
    if (work.again === true) this.#endings.takeLaterCancel(work, at);
    this.#report();
    return true;
  }

  clear(scope?: string): boolean {
    if (scope !== undefined) return this.#clearScope(scope);
    const held = this.#calls.size > 0 || this.#omitted > 0;
    this.#revision += 1;
    this.#kept.clear();
    this.#remembered.clear();
    this.#calls.clear();
    this.#resumes.clear();
    this.#omitted = 0;
    this.#runningOmitted = 0;
    this.#ends.clear();
    this.#endings.clear();
    this.#scopeOmitted.clear();
    return held;
  }

  callStatus(toolCallId: string): AgentStreamToolStatus | undefined {
    return this.#calls.status(toolCallId);
  }

  callEndedAt(toolCallId: string): number | undefined {
    return this.#calls.endedAt(toolCallId);
  }

  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    const status = this.callStatus(toolCallId);
    if (status === undefined) return own;
    const endedAt = this.callEndedAt(toolCallId);
    return endedAt === undefined ? { status } : { endedAt, status };
  }

  state(id: string): AgentWorkState | undefined {
    const work = this.#work(id);
    return work === undefined ? undefined : stateOf(work);
  }

  facts(id: string): T | undefined {
    return this.#kept.get(id)?.facts;
  }

  ranAgain(id: string): boolean {
    return this.#work(id)?.again === true;
  }

  children(): AgentWorkChild<T>[] {
    return Array.from(this.#kept.values(), ({ facts, work }) => ({
      ...stateOf(work),
      facts,
      id: work.id,
      toolCallId: work.startedBy,
    }));
  }

  open(): string[] {
    return this.#known()
      .filter((work) => !work.apart && !agentStreamSubagentEnded(work.state))
      .map((work) => work.id);
  }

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

  get revision(): number {
    return this.#revision;
  }

  get omitted(): number {
    return this.#pinnedOmitted.count(
      this.#omitted,
      this.#runningOmitted,
      this.#remembered.values(),
      this.#revision
    );
  }

  get runningOmitted(): number {
    return this.#runningOmitted;
  }

  #work(id: string): Work | undefined {
    return this.#kept.get(id)?.work ?? this.#remembered.get(id);
  }

  #known(): Work[] {
    return [...Array.from(this.#kept.values(), ({ work }) => work), ...this.#remembered.values()];
  }

  #endRan(
    by: ProcessBoundary["by"],
    at: number | undefined,
    ran: (scope: readonly string[], work?: Work) => boolean,
    scopes?: readonly string[]
  ): boolean {
    const changed = this.#endings.endRan(by, at, ran, scopes);
    return this.#endForgotten(ran) || changed;
  }

  #childProcessGone(id: string, at: number | undefined): boolean {
    const changed = this.#endings.childProcessGone(id, at);
    return this.#endForgotten((scope) => scope.includes(id)) || changed;
  }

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
        this.#options.forget?.(work.id, kept.facts, false);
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

  #report(): void {
    const moved = this.#calls.takeMoved();
    if (moved.length > 0) this.#options.callsMoved?.(moved);
  }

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

  #endedWork(id: string, at: number | undefined): Work | undefined {
    const work = this.#work(id);
    if (work === undefined || !older(work, at)) return work;
    const apart = work.child ? undefined : this.#remembered.apart(id, at);
    return apart === undefined || older(apart, at) ? undefined : apart;
  }

  #endOwned(id: string, state: AgentWorkEnd, at: number | undefined): void {
    const owned = ownedEnd(state);
    for (const job of this.#remembered.owned(id)) {
      if (ends(job, owned)) this.#endOwnedJob(job, owned, at, true);
    }
  }

  #endOwnedJob(job: Work, end: AgentWorkEnd, at: number | undefined, recorded: boolean): void {
    if (end === "incomplete") this.#endings.endBy(job, "owner", at, undefined);
    else this.#end(job, end, at, undefined, recorded);
  }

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
      this.#options.forget?.(kept.work.id, kept.facts, true);
    }
  }
}
