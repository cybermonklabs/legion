import path from "node:path";
import {
  AGENT_STREAM_PLAN_STATUSES,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts/agent-stream";
import { grownFold } from "@legion/pi-shared/grown-fold";
import { readOnce } from "@legion/pi-shared/read-once";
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
  ["cancelled", "incomplete"],
]);

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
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

function turnInput(raw: unknown): "person" | "custom" | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom_message") return entry.startedTurn === true ? "custom" : undefined;
  return entry?.type === "message" && fields(entry.message)?.role === "user" ? "person" : undefined;
}

function reply(raw: unknown): unknown {
  const entry = fields(raw);
  const role = entry?.type === "message" ? fields(entry.message)?.role : undefined;
  return role === "assistant" || role === "toolResult" ? role : undefined;
}

type Frame = Readonly<Record<string, unknown>>;

export interface RecordedEnd {
  readonly id: string;
  readonly state: AgentStreamSubagentState;
}

export function recordedEnd(job: unknown): RecordedEnd | undefined {
  const end = fields(job);
  const id = text(end?.agentId) ?? text(end?.agentUrlId) ?? text(end?.jobId) ?? text(end?.id);
  const state = ENDS.get(end?.status);
  return id === undefined || state === undefined ? undefined : { id, state };
}

type TimedEnd = RecordedEnd & { readonly at?: unknown; readonly took?: unknown };

function runOf(
  end: TimedEnd,
  startedAt: number,
  recordedAt: number
): { readonly startedAt: number; readonly endedAt: number } {
  const took = finite(end.took);
  const endedAt = Math.min(
    finite(end.at) ?? (took === undefined ? recordedAt : startedAt + took),
    recordedAt
  );
  return { endedAt, startedAt: took === undefined ? Math.min(startedAt, endedAt) : endedAt - took };
}

interface ChildRecord {
  readonly at: number;
  readonly turn: boolean;
  readonly activation: boolean;
  readonly starts: readonly Frame[];
  readonly ends: readonly TimedEnd[];
  readonly jobs?: object;
}

const list = (value: unknown): unknown[] => (Array.isArray(value) ? value : []);

const jobEnds = readOnce((holder) => {
  const details = fields(fields(holder)?.details);
  const proc = fields(details?.proc);
  const killed = proc?.op === "cancel" ? proc : undefined;
  const report = fields(holder)?.toolName === "write" ? killed : details;
  const jobs = list(report?.jobs).map(fields);
  const ids = new Set(jobs.map((job) => job?.id));
  const jobless = list(report?.cancelled).map(fields);
  return [...jobs, ...jobless.filter((agent) => !ids.has(agent?.id))].flatMap((job): TimedEnd[] => {
    const end = (job?.type ?? "task") === "task" ? recordedEnd(job) : undefined;
    return end === undefined ? [] : [{ ...end, at: job?.settledAtMs, took: job?.durationMs }];
  });
});

const taskChildren = readOnce((message) => {
  const details = fields(fields(message)?.details);
  const parentToolCallId = fields(message)?.toolCallId;
  const starts = new Map<string, Frame>();
  const ends = new Map<string, TimedEnd>();
  for (const raw of list(details?.progress)) {
    const item = fields(raw);
    const id = text(item?.id);
    if (id === undefined) continue;
    starts.set(id, { id, agent: item?.agent, description: item?.description, parentToolCallId });
    const end = recordedEnd(item);
    if (end !== undefined) ends.set(id, { ...end, took: item?.durationMs });
  }
  for (const raw of list(details?.results)) {
    const result = fields(raw);
    const id = text(result?.id);
    if (id === undefined) continue;
    starts.set(id, { id, agent: result?.agent, parentToolCallId, ...starts.get(id) });
    const succeeded = result?.exitCode === 0 && text(result.error) === undefined;
    const status = result?.aborted === true ? "aborted" : succeeded ? "completed" : "failed";
    const end = recordedEnd({ id, status });
    if (end !== undefined) ends.set(id, { ...end, took: result?.durationMs });
  }
  return { starts: [...starts.values()], ends: [...ends.values()] };
});

function stamp(raw: unknown): number | undefined {
  return finite(Date.parse(text(fields(raw)?.timestamp) ?? ""));
}

function childRecord(raw: unknown, last: unknown): ChildRecord | undefined {
  const entry = fields(raw);
  const input = turnInput(raw);
  const turn = input === "person" || (input === "custom" && reply(last) !== "toolResult");
  const activation = entry?.type === "custom" && entry.customType === "session_activation";
  const message = entry?.type === "message" ? fields(entry.message) : undefined;
  const result = message?.role === "toolResult" ? message : undefined;
  const task = result?.toolName === "task" ? taskChildren(result) : undefined;
  const jobs =
    entry?.type === "custom_message" && entry.customType === "async-result"
      ? entry
      : result?.toolName === "wait" || result?.toolName === "write"
        ? result
        : undefined;
  if (!turn && !activation && task === undefined && jobs === undefined) return undefined;
  return {
    at: stamp(raw) ?? Date.now(),
    turn,
    activation,
    starts: task?.starts ?? [],
    ends: task?.ends ?? [],
    ...(jobs !== undefined && { jobs }),
  };
}

