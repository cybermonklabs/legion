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

export const PLAN_REREAD_MS = 100;

export function endsEval(message: unknown): boolean {
  const result = fields(message);
  return result?.role === "toolResult" && result.toolName === "eval";
}

export function runsTodoCommand(input: string): boolean {
  return /^\/todo[\s:]/.test(input);
}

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

function startsTurn(raw: unknown): boolean {
  const entry = fields(raw);
  if (entry?.type === "custom_message") return entry.startedTurn === true;
  return entry?.type === "message" && fields(entry.message)?.role === "user";
}

function newestSnapshot(branch: readonly unknown[]): {
  readonly phases: readonly unknown[];
  readonly followed: boolean;
} {
  let followed = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const phases = snapshotPhases(branch[index]);
    if (phases !== undefined) return { phases, followed };
    followed ||= startsTurn(branch[index]);
  }
  return { phases: [], followed: false };
}

function planOf(phases: readonly unknown[]): AgentStreamPlanEntry[] {
  const entries: AgentStreamPlanEntry[] = [];
  for (const raw of phases) {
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

export function latestPlan(branch: readonly unknown[]): AgentStreamPlanEntry[] {
  return planOf(newestSnapshot(branch).phases);
}

function finished(plan: readonly AgentStreamPlanEntry[]): boolean {
  return (
    plan.length > 0 && plan.every(({ status }) => status === "completed" || status === "abandoned")
  );
}

export interface SessionSubagentsDeps {
  readonly publish: (subagents: readonly AgentStreamSubagent[]) => void;
  readonly sessionFile: () => string | undefined;
}

export class SessionSubagents {
  readonly #deps: SessionSubagentsDeps;
  readonly #rows = new Map<string, AgentStreamSubagent>();
  readonly #endedIn = new Map<string, number>();
  readonly #accepted = new Set<string>();
  #turn = 0;
  #turnRunning = false;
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
      if (!this.#accepted.has(id) && sessionFile !== undefined && parent !== undefined) {
        if (`${path.dirname(sessionFile)}.jsonl` !== parent) return;
      }
      this.#accepted.add(id);
      const agent = text(frame.agent);
      this.#rows.set(id, {
        id,
        title,
        state: "running",
        ...(agent !== undefined && { agent }),
        startedAt: Date.now(),
      });
      this.#endedIn.delete(id);
    } else {
      const state = ENDS.get(frame.status);
      if (row === undefined || state === undefined) return;
      const { activity: _activity, ...rest } = row;
      this.#rows.set(id, { ...rest, title, state, endedAt: Date.now() });
      this.#endedIn.set(id, this.#turnRunning ? this.#turn : this.#turn + 1);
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

  turnStarted(): void {
    this.#turn += 1;
    this.#turnRunning = true;
    for (const [id, turn] of this.#endedIn) {
      if (turn >= this.#turn) continue;
      this.#rows.delete(id);
      this.#endedIn.delete(id);
    }
  }

  turnEnded(): void {
    this.#turnRunning = false;
  }

  clear(): void {
    this.#rows.clear();
    this.#endedIn.clear();
    this.#accepted.clear();
    this.#publish();
  }

  stop(): void {
    for (const row of this.#rows.values()) {
      if (agentStreamSubagentEnded(row)) continue;
      const { activity: _activity, ...rest } = row;
      this.#rows.set(row.id, { ...rest, state: "incomplete", endedAt: Date.now() });
    }
    this.#publish();
  }

  #publish(): void {
    clearTimeout(this.#timer);
    this.#timer = undefined;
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
  #switchReason: unknown;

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

  switching(reason: unknown): void {
    this.#switchReason = reason;
  }

  restore(branch: readonly unknown[], moved: boolean): void {
    const kept = !moved || this.#switchReason === "fork";
    if (moved) this.#switchReason = undefined;
    if (!kept) this.#clearedPlan = undefined;
    const { phases, followed } = newestSnapshot(branch);
    const plan = planOf(phases);
    if (followed && finished(plan)) this.#clearedPlan = JSON.stringify(plan);
    this.#show(plan);
    if (kept) this.publish();
    else this.#subagents.clear();
  }

  refresh(branch: readonly unknown[]): void {
    this.#show(latestPlan(branch));
    this.publish();
  }

  messageEnded(message: unknown): void {
    const phases = snapshotPhases({ type: "message", message });
    if (phases === undefined) return;
    this.#show(planOf(phases));
    this.publish();
  }

  turnStarted(branch: readonly unknown[]): void {
    const plan = latestPlan(branch);
    if (finished(plan)) this.#clearedPlan = JSON.stringify(plan);
    this.#show(plan);
    this.#subagents.turnStarted();
    this.publish();
  }

  turnEnded(): void {
    this.#subagents.turnEnded();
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

  #show(plan: AgentStreamPlanEntry[]): void {
    const json = JSON.stringify(plan);
    if (json !== this.#clearedPlan) this.#clearedPlan = undefined;
    this.#plan = json === this.#clearedPlan ? [] : plan;
  }
}
