import path from "node:path";
import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
  isAgentStreamPlanFrame,
} from "@legion/contracts/agent-stream";
import { workEntry } from "@legion/pi-shared/agent-stream";
import type { SessionReducer } from "@legion/pi-shared/pi-types";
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

/** A session's to-do list as the live view sends it. */
export interface SessionPlan {
  /** Its first tasks, within `AGENT_STREAM_WORK_LIMITS` and `PLAN_MAX_BYTES` of JSON. */
  readonly entries: readonly AgentStreamPlanEntry[];
  /** How many tasks follow those. */
  readonly omitted: number;
  /** Whether it has a task and each one, the omitted ones too, is completed or abandoned. */
  readonly finished: boolean;
}

/** The most bytes of JSON a session's stored to-do list takes: 50 tasks of 100 ASCII characters fit. */
export const PLAN_MAX_BYTES = 8 * 1024;

const NO_PLAN: SessionPlan = { entries: [], omitted: 0, finished: false };

function planOf(phases: readonly unknown[]): SessionPlan {
  const entries: AgentStreamPlanEntry[] = [];
  let bytes = 0;
  let omitted = 0;
  let open = false;
  for (const raw of phases) {
    const phase = fields(raw);
    const name = text(phase?.name);
    for (const item of Array.isArray(phase?.tasks) ? phase.tasks : []) {
      const task = fields(item);
      const content = text(task?.content);
      const status = AGENT_STREAM_PLAN_STATUSES.find((known) => known === task?.status);
      if (content === undefined || status === undefined) continue;
      open ||= status !== "completed" && status !== "abandoned";
      if (omitted > 0 || entries.length === AGENT_STREAM_WORK_LIMITS.planEntries) {
        omitted += 1;
        continue;
      }
      const blocker = text(task?.blocker);
      const entry = workEntry({
        content,
        status,
        ...(name !== undefined && { phase: name }),
        ...(blocker !== undefined && { blocker }),
      });
      bytes += Buffer.byteLength(JSON.stringify(entry)) + 1;
      if (bytes > PLAN_MAX_BYTES) omitted = 1;
      else entries.push(entry);
    }
  }
  return { entries, omitted, finished: entries.length > 0 && !open };
}

/** A branch's newest to-do list, and whether a turn started on the branch after it. */
export interface NewestPlan {
  readonly plan: SessionPlan;
  readonly followed: boolean;
}

/**
 * The branch's newest to-do list (a `todo` result that is no view and no error, or a person's
 * edit), cut to what the live view sends before it is stored. So the state never passes
 * `PLAN_MAX_BYTES` and its few other fields, and a resumed session reads the list a full read gives.
 */
export const TODO_PLAN: SessionReducer<
  { plan: SessionPlan | null; followed: boolean },
  NewestPlan
> = {
  id: "pi-envoy.todo-plan",
  version: 1,
  scope: "path",
  retains: `the branch's newest to-do list as the live view sends it (its first ${AGENT_STREAM_WORK_LIMITS.planEntries} tasks at most, within ${PLAN_MAX_BYTES} bytes), how many tasks that leaves out, whether every task ended, and whether a turn started after it`,
  init: () => ({ plan: null, followed: false }),
  step(state, entry) {
    const phases = snapshotPhases(entry);
    if (phases !== undefined) {
      state.plan = planOf(phases);
      state.followed = false;
    } else if (state.plan !== null && !state.followed) {
      state.followed = startsTurn(entry);
    }
  },
  read: ({ plan, followed }) => ({ plan: plan ?? NO_PLAN, followed }),
  validate(state): state is { plan: SessionPlan | null; followed: boolean } {
    const stored = fields(state);
    if (typeof stored?.followed !== "boolean") return false;
    if (stored.plan === null) return true;
    const plan = fields(stored.plan);
    return (
      typeof plan?.finished === "boolean" &&
      typeof plan.omitted === "number" &&
      isAgentStreamPlanFrame({
        v: AGENT_STREAM_PROTOCOL,
        kind: "plan",
        seq: 0,
        entries: plan.entries,
        omitted: plan.omitted,
      })
    );
  },
};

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

export type SessionWorkAction = "read" | "publish";

export interface SessionWorkDeps {
  readonly publish: (plan: SessionPlan, subagents: readonly AgentStreamSubagent[]) => void;
  readonly sessionFile: () => string | undefined;
  readonly failed: (action: SessionWorkAction, error: unknown) => void;
}

export class SessionWork {
  readonly #deps: SessionWorkDeps;
  readonly #subagents: SessionSubagents;
  readonly #failing = new Set<SessionWorkAction>();
  #known: SessionPlan = NO_PLAN;
  #plan: SessionPlan = NO_PLAN;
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
    this.#attempt("publish", () => this.#deps.publish(this.#plan, this.#subagents.list()));
  }

  switching(reason: unknown): void {
    this.#switchReason = reason;
  }

  restore(newest: () => NewestPlan, moved: boolean): void {
    const kept = !moved || this.#switchReason === "fork";
    if (moved) this.#switchReason = undefined;
    if (!kept) {
      this.#clearedPlan = undefined;
      this.#known = NO_PLAN;
    }
    const { plan, followed } = this.#latest(newest);
    if (followed && plan.finished) this.#clearedPlan = JSON.stringify(plan);
    this.#show(plan);
    if (kept) this.publish();
    else this.#subagents.clear();
  }

  refresh(newest: () => NewestPlan): void {
    this.#show(this.#latest(newest).plan);
    this.publish();
  }

  messageEnded(message: unknown): void {
    const phases = snapshotPhases({ type: "message", message });
    if (phases === undefined) return;
    this.#show(planOf(phases));
    this.publish();
  }

  turnStarted(newest: () => NewestPlan): void {
    const { plan } = this.#latest(newest);
    if (plan.finished) this.#clearedPlan = JSON.stringify(plan);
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

  #latest(newest: () => NewestPlan): NewestPlan {
    return this.#attempt("read", newest) ?? { plan: this.#known, followed: false };
  }

  #attempt<Result>(action: SessionWorkAction, run: () => Result): Result | undefined {
    try {
      const result = run();
      this.#failing.delete(action);
      return result;
    } catch (error) {
      if (!this.#failing.has(action)) this.#deps.failed(action, error);
      this.#failing.add(action);
      return undefined;
    }
  }

  #show(plan: SessionPlan): void {
    this.#known = plan;
    const json = JSON.stringify(plan);
    if (json !== this.#clearedPlan) this.#clearedPlan = undefined;
    this.#plan = json === this.#clearedPlan ? NO_PLAN : plan;
  }
}
