import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamStartedChild,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  agentStreamChildrenView,
  agentStreamFirstLine,
  agentStreamPlanUpdate,
  agentStreamQuestionView,
  capAgentStreamLine,
  capAgentStreamList,
  capAgentStreamPlan,
  capAgentStreamText,
} from "@legion/contracts";
import { askFormQuestions } from "./ask-form-question";
import { agentStreamDiff, type FileChange } from "./line-diff";

const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  ask: "question",
  ast_grep: "search",
  bash: "execute",
  edit: "edit",
  eval: "execute",
  exec: "execute",
  fetch: "fetch",
  glob: "search",
  grep: "search",
  read: "read",
  shell: "execute",
  task: "subagent",
  todo: "plan",
  web_search: "fetch",
  write: "edit",
};

const INTERNAL_URL = /^[a-z][a-z0-9+.-]*:\/\//i;

const USER_TODO_EDIT = "user_todo_edit";

export function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

export function ompToolKind(name: string, args?: unknown): AgentStreamToolKind {
  if (name === "write" && INTERNAL_URL.test(text(fields(args)?.path) ?? "")) return "other";
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other";
}

function evalText(args: Record<string, unknown>): string | undefined {
  const cells = Array.isArray(args.cells)
    ? args.cells
    : typeof args.code === "string"
      ? [args]
      : [];
  const lines: string[] = [];
  for (const raw of cells) {
    const cell = fields(raw);
    const code = text(cell?.code);
    if (cell === undefined || code === undefined) continue;
    const language = text(cell.language) ?? "?";
    const title = text(cell.title);
    lines.push(title === undefined ? `[${language}]` : `[${language}] ${title}`, code);
  }
  return lines.length === 0 ? undefined : lines.join("\n");
}

export function callView(name: string, raw: unknown): AgentStreamToolCallView | undefined {
  const args = fields(raw);
  if (args === undefined) return undefined;
  const pathArgument = text(args.path);
  switch (ompToolKind(name, args)) {
    case "execute": {
      const command = name === "eval" ? evalText(args) : text(args.command);
      if (command === undefined) return undefined;
      const cwd = text(args.cwd);
      return {
        command: capAgentStreamLine(command),
        kind: "execute",
        ...(cwd && { cwd: capAgentStreamLine(cwd) }),
      };
    }
    case "read":
      return pathArgument === undefined
        ? undefined
        : { kind: "read", path: capAgentStreamLine(pathArgument) };
    case "edit": {
      if (pathArgument === undefined) return undefined;
      const filePath = capAgentStreamLine(pathArgument);
      const diff =
        typeof args.old_string === "string" && typeof args.new_string === "string"
          ? agentStreamDiff([{ after: args.new_string, before: args.old_string, path: filePath }])
          : undefined;
      return { kind: "edit", path: filePath, ...(diff && { diff }) };
    }
    case "search": {
      const query =
        name === "glob" ? pathArgument : text(name === "ast_grep" ? args.pat : args.pattern);
      if (query === undefined) return undefined;
      const scope = name === "glob" ? undefined : pathArgument;
      return {
        kind: "search",
        query: capAgentStreamLine(query),
        ...(scope && { path: capAgentStreamLine(scope) }),
      };
    }
    case "fetch": {
      const url = text(args.url);
      return url === undefined ? undefined : { kind: "fetch", url: capAgentStreamLine(url) };
    }
    case "question": {
      const html = text(args.html);
      return html === undefined ? undefined : agentStreamQuestionView(askFormQuestions(html));
    }
    case "subagent": {
      const items = Array.isArray(args.tasks) ? args.tasks : text(args.task) ? [args] : [];
      const tasks = items.flatMap((item) => {
        const task = fields(item);
        const words = text(task?.task);
        if (words === undefined) return [];
        const agent = text(task?.agent) ?? text(args.agent);
        return [
          {
            title: capAgentStreamText(
              agentStreamFirstLine(words),
              AGENT_STREAM_TOOL_LIMITS.entryChars
            ),
            ...(agent && { agent: capAgentStreamLine(agent) }),
          },
        ];
      });
      if (tasks.length === 0) return undefined;
      const capped = capAgentStreamList(tasks, AGENT_STREAM_TOOL_LIMITS.subagentTasks);
      return {
        kind: "subagent",
        tasks: capped.items,
        ...(capped.omitted !== undefined && { omitted: capped.omitted }),
      };
    }
    default:
      return undefined;
  }
}

