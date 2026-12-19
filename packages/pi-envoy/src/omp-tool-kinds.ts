// Oh My Pi's table of kinds: what each call's arguments, each result's details and each to-do list
// say, as the contract's views, read from Oh My Pi's own structured records.
import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts";
import { askFormQuestion } from "./ask-form-question";
import { agentStreamDiff, type FileChange } from "./line-diff";

/**
 * Oh My Pi's tool names to the contract's kinds, as Oh My Pi's own ACP mapper reads them
 * (`mapToolKind` in `modes/acp/acp-event-mapper.ts` at the pinned release), with Legion's own:
 * `todo` keeps the to-do list, `task` starts subagents, and `ask` waits on a form in the terminal.
 */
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

/** A scheme-qualified subject (`xd://`, `agent://`, `local://`) names no local file, so a `write` to
 *  one edits no file the view could draw. */
const INTERNAL_URL = /^[a-z][a-z0-9+.-]*:\/\//i;

/** The journal entry a person's edit of the to-do list appends, its `data.phases` the whole list. */
const USER_TODO_EDIT = "user_todo_edit";

export function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

export function capLine(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars);
}

/** The first line of `value` that holds words, trimmed. */
export function firstLine(value: string): string {
  return (
    value
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "") ?? value.trim()
  );
}

/** The kind of an Oh My Pi tool call. */
export function ompToolKind(name: string, args?: unknown): AgentStreamToolKind {
  if (name === "write" && INTERNAL_URL.test(text(fields(args)?.path) ?? "")) return "other";
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other";
}

/** An `eval` call's cells as Oh My Pi's ACP mapper shows them (`buildEvalStartText`). */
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

/** What a call's arguments say, by its kind, from the arguments as Oh My Pi holds them. */
export function callView(name: string, raw: unknown): AgentStreamToolCallView | undefined {
  const args = fields(raw);
  if (args === undefined) return undefined;
  const pathArgument = text(args.path);
  switch (ompToolKind(name, args)) {
    case "execute": {
      const command = name === "eval" ? evalText(args) : text(args.command);
      if (command === undefined) return undefined;
      const cwd = text(args.cwd);
      return { command: capLine(command), kind: "execute", ...(cwd && { cwd: capLine(cwd) }) };
    }
    case "read":
      return pathArgument === undefined ? undefined : { kind: "read", path: capLine(pathArgument) };
    case "edit": {
      if (pathArgument === undefined) return undefined;
      const filePath = capLine(pathArgument);
      // The replace form gives the old and the new text; the patch forms give a patch.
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
      return { kind: "search", query: capLine(query), ...(scope && { path: capLine(scope) }) };
    }
    case "fetch": {
      const url = text(args.url);
      return url === undefined ? undefined : { kind: "fetch", url: capLine(url) };
    }
    case "question": {
      const html = text(args.html);
      const question = html === undefined ? undefined : askFormQuestion(html);
      return question === undefined ? undefined : { kind: "question", question };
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
            title: capAgentStreamText(firstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars),
            ...(agent && { agent: capLine(agent) }),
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

/** A to-do list's phases as the contract's plan, each task an entry that keeps its phase. */
function planOf(phases: unknown): AgentStreamPlan | undefined {
  if (!Array.isArray(phases)) return undefined;
  const { planEntryChars } = AGENT_STREAM_TOOL_LIMITS;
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
        content: capAgentStreamText(content, planEntryChars),
        // Oh My Pi's statuses are the contract's; one this build does not know reads as pending,
        // as Oh My Pi's own ACP mapper reads it.
        status: AGENT_STREAM_PLAN_STATUSES.find((status) => status === task.status) ?? "pending",
        ...(name && { phase: capAgentStreamText(name, planEntryChars) }),
        ...(blocker && { blocker: capAgentStreamText(blocker, planEntryChars) }),
      });
    }
  }
  const capped = capAgentStreamList(entries, AGENT_STREAM_TOOL_LIMITS.planEntries);
  return {
    entries: capped.items,
    ...(capped.omitted !== undefined && { omitted: capped.omitted }),
  };
}

/** The whole list a `todo` result's details hold after the call, or undefined for a read-only
 *  `view` and for any other shape (`todoResultPhases` in Oh My Pi's `session-entries.ts`). */
export function todoPlan(details: unknown): AgentStreamPlan | undefined {
  const found = fields(details);
  return found === undefined || found.op === "view" ? undefined : planOf(found.phases);
}

/** The plan a journal entry records whole, with the call that wrote it where a call did. */
export interface PlanSnapshot {
  readonly plan: AgentStreamPlan;
  readonly toolCallId?: string;
}

export const EMPTY_PLAN: PlanSnapshot = { plan: { entries: [] } };

/** The to-do list a journal entry holds whole, as Oh My Pi's own resume reads it
 *  (`todoSnapshotPhases`): a successful `todo` result's, or a person's edit of the list. */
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

/** The files an edit's result changed, as Oh My Pi's ACP mapper reads them
 *  (`extractDiffToolCallContent`): each per-file result, else the details, with its text before
 *  and after. A snapshot Oh My Pi pruned for size gives no diff. */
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
    changes.push({ after, before, path: capLine(filePath) });
  }
  return changes;
}

/** What only a call's result says, by its kind, from the result's own details. */
export function resultView(
  name: string,
  message: Record<string, unknown>
): AgentStreamToolResultView | undefined {
  const details = fields(message.details);
  if (details === undefined) return undefined;
  switch (ompToolKind(name)) {
    case "execute": {
      // Oh My Pi records a command's exit code only when it is not zero.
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
      return plan === undefined ? undefined : { kind: "plan", plan };
    }
    case "subagent": {
      if (!Array.isArray(details.progress)) return undefined;
      const children = details.progress.flatMap((raw) => {
        const id = text(fields(raw)?.id);
        return id === undefined ? [] : [capLine(id)];
      });
      const capped = capAgentStreamList(children, AGENT_STREAM_TOOL_LIMITS.subagentTasks);
      return {
        children: capped.items,
        kind: "subagent",
        ...(capped.omitted !== undefined && { omitted: capped.omitted }),
      };
    }
    default:
      return undefined;
  }
}
