import { Buffer } from "node:buffer";
import { createHash } from "node:crypto";
import path from "node:path";
import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
  capAgentStreamText,
} from "@legion/contracts/agent-stream";
import type { AgentStreamPlan } from "@legion/contracts/agent-stream-tools";
import { agentStreamPlan } from "@legion/pi-shared/agent-stream-tools";
import { grownFold } from "@legion/pi-shared/grown-fold";
import { fields } from "./transcript-messages";

export const SUBAGENT_LIFECYCLE = "task:subagent:lifecycle";
export const SUBAGENT_PROGRESS = "task:subagent:progress";

const PROGRESS_INTERVAL_MS = 1_000;
const TOOL_ID_MAX_CHARS = 256;
const EMPTY_PLAN: AgentStreamPlan = { entries: [] };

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

function copyText(value: string): string {
  return Buffer.from(value, "utf16le").toString("utf16le");
}

function copyWorkText(value: string): string {
  return copyText(capAgentStreamText(value, AGENT_STREAM_WORK_LIMITS.textChars));
}

export function copiedToolCallId(value: unknown): string | undefined {
  return typeof value === "string" && value.length <= TOOL_ID_MAX_CHARS && value.trim() !== ""
    ? copyText(value)
    : undefined;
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
  const phases = details.phases;
  return Array.isArray(phases) ? phases : undefined;
}

function startsTurn(raw: unknown): boolean {
  const entry = fields(raw);
  if (entry?.type === "custom_message") return entry.startedTurn === true;
  return entry?.type === "message" && fields(entry.message)?.role === "user";
}