function planOf(phases: unknown): AgentStreamPlan | undefined {
  if (!Array.isArray(phases)) return undefined;
  const entries: AgentStreamPlanEntry[] = [];
  for (const raw of phases) {
    const phase = fields(raw);
    if (phase === undefined || !Array.isArray(phase.tasks)) continue;
    const name = text(phase.name);
    for (const item of phase.tasks) {
      const task = fields(item);
      const content = text(task?.content);
      if (task === undefined || content === undefined) continue;
      const blocker = text(task.blocker);
      entries.push({
        content,
        status: AGENT_STREAM_PLAN_STATUSES.find((status) => status === task.status) ?? "pending",
        ...(name && { phase: name }),
        ...(blocker && { blocker }),
      });
    }
  }
  return capAgentStreamPlan(entries);
}

export function todoPlan(details: unknown): AgentStreamPlan | undefined {
  const found = fields(details);
  return found === undefined || found.op === "view" ? undefined : planOf(found.phases);
}

export interface PlanSnapshot {
  readonly plan: AgentStreamPlan;
  readonly toolCallId?: string;
}

export const EMPTY_PLAN: PlanSnapshot = { plan: { entries: [] } };

export function planSnapshot(raw: unknown): PlanSnapshot | undefined {
  const entry = fields(raw);
  if (entry?.type === "custom" && entry.customType === USER_TODO_EDIT) {
    const plan = planOf(fields(entry.data)?.phases);
    return plan && { plan };
  }
  if (entry?.type !== "message") return undefined;
  const message = fields(entry.message);
  if (message?.role !== "toolResult" || message.toolName !== "todo" || message.isError === true) {
    return undefined;
  }
  const plan = todoPlan(message.details);
  const toolCallId = text(message.toolCallId);
  return plan && { plan, ...(toolCallId && { toolCallId }) };
}

export function planBefore(branch: readonly unknown[], toolCallId: string): AgentStreamPlan {
  const result = branch.findLastIndex((raw) => {
    const entry = fields(raw);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    return message?.role === "toolResult" && message.toolCallId === toolCallId;
  });
  const before = result === -1 ? branch.length : result;
  for (let index = before - 1; index >= 0; index -= 1) {
    const snapshot = planSnapshot(branch[index]);
    if (snapshot !== undefined) return snapshot.plan;
  }
  return EMPTY_PLAN.plan;
}

function editChanges(details: Record<string, unknown>): FileChange[] {
  const entries = Array.isArray(details.perFileResults) ? details.perFileResults : [details];
  const changes: FileChange[] = [];
  for (const raw of entries) {
    const entry = fields(raw);
    const filePath = text(entry?.path);
    if (entry === undefined || filePath === undefined) continue;
    if (entry.isError === true || entry.snapshotsPruned === true) continue;
    const before = typeof entry.oldText === "string" ? entry.oldText : undefined;
    const after = typeof entry.newText === "string" ? entry.newText : undefined;
    if (before === undefined && after === undefined) continue;
    changes.push({ after, before, path: capAgentStreamLine(filePath) });
  }
  return changes;
}

export interface ResultRecords {
  readonly planBefore: () => AgentStreamPlan | undefined;
  readonly startedChild: (id: string) => AgentStreamStartedChild | undefined;
}

export function resultView(
  name: string,
  message: Record<string, unknown>,
  records: ResultRecords
): AgentStreamToolResultView | undefined {
  const details = fields(message.details);
  if (details === undefined) return undefined;
  switch (ompToolKind(name)) {
    case "execute": {
      const { exitCode } = details;
      return typeof exitCode === "number" && Number.isSafeInteger(exitCode)
        ? { exitCode, kind: "execute" }
        : undefined;
    }
    case "edit": {
      const diff = agentStreamDiff(editChanges(details));
      return diff === undefined ? undefined : { diff, kind: "edit" };
    }
    case "plan": {
      const plan = message.isError === true ? undefined : todoPlan(details);
      if (plan === undefined) return undefined;
      const previous = records.planBefore();
      return previous === undefined
        ? { kind: "plan", plan }
        : agentStreamPlanUpdate(previous, plan);
    }
    case "subagent": {
      if (!Array.isArray(details.progress)) return undefined;
      return agentStreamChildrenView(
        details.progress.flatMap((raw) => {
          const id = text(fields(raw)?.id);
          return id === undefined ? [] : [id];
        }),
        records.startedChild
      );
    }
    default:
      return undefined;
  }
}
