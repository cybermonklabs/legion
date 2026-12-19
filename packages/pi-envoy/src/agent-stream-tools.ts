import { readFile } from "node:fs/promises";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  AgentStreamSubagentRoster,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts";
import type {
  AgentStreamHostCall,
  AgentStreamHostImage,
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
  AgentStreamToolResultFields,
} from "@legion/pi-shared/agent-stream";
import {
  branchCalls,
  JobLedger,
  type JobState,
  jobStateIn,
  jobStatus,
  type NamedJob,
} from "./omp-jobs";
import { childSessionFile, SessionFileCalls, sessionBranch } from "./omp-session-file";
import {
  callView,
  EMPTY_PLAN,
  fields,
  ompToolKind,
  type PlanSnapshot,
  planSnapshot,
  resultView,
  text,
  todoPlan,
} from "./omp-tool-kinds";
import { transcriptHistoryStart, transcriptMessages } from "./transcript-messages";

/** Oh My Pi's prefix for an image its session file keeps in its blob store, not inline. */
const BLOB_REFERENCE = "blob:";

/** The journal entry Oh My Pi appends as each call starts (`TOOL_EXECUTION_START_CUSTOM_TYPE`). */
const TOOL_EXECUTION_START = "tool_execution_start";

function isTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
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

const PROGRESS_STATES: Readonly<Record<string, AgentStreamSubagentState>> = {
  aborted: "failed",
  completed: "completed",
  failed: "failed",
  pending: "pending",
  running: "running",
};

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
    : capAgentStreamText(agentStreamFirstLine(said), AGENT_STREAM_TOOL_LIMITS.activityChars);
}

/** A child's last calls, oldest first, from Oh My Pi's newest-first list of its finished calls,
 *  which keeps only whether each failed (`recentTools`): what a child's card shows until the
 *  child's own session file is read (`SessionFileCalls`). */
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
          toolName: capAgentStreamLine(toolName),
          ...(intent && { title: capAgentStreamLine(agentStreamFirstLine(intent)) }),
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

interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
  /** The background job the call's result names: a `task` call's names its first background
   *  child's. */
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
  /** Its own file, read on from where its last read ended. */
  file?: SessionFileCalls;
  reading?: boolean;
  readAgain?: boolean;
}

/** Gives `child` the state `state` a record says; whether the record says as much as the child's
 *  state, so the rest of what it says is no older. A child's end, once a record gives it, is
 *  final: each of Oh My Pi's records of one child's end says the same end, so a record that says
 *  another says nothing of the child. A record that says less than the child's state is older than
 *  what set it, since Oh My Pi's live progress runs ahead of what its journal writes. */
