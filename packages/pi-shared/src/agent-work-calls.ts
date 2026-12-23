import {
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream-tools";
import { REMEMBERED } from "./agent-work-remembered";
import { openCount, type Work } from "./agent-work-state";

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

/**
 * The work each call of a session started, for `AgentWork`, by the call, in the order the module
 * first heard of each: how many of its pieces stand in each state and when each ended, so the
 * call's status and end come from its work, and the calls the current event changed, for the
 * adapter to draw again (`takeMoved`).
 */
export class CallsWork {
  readonly #calls = new Map<string, CallWork>();
  /** Each call the current event changed the work of, with its status and end before the event,
   *  as `JSON.stringify` writes the pair. */
  readonly #touched = new Map<string, string>();
  /** Each call the current event lists again whatever its status: the end of its work moved. */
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
    this.#touched.clear();
    this.#relisted.clear();
  }

  /** Notes, before the current event changes the work of the call `toolCallId`, the status and
   *  end the call had. */
  touch(toolCallId: string): void {
    if (!this.#touched.has(toolCallId)) this.#touched.set(toolCallId, this.#shown(toolCallId));
  }

  /** Lists the call `toolCallId` again for the current event, whose status may stay as it was. */
  relist(toolCallId: string): void {
    this.#relisted.add(toolCallId);
  }

  /** The calls whose status or end the current event changed, then those it listed again, each
   *  once, and starts the next event afresh. */
  takeMoved(): string[] {
    const moved = [...this.#touched].flatMap(([toolCallId, before]) =>
      this.#shown(toolCallId) === before ? [] : [toolCallId]
    );
    for (const toolCallId of this.#relisted) {
      if (!moved.includes(toolCallId)) moved.push(toolCallId);
    }
    this.#touched.clear();
    this.#relisted.clear();
    return moved;
  }

  /** The status and end the result of the call `toolCallId` shows, as one key. */
  #shown(toolCallId: string): string {
    return JSON.stringify([this.status(toolCallId) ?? null, this.endedAt(toolCallId) ?? null]);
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

  /** A later call resumed a child whose run the call `toolCallId` ran before
   *  (`AgentWork.resumed`): the call no longer holds that piece of its work by id. */
  handedOver(toolCallId: string): void {
    const before = this.#calls.get(toolCallId);
    if (before !== undefined) before.held -= 1;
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

/** Whether a message to a child dated `resumeAt` takes the child's next run from the run an end
 *  dated `endAt` ended: one dated at or before that end sent its message to that run, as the
 *  records of one file read in order say of a message and an end, one at the end's own
 *  millisecond among them, as Codex records a `followup_task` and the interrupt that ends the run
 *  it went to. The one rule of `AgentWork.resumed`, read at once or after the end. */
export function takesNextRun(resumeAt: number, endAt: number): boolean {
  return resumeAt > endAt;
}

/**
 * The calls that sent a child a message that runs it again, by the child, oldest first, read
 * before the child's own records gave an end of the run before (`AgentWork.resumed`): the first
 * one that end leaves the next run to (`takesNextRun`) takes it then, as read after that end it
 * would have taken it at once, and each before it sent its message to the run that end ended.
 * Past `REMEMBERED` calls of all children together, the child kept longest lets go of its oldest
 * call, so no child loses the call its next end needs to a bound of its own.
 */
export class PendingResumes {
  readonly #byChild = new Map<string, { readonly toolCallId: string; readonly at: number }[]>();
  #count = 0;

  /** The call `toolCallId` sent the child `id` such a message at `at`. */
  keep(id: string, toolCallId: string, at: number): void {
    const kept = this.#byChild.get(id);
    if (kept === undefined) this.#byChild.set(id, [{ at, toolCallId }]);
    else kept.push({ at, toolCallId });
    this.#count += 1;
    if (this.#count <= REMEMBERED) return;
    const [oldest] = this.#byChild;
    if (oldest === undefined) return;
    oldest[1].shift();
    this.#count -= 1;
    if (oldest[1].length === 0) this.#byChild.delete(oldest[0]);
  }

  /** The child `id`'s records ended a run of it at `at`: the call kept that takes its next run,
   *  where one does, with each kept before it let go of. */
  take(
    id: string,
    at: number | undefined
  ): { readonly toolCallId: string; readonly at: number } | undefined {
    const kept = this.#byChild.get(id);
    if (kept === undefined || at === undefined) return undefined;
    const next = kept.findIndex((resume) => takesNextRun(resume.at, at));
    const resume = kept[next];
    const taken = next === -1 ? kept.length : next + 1;
    kept.splice(0, taken);
    this.#count -= taken;
    if (kept.length === 0) this.#byChild.delete(id);
    return resume;
  }

  clear(): void {
    this.#byChild.clear();
    this.#count = 0;
  }
}