const childRecords = grownFold<{ records: ChildRecord[]; last: unknown }>(
  () => ({ records: [], last: undefined }),
  (walk, raw) => {
    const record = childRecord(raw, walk.last);
    if (record !== undefined) walk.records.push(record);
    if (reply(raw) !== undefined) walk.last = raw;
  }
);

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

interface PlanSnapshot {
  readonly plan: readonly AgentStreamPlanEntry[];
  readonly followed: boolean;
}

export function latestPlan(branch: readonly unknown[]): PlanSnapshot {
  let followed = false;
  let custom = false;
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const phases = snapshotPhases(branch[index]);
    const role = reply(branch[index]);
    if (role !== undefined || phases !== undefined) {
      followed ||= custom && role !== "toolResult";
      custom = false;
    }
    if (phases !== undefined) return { plan: planOf(phases), followed };
    const input = turnInput(branch[index]);
    followed ||= input === "person";
    custom ||= input === "custom";
  }
  return { plan: [], followed: false };
}

function finished(plan: readonly AgentStreamPlanEntry[]): boolean {
  return (
    plan.length > 0 && plan.every(({ status }) => status === "completed" || status === "abandoned")
  );
}

export interface HostAgent {
  readonly id: string;
  readonly sessionFile: string | null;
  readonly status?: string;
  readonly createdAt?: number;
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
    if (frame.status === "started" && !this.#accepted.has(id)) {
      const sessionFile = text(frame.sessionFile);
      const folder = this.#folder();
      if (this.#deps.hostMoved?.()) return;
      if (sessionFile !== undefined && folder !== undefined && !sessionFile.startsWith(folder)) {
        return;
      }
    }
    const now = Date.now();
    const row =
      frame.status === "started"
        ? this.#start(frame, now)
        : this.#end(id, recordedEnd(frame)?.state, now, frame.description);
    if (row !== undefined) this.#publish();
  }

