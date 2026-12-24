import {
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream-tools";
import { REMEMBERED } from "./agent-work-remembered";
import { openCount, type Work } from "./agent-work-state";

export interface CallWork {
  readonly scope: readonly string[];
  forgottenRunning: number;
  readonly counts: Record<AgentStreamSubagentState, number>;
  held: number;
  readonly ends: Map<string, number | undefined>;
  forgottenEnded: boolean;
}

export function runningIn(call: CallWork): number {
  return call.counts.pending + call.counts.running;
}

export class CallsWork {
  readonly #calls = new Map<string, CallWork>();
  readonly #touched = new Map<string, string>();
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

  clear(): void {
    this.#calls.clear();
    this.#touched.clear();
    this.#relisted.clear();
  }

  touch(toolCallId: string): void {
    if (!this.#touched.has(toolCallId)) this.#touched.set(toolCallId, this.#shown(toolCallId));
  }

  relist(toolCallId: string): void {
    this.#relisted.add(toolCallId);
  }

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

  #shown(toolCallId: string): string {
    return JSON.stringify([this.status(toolCallId) ?? null, this.endedAt(toolCallId) ?? null]);
  }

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

  become(work: Work, state: AgentStreamSubagentState): void {
    const call = this.#calls.get(work.toolCallId);
    if (call === undefined) return;
    call.counts[work.state] -= 1;
    call.counts[state] += 1;
    if (agentStreamSubagentEnded(state)) call.ends.set(work.id, work.endedAt);
  }

  endForgotten(call: CallWork): void {
    call.counts.incomplete += runningIn(call);
    call.counts.pending = 0;
    call.counts.running = 0;
    call.forgottenEnded = true;
  }

  released(work: Work): void {
    const call = this.#calls.get(work.toolCallId);
    if (call === undefined) return;
    call.held -= 1;
    if (work.child) call.forgottenRunning += openCount(work.state);
  }

  handedOver(toolCallId: string): void {
    const before = this.#calls.get(toolCallId);
    if (before !== undefined) before.held -= 1;
  }

  status(toolCallId: string): AgentStreamToolStatus | undefined {
    const call = this.#calls.get(toolCallId);
    if (call === undefined) return undefined;
    if (runningIn(call) > 0) return "in_progress";
    if (call.counts.failed > 0) return "failed";
    return call.counts.incomplete > 0 ? "incomplete" : "completed";
  }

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

export function takesNextRun(resumeAt: number, endAt: number): boolean {
  return resumeAt > endAt;
}

export class PendingResumes {
  readonly #byChild = new Map<string, { readonly toolCallId: string; readonly at: number }[]>();
  #count = 0;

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