export function planOfPhases(phases: readonly unknown[] | undefined): AgentStreamPlanEntry[] {
  const entries: AgentStreamPlanEntry[] = [];
  for (const raw of phases ?? []) {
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

const snapshotPresence = new WeakMap<object, boolean>();

function isPlanSnapshot(entry: object): boolean {
  const known = snapshotPresence.get(entry);
  if (known !== undefined) return known;
  const present = snapshotPhases(entry) !== undefined;
  snapshotPresence.set(entry, present);
  return present;
}

interface PlansBefore {
  readonly before: Map<string, number>;
  length: number;
  latest: number;
  followed: boolean;
}

export const plansBefore = grownFold<PlansBefore>(
  () => ({ before: new Map(), length: 0, latest: -1, followed: false }),
  (plans, raw) => {
    if (typeof raw === "object" && raw !== null) {
      const message = fields(fields(raw)?.message);
      const toolCallId =
        message?.role === "toolResult" ? copiedToolCallId(message.toolCallId) : undefined;
      const snapshot = isPlanSnapshot(raw);
      const followed = !snapshot && plans.latest >= 0 && (plans.followed || startsTurn(raw));
      if (toolCallId !== undefined) plans.before.set(toolCallId, plans.latest);
      if (snapshot) plans.latest = plans.length;
      plans.followed = followed;
    }
    plans.length += 1;
  }
);

export function planAt(branch: readonly unknown[], index: number): readonly AgentStreamPlanEntry[] {
  return index < 0 ? [] : planOfPhases(snapshotPhases(branch[index]));
}

interface PlanSnapshot {
  readonly plan: readonly AgentStreamPlanEntry[];
  readonly followed: boolean;
}

export function latestPlan(branch: readonly unknown[]): PlanSnapshot {
  const { latest, followed } = plansBefore(branch);
  return { plan: planAt(branch, latest), followed };
}

function finished(plan: readonly AgentStreamPlanEntry[]): boolean {
  return (
    plan.length > 0 && plan.every(({ status }) => status === "completed" || status === "abandoned")
  );
}

export interface SessionSubagentsDeps {
  readonly publish: (subagents: readonly AgentStreamSubagent[]) => void;
  readonly sessionFile: () => string | undefined;
  readonly hostMoved?: () => boolean;
  readonly transcriptCursor?: (sessionFile: string) => string | undefined;
  readonly cleared?: () => void;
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
    const description = text(frame.description);
    const title =
      description === undefined ? (row?.title ?? copyWorkText(id)) : copyWorkText(description);
    if (frame.status === "started") {
      const sessionFile = text(frame.sessionFile);
      const parent = this.#deps.sessionFile();
      if (!this.#accepted.has(id)) {
        if (this.#deps.hostMoved?.()) return;
        if (sessionFile !== undefined && parent !== undefined) {
          if (`${path.dirname(sessionFile)}.jsonl` !== parent) return;
        }
      }
      this.#accepted.add(id);
      const agent = text(frame.agent);
      const transcriptCursor =
        sessionFile !== undefined && parent !== undefined
          ? this.#deps.transcriptCursor?.(sessionFile)
          : undefined;
      this.#rows.set(id, {
        id,
        title,
        state: "running",
        ...(agent !== undefined && { agent }),
        startedAt: Date.now(),
        ...(transcriptCursor !== undefined && { transcriptCursor }),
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
    const description = text(progress.description);
    const { activity: _activity, toolCount: _toolCount, ...rest } = row;
    const toolCount = progress.toolCount;
    this.#rows.set(row.id, {
      ...rest,
      title: description === undefined ? row.title : copyWorkText(description),
      ...(tool !== undefined && { activity: copyWorkText(detail ? `${tool}: ${detail}` : tool) }),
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
    this.#deps.cleared?.();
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
  readonly publish: (
    plan: readonly AgentStreamPlanEntry[],
    subagents: readonly AgentStreamSubagent[]
  ) => void;
  readonly sessionFile: () => string | undefined;
  readonly hostMoved?: SessionSubagentsDeps["hostMoved"];
  readonly failed: (action: SessionWorkAction, error: unknown) => void;
  readonly transcriptCursor?: SessionSubagentsDeps["transcriptCursor"];
  readonly cleared?: SessionSubagentsDeps["cleared"];
}

export class SessionWork {
  readonly #deps: SessionWorkDeps;
  readonly #subagents: SessionSubagents;
  readonly #failing = new Set<SessionWorkAction>();
  #known = EMPTY_PLAN;
  #knownFinished = false;
  #knownDigest: string | undefined;
  #plan = EMPTY_PLAN;
  #clearedPlan: string | undefined;
  #switchReason: unknown;

  constructor(deps: SessionWorkDeps) {
    this.#deps = deps;
    this.#subagents = new SessionSubagents({
      publish: () => this.publish(),
      sessionFile: deps.sessionFile,
      hostMoved: () => this.#switchReason !== "fork" && deps.hostMoved?.() === true,
      transcriptCursor: deps.transcriptCursor,
      cleared: deps.cleared,
    });
  }

  publish(): void {
    this.#attempt("publish", () => {
      const { entries, omitted } = this.#plan;
      const plan = entries.slice();
      plan.length += omitted ?? 0;
      this.#deps.publish(plan, this.#subagents.list());
    });
  }

  switching(reason: unknown): void {
    this.#switchReason = reason;
  }

  restore(branch: () => readonly unknown[], moved: boolean): void {
    const kept = !moved || this.#switchReason === "fork";
    if (moved) this.#switchReason = undefined;
    if (!kept) {
      this.#clearedPlan = undefined;
      this.#known = EMPTY_PLAN;
      this.#knownFinished = false;
      this.#knownDigest = undefined;
    }
    const read = this.#latest(branch);
    this.#show(read?.plan, read?.followed);
    if (kept) this.publish();
    else this.#subagents.clear();
  }

  refresh(branch: () => readonly unknown[]): void {
    this.#show(this.#latest(branch)?.plan);
    this.publish();
  }

  messageEnded(message: unknown): void {
    const phases = snapshotPhases({ type: "message", message });
    if (phases === undefined) return;
    this.#show(planOfPhases(phases));
    this.publish();
  }

  turnStarted(branch: () => readonly unknown[]): void {
    this.#show(this.#latest(branch)?.plan, true);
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

  #latest(branch: () => readonly unknown[]): PlanSnapshot | undefined {
    return this.#attempt("read", () => latestPlan(branch()));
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

  #show(plan: readonly AgentStreamPlanEntry[] | undefined, clearFinished = false): void {
    if (plan !== undefined) {
      const digest = createHash("sha256").update(JSON.stringify(plan)).digest("hex");
      const capped = agentStreamPlan(plan);
      this.#known = {
        ...capped,
        entries: capped.entries.map(({ blocker, content, phase, status }) => ({
          content: copyText(content),
          status,
          ...(phase !== undefined && { phase: copyText(phase) }),
          ...(blocker !== undefined && { blocker: copyText(blocker) }),
        })),
      };
      this.#knownFinished = finished(plan);
      this.#knownDigest = digest;
    }
    if (clearFinished && this.#knownFinished) this.#clearedPlan = this.#knownDigest;
    if (this.#knownDigest !== this.#clearedPlan) this.#clearedPlan = undefined;
    this.#plan = this.#clearedPlan === undefined ? this.#known : EMPTY_PLAN;
  }
}
