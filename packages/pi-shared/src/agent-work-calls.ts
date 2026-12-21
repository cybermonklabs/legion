import {
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream-tools";
import { REMEMBERED } from "./agent-work-remembered";
import { openCount, type Work } from "./agent-work-state";
import { rememberBounded } from "./bounded-set";

/** The work one call started. */
export interface CallWork {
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

/** How many pieces of the work of `call` have no end. */
export function runningIn(call: CallWork): number {
  return call.counts.pending + call.counts.running;
}

/** The key of the call `toolCallId` that a resume moved the child `id` away from. */
function movedKey(toolCallId: string, id: string): string {
  return JSON.stringify([toolCallId, id]);
}

/**
 * The work each call of a session started, for `AgentWork`, by the call, in the order the module
 * first heard of each: how many of its pieces stand in each state and when each ended, so the
 * call's status and end come from its work, the children a resume moved away from it, and the
 * calls the current event changed, for the adapter to draw again (`takeMoved`).
 */
export class CallsWork {
  readonly #calls = new Map<string, CallWork>();
  /** Each call a resume moved a child's run away from, with that child (`movedKey`), the newest
   *  `REMEMBERED`: kept apart from the call's own record, which is let go of past its bound while
   *  the call's result can still be drawn. */
  readonly #movedAway = new Set<string>();
  /** Each call the current event changed the work of, with its status before the event. */
  readonly #touched = new Map<string, AgentStreamToolStatus | undefined>();
  /** Each call the current event lists again whatever its status: a resume moved a child's run
   *  away from it, or the end of its work moved. */
  readonly #relisted = new Set<string>();

  get size(): number {
    return this.#calls.size;
  }

  get(toolCallId: string): CallWork | undefined {
    return this.#calls.get(toolCallId);
  }

  entries(): MapIterator<[string, CallWork]> {
    return this.#calls.entries();
  }

  values(): MapIterator<CallWork> {
    return this.#calls.values();
  }

  delete(toolCallId: string): void {
    this.#calls.delete(toolCallId);
  }

  /** Forgets every call, as a conversation's clear does, which names none to draw again. */
  clear(): void {
    this.#calls.clear();
    this.#movedAway.clear();
    this.#touched.clear();
    this.#relisted.clear();
  }

  /** Notes, before the current event changes the work of the call `toolCallId`, the status the
   *  call had. */
  touch(toolCallId: string): void {
    if (!this.#touched.has(toolCallId)) this.#touched.set(toolCallId, this.status(toolCallId));
  }

  /** Lists the call `toolCallId` again for the current event, whose status may stay as it was. */
  relist(toolCallId: string): void {
    this.#relisted.add(toolCallId);
  }

  /** The calls whose status the current event changed, then those it listed again, each once,
   *  and starts the next event afresh. */
  takeMoved(): string[] {
    const moved = [...this.#touched].flatMap(([toolCallId, before]) =>
      this.status(toolCallId) === before ? [] : [toolCallId]
    );
    for (const toolCallId of this.#relisted) {
      if (!moved.includes(toolCallId)) moved.push(toolCallId);
    }
    this.#touched.clear();
    this.#relisted.clear();
    return moved;
  }

  /** Counts new `work` in its call's. Past the bound, lets go of the oldest call no work of which
   *  is known by id and whose work has all ended. */
  add(work: Work): void {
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
    if (agentStreamSubagentEnded(work.state)) call.ends.set(work.id, work.endedAt);
    if (this.#calls.size <= REMEMBERED) return;
    for (const [key, held] of this.#calls) {
      if (held.held > 0 || runningIn(held) > 0) continue;
      this.#calls.delete(key);
      break;
    }
  }

  /** Moves `work`, which takes `state`, from the count of its state to that one in its call's. */
  become(work: Work, state: AgentStreamSubagentState): void {
    const call = this.#calls.get(work.toolCallId);
    if (call === undefined) return;
    call.counts[work.state] -= 1;
    call.counts[state] += 1;
    if (agentStreamSubagentEnded(state)) call.ends.set(work.id, work.endedAt);
  }

  /** Ends the work of `call` that is no longer known by id and has no end, with no known time. */
  endForgotten(call: CallWork): void {
    call.counts.incomplete += runningIn(call);
    call.counts.pending = 0;
    call.counts.running = 0;
    call.forgottenEnded = true;
  }

  /** Keeps the counts of `work`, let go of by id, with its call. */
  released(work: Work): void {
    const call = this.#calls.get(work.toolCallId);
    if (call === undefined) return;
    call.held -= 1;
    if (work.child) call.forgottenRunning += openCount(work.state);
  }

  /** A later call resumed the child `id`, whose run the call `toolCallId` ran before. */
  moveAway(toolCallId: string, id: string): void {
    const before = this.#calls.get(toolCallId);
    if (before !== undefined) before.held -= 1;
    rememberBounded(this.#movedAway, movedKey(toolCallId, id), REMEMBERED);
  }

  /** Whether a later call resumed the child `id`, whose run the call `toolCallId` ran before. */
  movedAway(toolCallId: string, id: string): boolean {
    return this.#movedAway.has(movedKey(toolCallId, id));
  }

  /** The status of the call `toolCallId` by its work (`AgentWork.callStatus`). */
  status(toolCallId: string): AgentStreamToolStatus | undefined {
    const call = this.#calls.get(toolCallId);
    if (call === undefined) return undefined;
    if (runningIn(call) > 0) return "in_progress";
    if (call.counts.failed > 0) return "failed";
    return call.counts.incomplete > 0 ? "incomplete" : "completed";
  }

  /** When the work the call `toolCallId` started ended (`AgentWork.callEndedAt`). */
  endedAt(toolCallId: string): number | undefined {
    const call = this.#calls.get(toolCallId);
    if (call === undefined || call.forgottenEnded || runningIn(call) > 0) return undefined;
    let newest: number | undefined;
    for (const ended of call.ends.values()) {
      if (ended === undefined) return undefined;
      newest = Math.max(newest ?? ended, ended);
    }
    return newest;
  }
}
