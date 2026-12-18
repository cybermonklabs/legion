import { readFile } from "node:fs/promises";
import path from "node:path";
import {
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamSubagentState,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  agentStreamSubagentToEvict,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts";
import type {
  AgentStreamHostCall,
  AgentStreamHostImage,
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
  AgentStreamToolResultFields,
} from "@legion/pi-shared/agent-stream";
import { askFormQuestion } from "./ask-form-question";
import { agentStreamDiff, type FileChange } from "./line-diff";
import { transcriptHistoryStart, transcriptMessages } from "./transcript-messages";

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

/** Oh My Pi's prefix for an image its session file keeps in its blob store, not inline. */
const BLOB_REFERENCE = "blob:";

/** The journal entry Oh My Pi appends as each call starts (`TOOL_EXECUTION_START_CUSTOM_TYPE`). */
const TOOL_EXECUTION_START = "tool_execution_start";

/** The journal entry Oh My Pi appends when its process ends (`session_exit`). */
const SESSION_EXIT = "session_exit";

/** The message Oh My Pi delivers a background job's end in (`ASYNC_RESULT_MESSAGE_TYPE`). */
const ASYNC_RESULT = "async-result";

/** The journal entry a person's edit of the to-do list appends, its `data.phases` the whole list. */
const USER_TODO_EDIT = "user_todo_edit";

function fields(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function capLine(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars);
}

/** The first line of `value` that holds words, trimmed. */
function firstLine(value: string): string {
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
function callView(name: string, raw: unknown): AgentStreamToolCallView | undefined {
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
function todoPlan(details: unknown): AgentStreamPlan | undefined {
  const found = fields(details);
  return found === undefined || found.op === "view" ? undefined : planOf(found.phases);
}

/** The plan a journal entry records whole, with the call that wrote it where a call did. */
interface PlanSnapshot {
  readonly plan: AgentStreamPlan;
  readonly toolCallId?: string;
}

const EMPTY_PLAN: PlanSnapshot = { plan: { entries: [] } };

/** The to-do list a journal entry holds whole, as Oh My Pi's own resume reads it
 *  (`todoSnapshotPhases`): a successful `todo` result's, or a person's edit of the list. */
function planSnapshot(raw: unknown): PlanSnapshot | undefined {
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
function resultView(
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

/** The key an image's cursor names its message by: a tool result by its call, any other message
 *  by its role and time. */
function imageOwner(message: Record<string, unknown>): string | undefined {
  if (message.role === "toolResult") {
    const toolCallId = text(message.toolCallId);
    return toolCallId === undefined ? undefined : `r:${toolCallId}`;
  }
  return typeof message.role === "string" && isTime(message.timestamp)
    ? `m:${message.role}:${message.timestamp}`
    : undefined;
}

/** The inline base64 bytes of an image part, and its type. */
function inlineImage(
  raw: unknown
): { readonly data: string; readonly mimeType: string } | undefined {
  const part = fields(raw);
  if (part?.type !== "image") return undefined;
  const data = text(part.data);
  const mimeType = text(part.mimeType);
  return data === undefined || mimeType === undefined || data.startsWith(BLOB_REFERENCE)
    ? undefined
    : { data, mimeType };
}

/** The entries of an Oh My Pi session file's active branch, root first: the path from its last
 *  entry back through each parent. */
function sessionBranch(jsonl: string): unknown[] {
  const byId = new Map<string, Record<string, unknown>>();
  let leaf: Record<string, unknown> | undefined;
  for (const line of jsonl.split("\n")) {
    if (line.trim() === "") continue;
    let entry: Record<string, unknown> | undefined;
    try {
      entry = fields(JSON.parse(line));
    } catch {
      continue;
    }
    const id = text(entry?.id);
    if (entry === undefined || id === undefined || entry.type === "session") continue;
    byId.set(id, entry);
    leaf = entry;
  }
  const branch: unknown[] = [];
  for (let entry = leaf; entry !== undefined; ) {
    branch.push(entry);
    const parent = text(entry.parentId);
    entry = parent === undefined ? undefined : byId.get(parent);
    // A cycle in a damaged file ends the walk.
    if (branch.length > byId.size) break;
  }
  return branch.reverse();
}

/** The file Oh My Pi keeps a subagent's own session in: beside the parent's file, in the directory
 *  named after it (`<session dir>/<child id>.jsonl`). Undefined for an id that is no plain name. */
function childSessionFile(sessionFile: string, id: string): string | undefined {
  if (!sessionFile.endsWith(".jsonl") || path.basename(id) !== id || id.startsWith(".")) {
    return undefined;
  }
  return path.join(sessionFile.slice(0, -".jsonl".length), `${id}.jsonl`);
}

const PROGRESS_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  aborted: "failed",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

const JOB_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  cancelled: "failed",
  completed: "completed",
  failed: "failed",
  running: "running",
};

function stateIn(
  table: Readonly<Record<string, AgentStreamSubagentState>>,
  status: unknown
): AgentStreamSubagentState | undefined {
  return typeof status === "string" && Object.hasOwn(table, status) ? table[status] : undefined;
}

/** How far along a state is: a record that says less than a child's state already says is older
 *  than what set it, since Oh My Pi's live progress runs ahead of what its journal writes. */
function rank(state: AgentStreamSubagentState): number {
  return state === "pending" ? 0 : state === "running" ? 1 : 2;
}

/** What a child does now, in one line: the call it runs, else its newest words, else its last
 *  call. Oh My Pi lists both its recent output and its recent calls newest first. */
function activityOf(progress: Record<string, unknown>): string | undefined {
  const output = Array.isArray(progress.recentOutput) ? text(progress.recentOutput[0]) : undefined;
  const last = fields(Array.isArray(progress.recentTools) ? progress.recentTools[0] : undefined);
  const said =
    text(progress.currentToolIntent) ??
    text(progress.currentTool) ??
    output ??
    text(last?.intent) ??
    text(last?.tool);
  return said === undefined
    ? undefined
    : capAgentStreamText(firstLine(said), AGENT_STREAM_TOOL_LIMITS.activityChars);
}

/** A child's last calls, oldest first, from Oh My Pi's newest-first list of its finished calls,
 *  which keeps only whether each failed (`recentTools`): what a child's card shows until the
 *  child's own session file is read (`branchCalls`). */
function recentCallsOf(recentTools: unknown): AgentStreamSubagentCall[] | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return recentTools
    .slice(0, AGENT_STREAM_TOOL_LIMITS.recentCalls)
    .flatMap((raw): AgentStreamSubagentCall[] => {
      const call = fields(raw);
      const toolName = text(call?.tool);
      if (call === undefined || toolName === undefined) return [];
      const intent = text(call.intent);
      return [
        {
          kind: ompToolKind(toolName),
          status: call.isError === true ? "failed" : "completed",
          toolName: capLine(toolName),
          ...(intent && { title: capLine(firstLine(intent)) }),
        },
      ];
    })
    .reverse();
}

/** What a list of finished calls holds of the calls Oh My Pi reports in `recentTools`, as a key
 *  that changes when one more finishes. */
function recentKey(recentTools: unknown): string | undefined {
  if (!Array.isArray(recentTools)) return undefined;
  return JSON.stringify(recentTools.map((raw) => [fields(raw)?.tool, fields(raw)?.endMs]));
}

/** A background job's state: Oh My Pi's job statuses, and `incomplete` for a job whose session
 *  ended with no record of its end. */
type JobState = "running" | "completed" | "failed" | "incomplete";

const JOB_ENDS: Readonly<Record<string, JobState>> = {
  cancelled: "failed",
  completed: "completed",
  failed: "failed",
  running: "running",
};

function jobStateIn(status: unknown): JobState | undefined {
  return typeof status === "string" && Object.hasOwn(JOB_ENDS, status)
    ? JOB_ENDS[status]
    : undefined;
}

function jobStatus(state: JobState): AgentStreamToolStatus {
  return state === "running" ? "in_progress" : state;
}

/** The background job a call's result names (`details.async`): Oh My Pi's own terminal and ACP
 *  mapper keep such a call in progress while its state is `running`, and settle it on the job's
 *  end (`interactive-mode.ts`, `acp-event-mapper.ts` at the pinned release). */
function asyncOf(details: unknown): { readonly job: string; readonly state: JobState } | undefined {
  const found = fields(fields(details)?.async);
  const job = text(found?.jobId);
  const state = jobStateIn(found?.state);
  return job === undefined || state === undefined ? undefined : { job, state };
}

/** Each background job's state as the session's records say it; a job's end, once a record
 *  gives it, is final. */
class JobLedger {
  readonly #states = new Map<string, JobState>();

  note(job: string, state: JobState): void {
    const held = this.#states.get(job);
    if (held === undefined || held === "running") this.#states.set(job, state);
  }

  /** The jobs an `async-result` message or a `wait` result reports (Oh My Pi's job snapshots). */
  noteSnapshots(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
    for (const item of jobs) {
      const job = fields(item);
      const id = text(job?.jobId) ?? text(job?.id);
      const state = jobStateIn(job?.status);
      if (id !== undefined && state !== undefined) this.note(id, state);
    }
  }

  state(job: string): JobState | undefined {
    return this.#states.get(job);
  }

  running(): string[] {
    return [...this.#states].flatMap(([job, state]) => (state === "running" ? [job] : []));
  }

  /** The session's process ended, and each job still running ended with it. */
  endRunning(): void {
    for (const job of this.running()) this.#states.set(job, "incomplete");
  }
}

/** One finished call of a session's branch, with its status as that session's records give it. */
interface BranchCall {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly intent: string | undefined;
  readonly status: AgentStreamToolStatus;
}

/** Each finished call of `branch`, oldest first: a call whose result names a background job is in
 *  progress until the branch records the job's end. */
function branchCalls(branch: readonly unknown[]): BranchCall[] {
  const jobs = new JobLedger();
  const named = new Map<string, { readonly toolName: string; readonly intent?: string }>();
  const finished: { toolCallId: string; toolName?: string; failed: boolean; job?: string }[] = [];
  for (const raw of branch) {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === SESSION_EXIT) {
      jobs.endRunning();
      continue;
    }
    if (entry?.type === "custom_message" && entry.customType === ASYNC_RESULT) {
      jobs.noteSnapshots(fields(entry.details)?.jobs);
      continue;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message?.role === "assistant" && Array.isArray(message.content)) {
      for (const item of message.content) {
        const part = fields(item);
        const id = text(part?.id);
        const name = text(part?.name);
        if (part?.type !== "toolCall" || id === undefined || name === undefined) continue;
        const intent = text(part.intent);
        named.set(id, { toolName: name, ...(intent && { intent }) });
      }
      continue;
    }
    const toolCallId = text(message?.toolCallId);
    if (message?.role !== "toolResult" || toolCallId === undefined) continue;
    const details = fields(message.details);
    if (message.toolName === "wait") jobs.noteSnapshots(details?.jobs);
    const async = asyncOf(details);
    if (async !== undefined) jobs.note(async.job, async.state);
    const toolName = text(message.toolName);
    finished.push({
      failed: message.isError === true,
      toolCallId,
      ...(toolName && { toolName }),
      ...(async && { job: async.job }),
    });
  }
  return finished.map(({ failed, job, toolCallId, toolName }) => {
    const call = named.get(toolCallId);
    return {
      intent: call?.intent,
      status: failed
        ? "failed"
        : jobStatus(job === undefined ? "completed" : (jobs.state(job) ?? "completed")),
      toolCallId,
      toolName: toolName ?? call?.toolName ?? "tool",
    };
  });
}

interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
  /** The background job the call's result names, apart from a `task` call's. */
  job?: string;
  /** A `task` call's own `details.async` state: running until every background child settles. */
  task?: JobState;
  /** The status its result's frame last went out with. */
  shown?: AgentStreamToolStatus;
}

interface Child {
  /** Oh My Pi's agent id, as its records name it. */
  readonly id: string;
  readonly toolCallId: string;
  readonly title: string;
  readonly agent: string | undefined;
  state: AgentStreamSubagentState;
  outcome?: string;
  startedAt?: number;
  endedAt?: number;
  durationMs?: number;
  toolCount?: number;
  activity?: string;
  recentCalls?: readonly AgentStreamSubagentCall[];
  transcript?: string;
  /** `recentKey` of the newest progress, and whether the child had ended, at the last read of its
   *  own file. */
  readKey?: string;
  /** `recentKey` of its newest progress. */
  progressKey?: string;
  /** Whether its last calls come from its own file, which progress then no longer replaces. */
  callsFromFile?: boolean;
  reading?: boolean;
  readAgain?: boolean;
}

/** A job as the host's own snapshot lists it (`getAsyncJobSnapshot`'s running and recent jobs). */
export interface OmpJob {
  readonly id: string;
  readonly agentId?: string;
  readonly status: string;
  readonly endTime?: number;
}

/** What a session's adapter needs of its host to mint and answer cursors. */
export interface OmpAgentStreamHost {
  /** `AgentStreamPublisher.mintCursor` of the session's publisher. */
  readonly mint: (body: string) => string | undefined;
  /** The session's own file, beside which Oh My Pi keeps each subagent's; undefined where the
   *  session keeps none. */
  readonly sessionFile: () => string | undefined;
  /** The records changed outside any host event: a child's own file was read. */
  readonly changed: () => void;
}

/** What answering a cursor reads, at the moment a viewer asks. */
export interface OmpCursorSource {
  /** The session's active branch, or undefined once its host serves another session. */
  readonly branch: () => readonly unknown[] | undefined;
  /** `AgentStreamPublisher.adapterPage` of the session's publisher. */
  readonly page: (
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined
  ) => AgentStreamHistoryPage;
}

/** The older part of a restored branch whose call starts are read only when a page needs one. */
interface UnreadStarts {
  readonly branch: readonly unknown[];
  /** Entries before this index are not read yet. */
  end: number;
  /** A message stamped before this time may be among them. */
  readonly before: number;
}

/**
 * What one Oh My Pi session's records say of its tool calls beyond their names and text, for its
 * publisher: each call's kind, title, status, times and views (`describer`), its to-do list
 * (`plan`), the subagents it started (`subagents`), the results whose status a later record moved
 * (`takeRedraws`), and the answers to the cursors and images those carry (`answer`, `image`).
 * Everything is read from Oh My Pi's own structured records: the calls' arguments and `intent`,
 * the live `tool_execution_*` events, the journal's `tool_execution_start` entries, each result's
 * `details`, the `async-result` messages and `wait` results, and each child's session file.
 */
export class OmpAgentStreamTools {
  readonly #host: OmpAgentStreamHost;
  readonly #calls = new Map<string, CallRecord>();
  #unread: UnreadStarts | undefined;
  #plan: PlanSnapshot = EMPTY_PLAN;
  readonly #children = new Map<string, Child>();
  /** The children this session started that `#children` no longer keeps. */
  #evicted = 0;
  #jobs = new JobLedger();
  /** The calls whose result names a background job that has not ended yet. */
  readonly #waiting = new Set<string>();
  /** The child whose own rows a page is being built of, so its images name its file, and the
   *  status its own file gives each of its calls. */
  #scope:
    | { readonly child: string; readonly statuses: ReadonlyMap<string, AgentStreamToolStatus> }
    | undefined;

  constructor(host: OmpAgentStreamHost) {
    this.#host = host;
  }

  readonly describer: AgentStreamToolDescriber = {
    call: (call, message, streaming) => this.#describeCall(call, message, streaming),
    // `content` is what the publisher read of the message for its parts: read again, a cold
    // entry's body would come back from Oh My Pi's store a second time.
    images: (message, content) => {
      const found = fields(message);
      return found === undefined ? undefined : this.#images(found, content);
    },
    result: (message, content) => this.#describeResult(message, content),
  };

  /**
   * Reads `branch` again from its start: the call starts of its live part (from `liveStart`, the
   * part the publisher restores) now and those before it when a page asks, its newest to-do list,
   * and every subagent and background job the live part's records report. Behind a compaction's
   * cut Oh My Pi keeps in memory a message's role, tool name and error flag and the newest to-do
   * snapshot whole (`entriesKeptWholeOnPath`), which the to-do walk reads, and a result's details
   * only in its store, so a subagent or a job recorded only there is not read. A child or a job
   * whose session process ended before any record ended it reads `incomplete`. So does one the
   * host's `jobs` (its running and recently ended jobs) no longer lists, and one it lists as
   * ended takes that end, which its `async-result` message has not recorded yet.
   */
  restore(branch: readonly unknown[], liveStart: number, jobs?: readonly OmpJob[]): void {
    this.#calls.clear();
    this.#children.clear();
    this.#evicted = 0;
    this.#jobs = new JobLedger();
    this.#waiting.clear();
    this.#plan = EMPTY_PLAN;
    for (let index = liveStart; index < branch.length; index += 1) this.#noteCall(branch[index]);
    const first = Date.parse(String(fields(branch[liveStart])?.timestamp));
    this.#unread =
      liveStart > 0
        ? {
            before: Number.isFinite(first) ? first : Number.POSITIVE_INFINITY,
            branch,
            end: liveStart,
          }
        : undefined;
    for (let index = branch.length - 1; index >= 0; index -= 1) {
      const snapshot = planSnapshot(branch[index]);
      if (snapshot === undefined) continue;
      this.#plan = snapshot;
      break;
    }
    for (let index = liveStart; index < branch.length; index += 1) {
      this.#noteChildren(branch[index]);
    }
    if (jobs === undefined) return;
    for (const child of this.#children.values()) {
      if (rank(child.state) === 2) continue;
      const job = jobs.find((each) => each.agentId === child.id || each.id === child.id);
      const state = job === undefined ? "incomplete" : stateIn(JOB_STATES, job.status);
      if (state === undefined || state === "running") continue;
      child.state = state;
      if (state !== "incomplete")
        this.#ended(child, isTime(job?.endTime) ? job.endTime : undefined);
      this.#readCalls(child);
    }
    for (const id of this.#jobs.running()) {
      const job = jobs.find((each) => each.id === id);
      this.#jobs.note(id, job === undefined ? "incomplete" : (jobStateIn(job.status) ?? "running"));
    }
  }

  /** One journal entry the session appended after those read. */
  entry(raw: unknown): void {
    this.#noteCall(raw);
    this.#noteChildren(raw);
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) this.#plan = snapshot;
  }

  /** The host's `tool_execution_start`, at `at`. */
  started(toolCallId: string, intent: unknown, at: number): void {
    const call = this.#call(toolCallId);
    call.startedAt ??= at;
    call.intent ??= text(intent);
  }

  /** The host's `tool_execution_update`: a `task` call's progress, while it runs and after it
   *  returned for its background children, or the state of the background job a call's result
   *  names. Whether it was either; the host streams every other call's output through it too. */
  updated(toolCallId: string, toolName: string, partialResult: unknown): boolean {
    const details = fields(partialResult)?.details;
    const moved = this.#noteAsync(toolCallId, toolName, details);
    if (toolName !== "task") return moved;
    this.#noteTask(toolCallId, details, this.#calls.get(toolCallId)?.startedAt);
    return true;
  }

  /** The host's `tool_execution_end`, at `at`. */
  ended(toolCallId: string, toolName: string, result: unknown, isError: boolean, at: number): void {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    const details = fields(result)?.details;
    this.#noteAsync(toolCallId, toolName, details);
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) this.#plan = { plan, toolCallId };
    } else if (toolName === "task") {
      this.#noteTask(toolCallId, details, call.startedAt);
    } else if (toolName === "wait") {
      this.#noteJobs(fields(details)?.jobs);
    }
  }

  /** The calls whose result a frame went out for and whose status a record has moved since, each
   *  once: the publisher shows each again (`redrawResult`). */
  takeRedraws(): string[] {
    const moved: string[] = [];
    for (const toolCallId of this.#waiting) {
      const call = this.#calls.get(toolCallId);
      if (call?.ended === undefined) continue;
      const status = this.#resultStatus(toolCallId, call.ended === "failed");
      if (call.shown !== undefined && call.shown !== status) moved.push(toolCallId);
      if (status !== "in_progress") this.#waiting.delete(toolCallId);
    }
    return moved;
  }

  /** The session's to-do list as its runtime last wrote it: empty where it wrote none. */
  plan(): PlanSnapshot {
    return this.#plan;
  }

  /** The subagents the session started, oldest first, each with a cursor for its own rows where
   *  the session keeps its children's files. */
  subagents(): AgentStreamSubagent[] {
    const sessionFile = this.#host.sessionFile();
    return [...this.#children.values()].map((child) => {
      if (
        child.transcript === undefined &&
        sessionFile !== undefined &&
        childSessionFile(sessionFile, child.id) !== undefined
      ) {
        child.transcript = this.#host.mint(JSON.stringify(["c", child.id]));
      }
      const { transcript } = child;
      return {
        id: capLine(child.id),
        state: child.state,
        title: child.title,
        toolCallId: capLine(child.toolCallId),
        ...(child.agent && { agent: child.agent }),
        ...(child.outcome && { outcome: child.outcome }),
        ...(child.startedAt !== undefined && { startedAt: child.startedAt }),
        ...(child.endedAt !== undefined && { endedAt: child.endedAt }),
        ...(child.toolCount !== undefined && { toolCount: child.toolCount }),
        ...(child.activity && { activity: child.activity }),
        ...(child.recentCalls !== undefined && { recentCalls: child.recentCalls }),
        ...(transcript && { transcript }),
      };
    });
  }

  /** The children the session started that `subagents` no longer lists (`setSubagents`'s
   *  `omitted`). */
  omittedSubagents(): number {
    return this.#evicted;
  }

  /**
   * The answer to a cursor this session minted: a page of a subagent's own rows (`["c", id,
   * end?]`, the newest that fit before the `end`th), each call with the status the child's own
   * file gives it. A child is found among the session's own records and its file beside the
   * session's, never by a path a cursor names. Undefined for any other body.
   */
  async answer(body: string, source: OmpCursorSource): Promise<AgentStreamHistoryPage | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(body);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [kind, child, end, ...rest] = parsed as unknown[];
    if (kind !== "c" || typeof child !== "string" || rest.length > 0) return undefined;
    if (end !== undefined && !isCount(end)) return undefined;
    const branch = await this.#childBranch(child);
    if (branch === undefined) return undefined;
    const { messages } = transcriptMessages(branch, branch.slice(transcriptHistoryStart(branch)));
    this.#scope = {
      child,
      statuses: new Map(branchCalls(branch).map((call) => [call.toolCallId, call.status])),
    };
    try {
      return source.page(end === undefined ? messages : messages.slice(0, end), (start) =>
        this.#host.mint(JSON.stringify(["c", child, start]))
      );
    } finally {
      this.#scope = undefined;
    }
  }

  /** The base64 bytes of the image `locator` names (`#images`), found again among the session's
   *  own records or, for a child's, in its file beside the session's. Undefined for any other
   *  locator and an image the records no longer hold. */
  async image(locator: string, source: OmpCursorSource): Promise<string | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(locator);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [child, owner, part] = parsed as unknown[];
    if (typeof child !== "string" || typeof owner !== "string" || !isCount(part)) return undefined;
    const branch = child === "" ? source.branch() : await this.#childBranch(child);
    return branch === undefined ? undefined : imageIn(branch, owner, part)?.data;
  }

  async #childBranch(id: string): Promise<unknown[] | undefined> {
    const sessionFile = this.#host.sessionFile();
    const file =
      sessionFile === undefined || !this.#children.has(id)
        ? undefined
        : childSessionFile(sessionFile, id);
    if (file === undefined) return undefined;
    try {
      return sessionBranch(await readFile(file, "utf8"));
    } catch {
      return undefined;
    }
  }

  #call(toolCallId: string): CallRecord {
    let call = this.#calls.get(toolCallId);
    if (call === undefined) {
      call = {};
      this.#calls.set(toolCallId, call);
    }
    return call;
  }

  /** A call's start from its journal entry, or its end from its result's. */
  #noteCall(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      const data = fields(entry.data);
      const toolCallId = text(data?.toolCallId);
      if (data === undefined || toolCallId === undefined) return;
      const startedAt = Date.parse(String(data.startedAt));
      const call = this.#call(toolCallId);
      if (Number.isFinite(startedAt)) call.startedAt ??= startedAt;
      call.intent ??= text(data.intent);
      return;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const toolCallId = text(message?.toolCallId);
    if (message?.role !== "toolResult" || toolCallId === undefined) return;
    const call = this.#call(toolCallId);
    if (isTime(message.timestamp)) call.endedAt ??= message.timestamp;
    call.ended ??= message.isError === true ? "failed" : "completed";
  }

  /** A call's record, reading the older part of the branch back for a call stamped there. */
  #callRecord(toolCallId: string, timestamp: unknown): CallRecord | undefined {
    const known = this.#calls.get(toolCallId);
    if (known?.startedAt !== undefined) return known;
    const unread = this.#unread;
    if (unread === undefined || !isTime(timestamp) || timestamp >= unread.before) return known;
    // Newest first, so a page read back from the newest needs only the entries since the last.
    while (unread.end > 0 && this.#calls.get(toolCallId)?.startedAt === undefined) {
      unread.end -= 1;
      this.#noteCall(unread.branch[unread.end]);
    }
    if (unread.end === 0) this.#unread = undefined;
    return this.#calls.get(toolCallId);
  }

  #describeCall(
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean
  ): AgentStreamToolCallFields {
    // A child's page reads the child's calls, which this session's records do not hold.
    const record =
      this.#scope !== undefined
        ? undefined
        : streaming
          ? this.#calls.get(call.id)
          : this.#callRecord(call.id, fields(message)?.timestamp);
    const intent = text(fields(call.part)?.intent) ?? record?.intent;
    const status: AgentStreamToolStatus | undefined =
      record?.ended !== undefined
        ? this.#resultStatus(call.id, record.ended === "failed")
        : record?.startedAt !== undefined
          ? "in_progress"
          : streaming
            ? "pending"
            : this.#scope?.statuses.get(call.id);
    const view = callView(call.name, call.arguments);
    return {
      kind: ompToolKind(call.name, call.arguments),
      ...(intent && { title: intent }),
      ...(status && { status }),
      ...(record?.startedAt !== undefined && { startedAt: record.startedAt }),
      ...(view && { view }),
    };
  }

  #describeResult(raw: unknown, content: unknown): AgentStreamToolResultFields | undefined {
    const message = fields(raw);
    if (message === undefined) return undefined;
    const toolCallId = text(message.toolCallId);
    const scope = this.#scope;
    const record =
      scope === undefined && toolCallId !== undefined ? this.#calls.get(toolCallId) : undefined;
    const endedAt = record?.endedAt ?? (isTime(message.timestamp) ? message.timestamp : undefined);
    const view = resultView(text(message.toolName) ?? "", message);
    const images = this.#images(message, content);
    const failed = message.isError === true;
    let status: AgentStreamToolStatus = failed ? "failed" : "completed";
    if (toolCallId !== undefined && scope !== undefined) {
      status = scope.statuses.get(toolCallId) ?? status;
    } else if (toolCallId !== undefined && record !== undefined) {
      status = this.#resultStatus(toolCallId, failed);
      record.shown = status;
    }
    return {
      status,
      ...(endedAt !== undefined && { endedAt }),
      ...(view && { view }),
      ...(images && { images }),
    };
  }

  /** A message's inline images, in its order, each named by its message and place (and by the
   *  child whose file holds it, on a child's page) for the publisher to list and answer. */
  #images(message: Record<string, unknown>, content: unknown): AgentStreamHostImage[] | undefined {
    const owner = imageOwner(message);
    if (!Array.isArray(content) || owner === undefined) return undefined;
    const images: AgentStreamHostImage[] = [];
    for (let part = 0; part < content.length; part += 1) {
      const image = inlineImage(content[part]);
      if (image === undefined) continue;
      images.push({
        bytes: Buffer.byteLength(image.data, "base64"),
        locator: JSON.stringify([this.#scope?.child ?? "", owner, part]),
        mimeType: image.mimeType,
      });
    }
    return images.length === 0 ? undefined : images;
  }

  /** The status a call's result has now: failed as its error flag says, else, where the result
   *  names a background job, the job's as the records give it, else completed. */
  #resultStatus(toolCallId: string, failed: boolean): AgentStreamToolStatus {
    if (failed) return "failed";
    const call = this.#calls.get(toolCallId);
    if (call?.task !== undefined) return this.#taskStatus(toolCallId, call.task);
    const state = call?.job === undefined ? undefined : this.#jobs.state(call.job);
    return jobStatus(state ?? "completed");
  }

  /** A `task` call's status by its own `details.async` state, and while that says running, by
   *  its children's: in progress until each has ended, then failed where one failed, incomplete
   *  where one ended with no record of its end, else completed, as Oh My Pi's own state turns
   *  once every child's job settles. */
  #taskStatus(toolCallId: string, own: JobState): AgentStreamToolStatus {
    if (own !== "running") return jobStatus(own);
    const children = [...this.#children.values()].filter(
      (child) => child.toolCallId === toolCallId
    );
    if (children.length === 0 || children.some((child) => rank(child.state) < 2)) {
      return "in_progress";
    }
    if (children.some((child) => child.state === "failed")) return "failed";
    return children.some((child) => child.state === "incomplete") ? "incomplete" : "completed";
  }

  /** The background job a call's result or update names (`details.async`). Whether it moved the
   *  job's state. */
  #noteAsync(toolCallId: string, toolName: string, details: unknown): boolean {
    const async = asyncOf(details);
    if (async === undefined) return false;
    const call = this.#call(toolCallId);
    this.#waiting.add(toolCallId);
    if (toolName === "task") {
      const before = call.task;
      if (before === undefined || before === "running") call.task = async.state;
      return call.task !== before;
    }
    call.job = async.job;
    const before = this.#jobs.state(async.job);
    this.#jobs.note(async.job, async.state);
    return this.#jobs.state(async.job) !== before;
  }

  /** The subagents and background jobs a journal entry records: a result's job, a `task` result's
   *  children, the jobs a `wait` result or an `async-result` message reports, and the end of the
   *  session's process. */
  #noteChildren(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === SESSION_EXIT) {
      for (const child of this.#children.values()) {
        if (rank(child.state) < 2) child.state = "incomplete";
      }
      this.#jobs.endRunning();
      return;
    }
    if (entry?.type === "custom_message" && entry.customType === ASYNC_RESULT) {
      this.#noteJobs(fields(entry.details)?.jobs);
      return;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const toolCallId = text(message?.toolCallId);
    if (message?.role !== "toolResult" || toolCallId === undefined) return;
    const toolName = text(message.toolName) ?? "";
    this.#noteAsync(toolCallId, toolName, message.details);
    if (toolName === "wait") {
      this.#noteJobs(fields(message.details)?.jobs);
    } else if (toolName === "task") {
      const details = fields(message.details);
      const took = details?.totalDurationMs;
      const startedAt =
        this.#calls.get(toolCallId)?.startedAt ??
        (isTime(message.timestamp) && isCount(took) ? message.timestamp - took : undefined);
      this.#noteTask(toolCallId, details, startedAt);
    }
  }

  /** A `task` call's details (`TaskToolDetails`): each child's progress, and each one's result
   *  once it ended. */
  #noteTask(toolCallId: string, raw: unknown, startedAt: number | undefined): void {
    const details = fields(raw);
    if (details === undefined) return;
    for (const item of Array.isArray(details.progress) ? details.progress : []) {
      const progress = fields(item);
      const child =
        progress === undefined ? undefined : this.#child(toolCallId, progress, startedAt);
      if (progress === undefined || child === undefined) continue;
      const state = stateIn(PROGRESS_STATES, progress.status);
      if (state === undefined || rank(state) < rank(child.state)) continue;
      child.state = state;
      if (isCount(progress.toolCount)) child.toolCount = progress.toolCount;
      if (isCount(progress.durationMs) && progress.durationMs > 0) {
        child.durationMs = progress.durationMs;
      }
      child.activity = activityOf(progress) ?? child.activity;
      if (child.callsFromFile !== true) {
        child.recentCalls = recentCallsOf(progress.recentTools) ?? child.recentCalls;
      }
      child.progressKey = recentKey(progress.recentTools) ?? child.progressKey;
      this.#ended(child, undefined);
      this.#readCalls(child);
    }
    for (const item of Array.isArray(details.results) ? details.results : []) {
      const result = fields(item);
      const child = result === undefined ? undefined : this.#child(toolCallId, result, startedAt);
      if (result === undefined || child === undefined) continue;
      const error = text(result.error);
      // A run that exited 0 and carries an error did its work, and only the merge of that work
      // into the parent's tree failed (Oh My Pi's "merge failed"), which the task call reports.
      const failed =
        result.aborted === true ||
        (typeof result.exitCode === "number" ? result.exitCode !== 0 : error !== undefined);
      child.state = failed ? "failed" : "completed";
      if (isCount(result.durationMs) && result.durationMs > 0) child.durationMs = result.durationMs;
      this.#ended(child, undefined, failed ? (error ?? text(result.output)) : text(result.output));
      this.#readCalls(child);
    }
  }

  /** The jobs a `wait` result or an `async-result` message reports (Oh My Pi's job snapshots):
   *  each job's state, and each task job's run time and end, for the child it runs. */
  #noteJobs(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
    this.#jobs.noteSnapshots(jobs);
    for (const item of jobs) {
      const job = fields(item);
      if (job === undefined || (job.type !== undefined && job.type !== "task")) continue;
      const id = text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id) ?? "";
      const child = this.#children.get(id);
      const state = stateIn(JOB_STATES, job.status);
      if (child === undefined || state === undefined || rank(state) < rank(child.state)) continue;
      child.state = state;
      if (isCount(job.durationMs) && job.durationMs > 0) child.durationMs = job.durationMs;
      const settledAt = isTime(job.settledAtMs) ? job.settledAtMs : undefined;
      this.#ended(
        child,
        settledAt,
        state === "completed" ? text(job.resultText) : (text(job.errorText) ?? text(job.resultText))
      );
      this.#readCalls(child);
    }
  }

  /** A child's end, once a record says it ended: when it settled where the record says, else its
   *  run time after its start. */
  #ended(child: Child, settledAt: number | undefined, outcome?: string): void {
    if (rank(child.state) < 2) return;
    if (settledAt !== undefined) {
      child.endedAt = settledAt;
      if (child.durationMs !== undefined) child.startedAt = settledAt - child.durationMs;
    } else if (child.startedAt !== undefined && child.durationMs !== undefined) {
      child.endedAt = child.startedAt + child.durationMs;
    }
    if (outcome !== undefined) {
      child.outcome = capAgentStreamText(outcome, AGENT_STREAM_TOOL_LIMITS.outcomeChars);
    }
  }

  /**
   * Reads a child's last calls from its own session file once one more of its calls finished or
   * it ended: Oh My Pi's progress keeps only whether each call failed, while the child's file
   * keeps each result's background job and that job's end. One read runs at a time per child, and
   * a call that finishes during it reads the file again after it.
   */
  #readCalls(child: Child): void {
    const key = `${rank(child.state) === 2 ? "ended" : "runs"}:${child.progressKey ?? ""}`;
    const sessionFile = this.#host.sessionFile();
    if (
      key === child.readKey ||
      sessionFile === undefined ||
      childSessionFile(sessionFile, child.id) === undefined
    ) {
      return;
    }
    child.readKey = key;
    if (child.reading === true) {
      child.readAgain = true;
      return;
    }
    child.reading = true;
    void (async () => {
      try {
        do {
          child.readAgain = false;
          const branch = await this.#childBranch(child.id);
          if (branch === undefined || this.#children.get(child.id) !== child) return;
          child.recentCalls = branchCalls(branch)
            .slice(-AGENT_STREAM_TOOL_LIMITS.recentCalls)
            .map((call) => ({
              kind: ompToolKind(call.toolName),
              status: call.status,
              toolName: capLine(call.toolName),
              ...(call.intent && { title: capLine(firstLine(call.intent)) }),
            }));
          child.callsFromFile = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
      }
      this.#host.changed();
    })();
  }

  /** The child a progress or result record names, made from it the first time. Past the most a
   *  `subagents` frame lists, the session forgets an ended child before one that still runs, and
   *  counts it. */
  #child(
    toolCallId: string,
    record: Record<string, unknown>,
    startedAt: number | undefined
  ): Child | undefined {
    const id = text(record.id);
    if (id === undefined) return undefined;
    const known = this.#children.get(id);
    if (known !== undefined) return known;
    const words = text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
    const agent = text(record.agent);
    const child: Child = {
      agent: agent === undefined ? undefined : capLine(agent),
      id,
      state: "pending",
      title: capAgentStreamText(firstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars),
      toolCallId,
      ...(startedAt !== undefined && { startedAt }),
    };
    this.#children.set(id, child);
    if (this.#children.size > AGENT_STREAM_TOOL_LIMITS.subagents) {
      const evicted = agentStreamSubagentToEvict(this.#children.values());
      if (evicted !== undefined) this.#children.delete(evicted.id);
      this.#evicted += 1;
    }
    return child;
  }
}

/** The inline image at `part` of the newest message `owner` names in `branch`. */
function imageIn(
  branch: readonly unknown[],
  owner: string,
  part: number
): { readonly data: string; readonly mimeType: string } | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = fields(branch[index]);
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    if (message === undefined || imageOwner(message) !== owner) continue;
    return Array.isArray(message.content) ? inlineImage(message.content[part]) : undefined;
  }
  return undefined;
}
