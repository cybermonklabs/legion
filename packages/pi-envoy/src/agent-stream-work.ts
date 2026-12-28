import path from "node:path";
import {
  AGENT_STREAM_PLAN_STATUSES,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream";
import { fields } from "./transcript-messages";

export const SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";
export const SUBAGENT_PROGRESS = "task:subagent:progress";

const PROGRESS_INTERVAL_MS = 1_000;

const ENDS = new Map<unknown, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["failed", "failed"],
  ["aborted", "incomplete"],
]);

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function snapshotPhases(raw: unknown): unknown[] | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom" && entry.customType === "user_todo_edit") {
    const phases = fields(entry.data)?.phases;
    return Array.isArray(phases) ? phases : undefined;
  }
  const message = entry?.type === "message" ? fields(entry.message) : undefined;
  if (message?.role !== "toolResult" || message.toolName !== "todo" || message.isError) {
    return undefined;
  }
  const details = fields(message.details);
  if (details === undefined || details.op === "view") return undefined;
  return Array.isArray(details.phases) ? details.phases : undefined;
}

export function latestPlan(branch: readonly unknown[]): AgentStreamPlanEntry[] {
  const phases = branch.findLast((entry) => snapshotPhases(entry) !== undefined);
  const entries: AgentStreamPlanEntry[] = [];
  for (const raw of snapshotPhases(phases) ?? []) {
    const phase = fields(raw);
    const name = text(phase?.name);
    for (const item of Array.isArray(phase?.tasks) ? phase.tasks : []) {
      const task = fields(item);
      const content = text(task?.content);
      const status = AGENT_STREAM_PLAN_STATUSES.find((known) => known === task?.status);
      if (content === undefined || status === undefined) continue;
      const blocker = text(task?.blocker);
      entries.push({
        content,
        status,
        ...(name !== undefined && { phase: name }),
        ...(blocker !== undefined && { blocker }),
      });
    }
  }
  return entries;
}

export interface SessionSubagentsDeps {
  readonly publish: (subagents: readonly AgentStreamSubagent[]) => void;
  readonly sessionFile: () => string | undefined;
}

export class SessionSubagents {
  readonly #deps: SessionSubagentsDeps;
  readonly #rows = new Map<string, AgentStreamSubagent>();
  #timer: Timer | undefined;
  #publishedAt = Number.NEGATIVE_INFINITY;

  constructor(deps: SessionSubagentsDeps) {
    this.#deps = deps;
  }

  list(): AgentStreamSubagent[] {
    return [...this.#rows.values()];
  }

  lifecycle(data: unknown): void {
    const frame = fields(data);
    const id = text(frame?.id);
    if (frame === undefined || id === undefined) return;
    const row = this.#rows.get(id);
    const title = text(frame.description) ?? row?.title ?? id;
    if (frame.status === "started") {
      const sessionFile = text(frame.sessionFile);
      const parent = this.#deps.sessionFile();
      if (sessionFile !== undefined && parent !== undefined) {
        if (`${path.dirname(sessionFile)}.jsonl` !== parent) return;
      }
      const agent = text(frame.agent);
      this.#rows.set(id, {
        id,
        title,
        state: "running",
        ...(agent !== undefined && { agent }),
        startedAt: Date.now(),
      });
    } else {
      const state = ENDS.get(frame.status);
      if (row === undefined || state === undefined) return;
      const { activity: _activity, ...rest } = row;
      this.#rows.set(id, { ...rest, title, state, endedAt: Date.now() });
    }
    this.#publish();
  }

  progress(data: unknown): void {
    const progress = fields(fields(data)?.progress);
    const id = text(progress?.id);
    const row = id === undefined ? undefined : this.#rows.get(id);
    if (progress === undefined || row === undefined || agentStreamSubagentEnded(row)) return;
    const tool = text(progress.currentTool);
    const detail = (text(progress.currentToolIntent) ?? text(progress.currentToolArgs))
      ?.trim()
      .split("\n", 1)[0];
    const { activity: _activity, toolCount: _toolCount, ...rest } = row;
    const toolCount = progress.toolCount;
    this.#rows.set(row.id, {
      ...rest,
      title: text(progress.description) ?? row.title,
      ...(tool !== undefined && { activity: detail ? `${tool}: ${detail}` : tool }),
      ...(Number.isSafeInteger(toolCount) && (toolCount as number) >= 0
        ? { toolCount: toolCount as number }
        : row.toolCount !== undefined && { toolCount: row.toolCount }),
    });
    if (this.#timer !== undefined) return;
    const wait = this.#publishedAt + PROGRESS_INTERVAL_MS - Date.now();
    if (wait <= 0) {
      this.#publish();
      return;
    }
    this.#timer = setTimeout(() => this.#publish(), wait);
    this.#timer.unref?.();
  }

  clear(): void {
    this.#rows.clear();
    this.#publish();
  }

  stop(): void {
    clearTimeout(this.#timer);
    this.#timer = undefined;
  }

  #publish(): void {
    this.stop();
    this.#publishedAt = Date.now();
    this.#deps.publish(this.list());
  }
}

export interface SessionWorkDeps {
  readonly publish: (
    plan: readonly AgentStreamPlanEntry[],
    subagents: readonly AgentStreamSubagent[]
  ) => void;
  readonly sessionFile: () => string | undefined;
}

export class SessionWork {
  readonly #deps: SessionWorkDeps;
  readonly #subagents: SessionSubagents;
  #plan: readonly AgentStreamPlanEntry[] = [];
  #clearedPlan: string | undefined;

  constructor(deps: SessionWorkDeps) {
    this.#deps = deps;
    this.#subagents = new SessionSubagents({
      publish: () => this.publish(),
      sessionFile: deps.sessionFile,
    });
  }

  publish(): void {
    this.#deps.publish(this.#plan, this.#subagents.list());
  }

  restore(branch: readonly unknown[], moved: boolean): void {
    if (moved) this.#clearedPlan = undefined;
    this.#plan = this.#shownPlan(latestPlan(branch));
    if (moved) this.#subagents.clear();
    else this.publish();
  }

  messageEnded(message: unknown): void {
    const entry = { type: "message", message };
    if (snapshotPhases(entry) === undefined) return;
    this.#plan = this.#shownPlan(latestPlan([entry]));
    this.publish();
  }

  turnStarted(branch: readonly unknown[]): void {
    const plan = latestPlan(branch);
    const finished = plan.every(({ status }) => status === "completed" || status === "abandoned");
    if (plan.length > 0 && finished) this.#clearedPlan = JSON.stringify(plan);
    this.#plan = this.#shownPlan(plan);
    this.publish();
  }

  lifecycle(data: unknown): void {
    this.#subagents.lifecycle(data);
  }

  progress(data: unknown): void {
    this.#subagents.progress(data);
  }

  stop(): void {
    this.#subagents.stop();
  }

  #shownPlan(plan: AgentStreamPlanEntry[]): AgentStreamPlanEntry[] {
    return JSON.stringify(plan) === this.#clearedPlan ? [] : plan;
  }
}
