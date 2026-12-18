import { readFile } from "node:fs/promises";
import path from "node:path";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PLAN_STATUSES,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamImage,
  type AgentStreamImagePiece,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamSubagentState,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts";
import type {
  AgentStreamHostCall,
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

/** The journal entry a person's edit of the to-do list appends, its `data.phases` the whole list. */
const USER_TODO_EDIT = "user_todo_edit";

/** The base64 characters of one image piece: a multiple of four, leaving room in the history
 *  page's budget for the piece's other fields and the next piece's cursor. */
const IMAGE_PIECE_CHARS = Math.floor((AGENT_STREAM_LIMITS.historyBytes - 1024) / 4) * 4;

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
      return {
        children: children.slice(0, AGENT_STREAM_TOOL_LIMITS.subagentTasks),
        kind: "subagent",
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

/** A child's last calls, oldest first, from Oh My Pi's newest-first list of its finished calls. */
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

interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
}

interface Child {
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
}

/** What a session's adapter needs of its host to mint and answer cursors. */
export interface OmpAgentStreamHost {
  /** `AgentStreamPublisher.mintCursor` of the session's publisher. */
  readonly mint: (body: string) => string | undefined;
  /** The session's own file, beside which Oh My Pi keeps each subagent's; undefined where the
   *  session keeps none. */
  readonly sessionFile: () => string | undefined;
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
 * (`plan`) and the subagents it started (`subagents`), and the answers to the cursors those carry
 * (`answer`). Everything is read from Oh My Pi's own structured records: the calls' arguments and
 * `intent`, the live `tool_execution_*` events, the journal's `tool_execution_start` entries, each
 * result's `details`, the `async-result` messages and `wait` results, and each child's session file.
 */
export class OmpAgentStreamTools {
  readonly #host: OmpAgentStreamHost;
  readonly #calls = new Map<string, CallRecord>();
  #unread: UnreadStarts | undefined;
  #plan: PlanSnapshot = EMPTY_PLAN;
  readonly #children = new Map<string, Child>();
  /** The child whose own rows a page is being built of, so its images' cursors name its file. */
  #scope: string | undefined;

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
   * and every subagent the live part's records report. Behind a compaction's cut Oh My Pi keeps
   * in memory a message's role, tool name and error flag and the newest to-do snapshot whole
   * (`entriesKeptWholeOnPath`), which the to-do walk reads, and a `task` or `wait` result's
   * details only in its store, so a subagent recorded only there is not read. A child whose
   * session process ended before any record ended it reads `incomplete`, as does one `running`
   * says the host no longer runs.
   */
  restore(
    branch: readonly unknown[],
    liveStart: number,
    running?: (id: string) => boolean | undefined
  ): void {
    this.#calls.clear();
    this.#children.clear();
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
    if (running === undefined) return;
    for (const child of this.#children.values()) {
      if (rank(child.state) < 2 && running(child.id) === false) child.state = "incomplete";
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
   *  returned for its background children. Whether it was one; the host streams every other
   *  call's output through it too. */
  updated(toolCallId: string, toolName: string, partialResult: unknown): boolean {
    if (toolName !== "task") return false;
    this.#noteTask(
      toolCallId,
      fields(partialResult)?.details,
      this.#calls.get(toolCallId)?.startedAt
    );
    return true;
  }

  /** The host's `tool_execution_end`, at `at`. */
  ended(toolCallId: string, toolName: string, result: unknown, isError: boolean, at: number): void {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    const details = fields(result)?.details;
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) this.#plan = { plan, toolCallId };
    } else if (toolName === "task") {
      this.#noteTask(toolCallId, details, call.startedAt);
    } else if (toolName === "wait") {
      this.#noteJobs(fields(details)?.jobs);
    }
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
        id: child.id,
        state: child.state,
        title: child.title,
        toolCallId: child.toolCallId,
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

  /**
   * The answer to a cursor this session minted: a page of a subagent's own rows (`["c", id,
   * end?]`, the newest that fit before the `end`th), or a piece of an image's bytes (`["i", child,
   * owner, part, offset]`). A child is found among the session's own records and its file beside
   * the session's, never by a path a cursor names. Undefined for any other body.
   */
  async answer(
    sessionID: string,
    body: string,
    source: OmpCursorSource
  ): Promise<AgentStreamHistoryPage | AgentStreamImagePiece | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(body);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [kind, child, ...rest] = parsed as unknown[];
    if (typeof child !== "string") return undefined;
    if (kind === "c") {
      const [end] = rest;
      if (end !== undefined && !isCount(end)) return undefined;
      const branch = await this.#childBranch(child);
      if (branch === undefined) return undefined;
      const { messages } = transcriptMessages(branch, branch.slice(transcriptHistoryStart(branch)));
      this.#scope = child;
      try {
        return source.page(end === undefined ? messages : messages.slice(0, end), (start) =>
          this.#host.mint(JSON.stringify(["c", child, start]))
        );
      } finally {
        this.#scope = undefined;
      }
    }
    if (kind !== "i") return undefined;
    const [owner, part, offset] = rest;
    if (typeof owner !== "string" || !isCount(part) || !isCount(offset)) return undefined;
    const branch = child === "" ? source.branch() : await this.#childBranch(child);
    const image = branch === undefined ? undefined : imageIn(branch, owner, part);
    if (image === undefined || offset >= image.data.length) return undefined;
    const following = offset + IMAGE_PIECE_CHARS;
    const next =
      following < image.data.length
        ? this.#host.mint(JSON.stringify(["i", child, owner, part, following]))
        : undefined;
    return {
      frames: [],
      image: { data: image.data.slice(offset, following), ...(next && { next }) },
      kind: "history",
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
    };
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
      record?.ended ??
      (record?.startedAt !== undefined ? "in_progress" : streaming ? "pending" : undefined);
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
    const record =
      this.#scope === undefined && toolCallId !== undefined
        ? this.#calls.get(toolCallId)
        : undefined;
    const endedAt = record?.endedAt ?? (isTime(message.timestamp) ? message.timestamp : undefined);
    const view = resultView(text(message.toolName) ?? "", message);
    const images = this.#images(message, content);
    return {
      status: message.isError === true ? "failed" : "completed",
      ...(endedAt !== undefined && { endedAt }),
      ...(view && { view }),
      ...(images && { images }),
    };
  }

  /** A message's inline images, each with a cursor that names it by its message and place. */
  #images(message: Record<string, unknown>, content: unknown): AgentStreamImage[] | undefined {
    const owner = imageOwner(message);
    if (!Array.isArray(content) || owner === undefined) return undefined;
    const images: AgentStreamImage[] = [];
    for (let part = 0; part < content.length; part += 1) {
      if (images.length === AGENT_STREAM_TOOL_LIMITS.images) break;
      const image = inlineImage(content[part]);
      if (image === undefined) continue;
      const cursor = this.#host.mint(JSON.stringify(["i", this.#scope ?? "", owner, part, 0]));
      if (cursor === undefined) continue;
      images.push({
        bytes: Buffer.byteLength(image.data, "base64"),
        cursor,
        mimeType: capLine(image.mimeType),
      });
    }
    return images.length === 0 ? undefined : images;
  }

  /** The subagents a journal entry records: a `task` result's children, the jobs a `wait` result
   *  or an `async-result` message reports, and the end of the session's process. */
  #noteChildren(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === SESSION_EXIT) {
      for (const child of this.#children.values()) {
        if (rank(child.state) < 2) child.state = "incomplete";
      }
      return;
    }
    if (entry?.type === "custom_message" && entry.customType === "async-result") {
      this.#noteJobs(fields(entry.details)?.jobs);
      return;
    }
    const message = entry?.type === "message" ? fields(entry.message) : undefined;
    const toolCallId = text(message?.toolCallId);
    if (message?.role !== "toolResult" || toolCallId === undefined) return;
    if (message.toolName === "wait") {
      this.#noteJobs(fields(message.details)?.jobs);
    } else if (message.toolName === "task") {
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
      child.recentCalls = recentCallsOf(progress.recentTools) ?? child.recentCalls;
      this.#ended(child, undefined);
    }
    for (const item of Array.isArray(details.results) ? details.results : []) {
      const result = fields(item);
      const child = result === undefined ? undefined : this.#child(toolCallId, result, startedAt);
      if (result === undefined || child === undefined) continue;
      const error = text(result.error);
      const failed =
        result.aborted === true ||
        error !== undefined ||
        (typeof result.exitCode === "number" && result.exitCode !== 0);
      child.state = failed ? "failed" : "completed";
      if (isCount(result.durationMs) && result.durationMs > 0) child.durationMs = result.durationMs;
      this.#ended(child, undefined, failed ? (error ?? text(result.output)) : text(result.output));
    }
  }

  /** The jobs a `wait` result or an `async-result` message reports (Oh My Pi's job snapshots):
   *  each task job's state, run time and end, for the child it runs. */
  #noteJobs(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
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

  /** The child a progress or result record names, made from it the first time. The session keeps
   *  the newest children a `subagents` frame can list. */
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
      id: capLine(id),
      state: "pending",
      title: capAgentStreamText(firstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars),
      toolCallId: capLine(toolCallId),
      ...(startedAt !== undefined && { startedAt }),
    };
    this.#children.set(id, child);
    if (this.#children.size > AGENT_STREAM_TOOL_LIMITS.subagents) {
      const oldest = this.#children.keys().next();
      if (oldest.done !== true) this.#children.delete(oldest.value);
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