function become(child: Child, state: AgentStreamSubagentState): boolean {
  if (agentStreamSubagentEnded(child.state)) return state === child.state;
  if (state === "pending" && child.state === "running") return false;
  child.state = state;
  return true;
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
  readonly #children = new AgentStreamSubagentRoster<Child>({ state: (child) => child.state });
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
   * host's `jobs` (its running and recently ended jobs) no longer lists; one it lists takes the
   * state it lists, an end its `async-result` message has not recorded yet included.
   */
  restore(branch: readonly unknown[], liveStart: number, jobs?: readonly OmpJob[]): void {
    this.#calls.clear();
    this.#children.clear();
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
      if (agentStreamSubagentEnded(child.state)) continue;
      const job = jobs.find((each) => each.agentId === child.id || each.id === child.id);
      const state = job === undefined ? "incomplete" : jobStateIn(job.status);
      if (state === undefined || !become(child, state)) continue;
      if (state !== "incomplete")
        this.#ended(child, isTime(job?.endTime) ? job.endTime : undefined);
      this.#readCalls(child);
    }
    for (const id of this.#children.leftOutRunning()) {
      const job = jobs.find((each) => each.agentId === id || each.id === id);
      const state = job === undefined ? "incomplete" : jobStateIn(job.status);
      if (state !== undefined) this.#children.leftOutEnded(id, state);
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
    const moved = this.#noteJob(toolCallId, toolName, this.#jobs.result(toolName, details));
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
    this.#noteJob(toolCallId, toolName, this.#jobs.result(toolName, details));
    if (toolName === "todo" && !isError) {
      const plan = todoPlan(details);
      if (plan !== undefined) this.#plan = { plan, toolCallId };
    } else if (toolName === "task") {
      this.#noteTask(toolCallId, details, call.startedAt);
    } else if (toolName === "wait") {
      this.#noteChildJobs(fields(details)?.jobs);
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
        id: capAgentStreamLine(child.id),
        state: child.state,
        title: child.title,
        toolCallId: capAgentStreamLine(child.toolCallId),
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
    return this.#children.omitted;
  }

  /** Of those, the ones with no recorded end (`setSubagents`'s `runningOmitted`). */
  runningOmittedSubagents(): number {
    return this.#children.runningOmitted;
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
      sessionFile === undefined || this.#children.get(id) === undefined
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
    const state = call?.job === undefined ? undefined : this.#jobs.state(call.job);
    if (call?.task !== undefined) return this.#taskStatus(toolCallId, call.task, state);
    return jobStatus(state ?? "completed");
  }

  /** A `task` call's status by its own `details.async` state, and while that says running, by
   *  its children's, those the session forgot included (`AgentStreamSubagentRoster.callStatus`):
   *  in progress until each has ended, then failed where one failed, incomplete where one ended
   *  with no record of its end, else completed, as Oh My Pi's own state turns once every child's
   *  job settles. A call none of whose children the session holds or remembers reads the state of
   *  the job its result names (`job`), by which Oh My Pi's own resume settles the call. */
  #taskStatus(toolCallId: string, own: JobState, job: JobState | undefined): AgentStreamToolStatus {
    if (own !== "running") return jobStatus(own);
    return this.#children.callStatus(toolCallId) ?? jobStatus(job ?? "running");
  }

  /** The background job a call's result or update names (`JobLedger.result`), for the call, and a
   *  `task` call's own state. Whether it moved the call's job or state. */
  #noteJob(toolCallId: string, toolName: string, named: NamedJob | undefined): boolean {
    if (named === undefined) return false;
    const call = this.#call(toolCallId);
    this.#waiting.add(toolCallId);
    call.job = named.job;
    if (toolName !== "task") return named.moved;
    const before = call.task;
    if (before === undefined || before === "running") call.task = named.state;
    return call.task !== before;
  }

  /** The subagents and background jobs a journal entry records (`JobLedger.entry`): a result's
   *  job, a `task` result's children, the jobs a `wait` result or an `async-result` message
   *  reports, and the end of the session's process. */
  #noteChildren(raw: unknown): void {
    const record = this.#jobs.entry(raw);
    if (record?.kind === "exit") {
      for (const child of this.#children.values()) {
        if (!agentStreamSubagentEnded(child.state)) child.state = "incomplete";
      }
      this.#children.endLeftOut();
      return;
    }
    if (record?.kind === "jobs") {
      this.#noteChildJobs(record.jobs);
      return;
    }
    if (record?.kind !== "result") return;
    const { message, toolCallId } = record;
    const toolName = text(message.toolName) ?? "";
    this.#noteJob(toolCallId, toolName, record.named);
    if (toolName === "wait") {
      this.#noteChildJobs(fields(message.details)?.jobs);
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
   *  once it ended. A record of a child the session forgot gives the roster only its end. */
  #noteTask(toolCallId: string, raw: unknown, startedAt: number | undefined): void {
    const details = fields(raw);
    if (details === undefined) return;
    for (const item of Array.isArray(details.progress) ? details.progress : []) {
      const progress = fields(item);
      if (progress === undefined) continue;
      const { status } = progress;
      const state =
        typeof status === "string" && Object.hasOwn(PROGRESS_STATES, status)
          ? PROGRESS_STATES[status]
          : undefined;
      const child = this.#child(toolCallId, progress, startedAt);
      if (child === undefined) {
        this.#leftOutEnded(progress, state);
        continue;
      }
      if (state === undefined || !become(child, state)) continue;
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
      if (result === undefined) continue;
      const error = text(result.error);
      // Oh My Pi's own rule (`task/index.ts` at the pinned release): a run that exited 0 and
      // carries an error, a failed merge of its work included, needs recovery, so it failed.
      const failed = result.aborted === true || result.exitCode !== 0 || error !== undefined;
      const child = this.#child(toolCallId, result, startedAt);
      if (child === undefined) {
        this.#leftOutEnded(result, failed ? "failed" : "completed");
        continue;
      }
      if (!become(child, failed ? "failed" : "completed")) continue;
      if (isCount(result.durationMs) && result.durationMs > 0) child.durationMs = result.durationMs;
      this.#ended(child, undefined, failed ? (error ?? text(result.output)) : text(result.output));
      this.#readCalls(child);
    }
  }

  /** The jobs a `wait` result or an `async-result` message reports (Oh My Pi's job snapshots):
   *  each task job's state, run time and end, for the child it runs. */
  #noteChildJobs(jobs: unknown): void {
    if (!Array.isArray(jobs)) return;
    for (const item of jobs) {
      const job = fields(item);
      if (job === undefined || (job.type !== undefined && job.type !== "task")) continue;
      const id = text(job.agentId) ?? text(job.agentUrlId) ?? text(job.jobId) ?? text(job.id) ?? "";
      const child = this.#children.get(id);
      const state = jobStateIn(job.status);
      if (child === undefined && state !== undefined) this.#children.leftOutEnded(id, state);
      if (child === undefined || state === undefined || !become(child, state)) continue;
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
    if (!agentStreamSubagentEnded(child.state)) return;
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

  /** A record of a child the session forgot says it is in `state`: the roster moves it from the
   *  running children left out to the ended ones once it ended. */
  #leftOutEnded(
    record: Record<string, unknown>,
    state: AgentStreamSubagentState | undefined
  ): void {
    const id = text(record.id);
    if (id !== undefined && state !== undefined) this.#children.leftOutEnded(id, state);
  }

  /**
   * Reads a child's last calls from its own session file once one more of its calls finished or
   * it ended: Oh My Pi's progress keeps only whether each call failed, while the child's file
   * keeps each result's background job and that job's end. One read runs at a time per child, and
   * a call that finishes during it reads the file again after it.
   */
  #readCalls(child: Child): void {
    const key = `${agentStreamSubagentEnded(child.state) ? "ended" : "runs"}:${child.progressKey ?? ""}`;
    const sessionFile = this.#host.sessionFile();
    const file = sessionFile === undefined ? undefined : childSessionFile(sessionFile, child.id);
    if (key === child.readKey || file === undefined) return;
    child.readKey = key;
    if (child.reading === true) {
      child.readAgain = true;
      return;
    }
    child.reading = true;
    child.file ??= new SessionFileCalls(file);
    const calls = child.file;
    void (async () => {
      try {
        do {
          child.readAgain = false;
          const read = await calls
            .read(AGENT_STREAM_TOOL_LIMITS.recentCalls)
            .catch(() => undefined);
          if (read === undefined || this.#children.get(child.id) !== child) return;
          child.recentCalls = read.map((call) => ({
            kind: ompToolKind(call.toolName),
            status: call.status,
            toolName: capAgentStreamLine(call.toolName),
            ...(call.intent && { title: capAgentStreamLine(agentStreamFirstLine(call.intent)) }),
          }));
          child.callsFromFile = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
      }
      this.#host.changed();
    })();
  }

  /** The child a progress or result record names, made from it the first time, and none for a
   *  child the session forgot past the most a `subagents` frame lists
   *  (`AgentStreamSubagentRoster`). */
  #child(
    toolCallId: string,
    record: Record<string, unknown>,
    startedAt: number | undefined
  ): Child | undefined {
    const id = text(record.id);
    if (id === undefined) return undefined;
    return this.#children.child(id, () => {
      const words = text(record.description) ?? text(record.assignment) ?? text(record.task) ?? id;
      const agent = text(record.agent);
      return {
        agent: agent === undefined ? undefined : capAgentStreamLine(agent),
        id,
        state: "pending",
        title: capAgentStreamText(agentStreamFirstLine(words), AGENT_STREAM_TOOL_LIMITS.entryChars),
        toolCallId,
        ...(startedAt !== undefined && { startedAt }),
      };
    });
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