  restore(records: readonly ChildRecord[], agents: readonly HostAgent[]): AgentStreamSubagent[] {
    const folder = this.#folder();
    const host = new Map<string, HostAgent>();
    for (const agent of agents) {
      if (folder !== undefined && agent.sessionFile?.startsWith(folder)) host.set(agent.id, agent);
    }
    const file = (id: unknown) => (folder === undefined ? undefined : `${folder}${text(id)}.jsonl`);
    const turnRunning = this.#turnRunning;
    const children = new Map<string, AgentStreamSubagent>();
    const runBefore = new Map<string, number | undefined>();
    const noted = (row: AgentStreamSubagent | undefined) => {
      if (row !== undefined) children.set(row.id, row);
    };
    const settle = (at: number) => {
      for (const { id, state } of this.list()) {
        if (state === "running" && host.get(id)?.status !== "running") {
          noted(this.#end(id, "incomplete", at));
        }
      }
    };
    for (const record of records) {
      if (record.activation) settle(record.at);
      if (record.turn) this.turnStarted();
      for (const start of record.starts) {
        const id = text(start.id);
        if (id !== undefined) runBefore.set(id, children.get(id)?.startedAt);
        noted(this.#start({ ...start, sessionFile: file(id) }, record.at));
      }
      const jobs =
        record.jobs !== undefined && this.list().some(({ state }) => state === "running")
          ? jobEnds(record.jobs)
          : undefined;
      for (const end of [...record.ends, ...(jobs ?? [])]) {
        const row = this.#rows.get(end.id);
        if (row?.state !== "running" || row.startedAt === undefined) continue;
        const { startedAt, endedAt } = runOf(end, row.startedAt, record.at);
        if (startedAt <= (runBefore.get(end.id) ?? Number.NEGATIVE_INFINITY)) continue;
        this.#rows.set(end.id, { ...row, startedAt });
        noted(this.#end(end.id, end.state, endedAt));
      }
    }
    for (const { id, sessionFile, status, createdAt } of host.values()) {
      if (status !== "running" || this.#rows.get(id)?.state === "running") continue;
      noted(this.#start({ id, sessionFile }, createdAt ?? Date.now()));
    }
    settle(Date.now());
    this.#endedIn.clear();
    for (const row of this.#rows.values()) {
      if (agentStreamSubagentEnded(row)) this.#endedIn.set(row.id, this.#turn);
    }
    this.#turnRunning = turnRunning;
    return [...children.values()];
  }

  drawn(records: readonly ChildRecord[], agents: readonly HostAgent[]): AgentStreamSubagent[] {
    const replay = new SessionSubagents({ ...this.#deps, publish: () => undefined });
    return replay.restore(records, agents).filter(({ id }) => !this.#accepted.has(id));
  }

  #folder(): string | undefined {
    const parent = this.#deps.sessionFile();
    return parent === undefined ? undefined : `${parent.replace(/\.jsonl$/, "")}${path.sep}`;
  }

  #start(frame: Frame, at: number): AgentStreamSubagent | undefined {
    const id = text(frame.id);
    if (id === undefined) return undefined;
    const row = this.#rows.get(id);
    const sessionFile = text(frame.sessionFile);
    const agent = text(frame.agent);
    const toolCallId = text(frame.parentToolCallId) ?? row?.toolCallId;
    const transcriptCursor =
      sessionFile !== undefined && this.#deps.sessionFile() !== undefined
        ? this.#deps.transcriptCursor?.(sessionFile)
        : undefined;
    const next: AgentStreamSubagent = {
      id,
      title: text(frame.description) ?? row?.title ?? id,
      state: "running",
      ...(agent !== undefined && { agent }),
      startedAt: at,
      ...(transcriptCursor !== undefined && { transcriptCursor }),
      ...(toolCallId !== undefined && { toolCallId }),
    };
    this.#rows.set(id, next);
    this.#accepted.add(id);
    this.#endedIn.delete(id);
    return next;
  }

  #end(
    id: string,
    state: AgentStreamSubagentState | undefined,
    at: number,
    description?: unknown
  ): AgentStreamSubagent | undefined {
    const row = this.#rows.get(id);
    if (row === undefined || state === undefined) return undefined;
    const { activity: _activity, ...rest } = row;
    const next = { ...rest, title: text(description) ?? row.title, state, endedAt: at };
    this.#rows.set(id, next);
    this.#endedIn.set(id, this.#turnRunning ? this.#turn : this.#turn + 1);
    return next;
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

  forget(): void {
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#rows.clear();
    this.#endedIn.clear();
    this.#accepted.clear();
    this.#deps.cleared?.();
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
    subagents: readonly AgentStreamSubagent[],
    children?: readonly AgentStreamSubagent[]
  ) => void;
  readonly sessionFile: () => string | undefined;
  readonly hostMoved?: SessionSubagentsDeps["hostMoved"];
  readonly failed: (action: SessionWorkAction, error: unknown) => void;
  readonly transcriptCursor?: SessionSubagentsDeps["transcriptCursor"];
  readonly cleared?: SessionSubagentsDeps["cleared"];
  readonly agents?: () => readonly HostAgent[];
}

export class SessionWork {
  readonly #deps: SessionWorkDeps;
  readonly #subagents: SessionSubagents;
  readonly #failing = new Set<SessionWorkAction>();
  #known: readonly AgentStreamPlanEntry[] = [];
  #plan: readonly AgentStreamPlanEntry[] = [];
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

  publish(children?: readonly AgentStreamSubagent[]): void {
    this.#attempt("publish", () =>
      this.#deps.publish(this.#plan, this.#subagents.list(), children)
    );
  }

  switching(reason: unknown): void {
    this.#switchReason = reason;
  }

  restore(branch: () => readonly unknown[], moved: boolean): void {
    const fork = moved && this.#switchReason === "fork";
    if (moved) this.#switchReason = undefined;
    if (moved && !fork) {
      this.#clearedPlan = undefined;
      this.#known = [];
      this.#subagents.forget();
    }
    let read: readonly unknown[] | undefined;
    const entries = () => (read ??= branch());
    const { plan, followed } = this.#latest(entries);
    if (followed && finished(plan)) this.#clearedPlan = JSON.stringify(plan);
    this.#show(plan);
    const children = fork
      ? undefined
      : this.#attempt("read", () => {
          const records = childRecords(entries()).records;
          const agents = this.#deps.agents?.() ?? [];
          return moved
            ? this.#subagents.restore(records, agents)
            : this.#subagents.drawn(records, agents);
        });
    this.publish(children);
  }

  refresh(branch: () => readonly unknown[]): void {
    this.#show(this.#latest(branch).plan);
    this.publish();
  }

  messageEnded(message: unknown): void {
    const phases = snapshotPhases({ type: "message", message });
    if (phases === undefined) return;
    this.#show(planOf(phases));
    this.publish();
  }

  turnStarted(branch: () => readonly unknown[]): void {
    const { plan } = this.#latest(branch);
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

  heard(channel: string, data: unknown): void {
    if (channel === SUBAGENT_LIFECYCLE) this.lifecycle(data);
    else if (channel === SUBAGENT_PROGRESS) this.progress(data);
  }

  progress(data: unknown): void {
    this.#subagents.progress(data);
  }

  stop(): void {
    this.#subagents.stop();
  }

  #latest(branch: () => readonly unknown[]): PlanSnapshot {
    const read = this.#attempt("read", () => latestPlan(branch()));
    return read ?? { plan: this.#known, followed: false };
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

  #show(plan: readonly AgentStreamPlanEntry[]): void {
    this.#known = plan;
    const json = JSON.stringify(plan);
    if (json !== this.#clearedPlan) this.#clearedPlan = undefined;
    this.#plan = json === this.#clearedPlan ? [] : plan;
  }
}
